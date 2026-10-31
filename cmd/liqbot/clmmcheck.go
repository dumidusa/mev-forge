package main

// X5 step 1 proof: `liqbot clmm-check` loads real Base Uniswap V3 + Slipstream pools at ONE block, quotes swaps
// locally (internal/clmm, no RPC) and with the DEX's own QuoterV2 (eth_call) at the SAME block, and counts
// wei-exact matches. Read-only, public RPC by default, no keys. Exit 1 if any quote differs.
//
//   pools:  every UniV3 fee tier + Slipstream tick spacing (3 deployments) of every token pair (factory getPool)
//   sizes:  swaps that would move the price by 0.01 % .. 10 % at the current liquidity (so they cross ticks)
//   output: per-pool table + results/43-local-dex/clmm_check_<block>.csv

import (
	"context"
	"encoding/csv"
	"flag"
	"fmt"
	"math"
	"math/big"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/chainconf"
	"github.com/dumidu/mev-sim/internal/clmm"
	"github.com/dumidu/mev-sim/internal/dexquote"
	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/dumidu/mev-sim/internal/keccak"
	"github.com/dumidu/mev-sim/internal/multicall"
	"github.com/holiman/uint256"
)

func sel4(sig string) []byte { h := keccak.Sum256([]byte(sig)); return h[:4] }

type ckToken struct {
	name string
	a    dexquote.Addr
	sym  string
	dec  int
}

type ckPool struct {
	addr     string
	venue    *dexquote.Venue
	t0, t1   ckToken // t0 = the lower address = the pool's token0
	param    int64
	snap     *clmm.Snapshot
	loadTime time.Duration
}

func (p *ckPool) label() string {
	return fmt.Sprintf("%-9s %s/%s %d", p.venue.Name, p.t0.sym, p.t1.sym, p.param)
}

type ckCase struct {
	pool       *ckPool
	zeroForOne bool
	move       float64
	in         *uint256.Int
	local      clmm.Quote
	localErr   error
	localTime  time.Duration
	rpcOut     *uint256.Int
	rpcSqrt    *uint256.Int
}

const defaultCheckTokens = "weth,usdc,cbbtc=0xcbB7C0000aB88B473b1f5aFd9ef808440eed33Bf," +
	"cbeth=0x2Ae3F1Ec7F1F5012CFEab0185bfc7aa3cf0DEc22,cbxrp=0xcb585250f852c6c6bf90434ab21a00f02833a4af"

func cmdClmmCheck(args []string) int {
	fs := flag.NewFlagSet("clmm-check", flag.ExitOnError)
	cfgPath := fs.String("config", "config/base.json", "chain config (venues, multicall3, weth, usdc)")
	rpcURL := fs.String("rpc", "https://mainnet.base.org", "RPC for eth_call (public, no key)")
	rps := fs.Float64("rps", 8, "max requests per second to the RPC")
	tokens := fs.String("tokens", defaultCheckTokens, "tokens: config name or name=0xaddress; every pair is checked")
	span := fs.Int("span", 3, "bitmap words loaded each side of the price word")
	movesFlag := fs.String("moves", "0.0001,0.001,0.01,0.03,0.1", "swap sizes as price moves at the current liquidity")
	maxPools := fs.Int("max-pools", 40, "check at most this many pools (most liquidity first)")
	outDir := fs.String("out-dir", "results/43-local-dex", "where the CSV goes")
	follow := fs.Duration("follow", 0, "X5 step 2: then follow new blocks this long, keeping the pools exact from their logs")
	driftEvery := fs.Int("drift-every", 30, "with --follow: every N blocks compare the book with a fresh load + the quoter")
	v2 := fs.Bool("v2", false, "Aerodrome V2: also compare local getAmountOut with the pool's own at the same block")
	split := fs.Bool("split", false, "X10: also measure selling across every pool of a pair (greedy split) vs the best single pool")
	logsURL := fs.String("logs-rpc", "", "with --follow: RPC for eth_getLogs (default --rpc; mainnet.base.org limits getLogs, try https://base-rpc.publicnode.com)")
	_ = fs.Parse(args)

	cfg, err := chainconf.Load(*cfgPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "clmm-check:", err)
		return 1
	}
	var moves []float64
	for _, s := range strings.Split(*movesFlag, ",") {
		m, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
		if err != nil || m <= 0 || m >= 0.5 {
			fmt.Fprintf(os.Stderr, "clmm-check: bad move %q (0 < move < 0.5)\n", s)
			return 2
		}
		moves = append(moves, m)
	}
	var toks []ckToken
	for _, t := range strings.Split(*tokens, ",") {
		name, addr, found := strings.Cut(strings.TrimSpace(t), "=")
		if !found {
			addr = cfg.Addr(name)
		}
		a, err := dexquote.ParseAddr(addr)
		if err != nil {
			fmt.Fprintf(os.Stderr, "clmm-check: token %q: %v\n", t, err)
			return 2
		}
		toks = append(toks, ckToken{name: name, a: a})
	}
	ctx := context.Background()
	rpc := eth.NewClient(*rpcURL)
	rpc.MaxRetries = 3
	rpc.SetRPS(*rps)
	mc := cfg.Addr("multicall3")
	head, err := rpc.BlockNumber(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, "clmm-check: block number:", err)
		return 1
	}
	n := head - 2 // 2 blocks back: no reorg, state still on a full node
	blk := eth.Qty(n)
	fmt.Printf("clmm-check: block %d (%s), span %d words, moves %v\n", n, *rpcURL, *span, moves)

	// 1. token symbols (also proves each address is a token)
	var calls []multicall.Call
	for _, t := range toks {
		calls = append(calls, multicall.Call{Target: t.a.String(), Data: sel4("symbol()")},
			multicall.Call{Target: t.a.String(), Data: sel4("decimals()")})
	}
	res, err := multicall.Do(ctx, rpc, mc, calls, blk)
	if err != nil {
		fmt.Fprintln(os.Stderr, "clmm-check: symbols:", err)
		return 1
	}
	for i := range toks {
		toks[i].sym = abiString(res[2*i])
		if d := res[2*i+1]; d.OK && len(d.Data) >= 32 {
			toks[i].dec = int(new(uint256.Int).SetBytes32(d.Data[:32]).Uint64())
		}
		if toks[i].sym == "" {
			fmt.Fprintf(os.Stderr, "clmm-check: %s (%s) has no symbol(): not a token?\n", toks[i].name, toks[i].a)
			return 1
		}
	}

	// 2. every pool of every pair on every V3 / CL venue (one multicall)
	venues, err := dexquote.BaseVenues(cfg.Addr)
	if err != nil {
		fmt.Fprintln(os.Stderr, "clmm-check:", err)
		return 1
	}
	pr := &dexquote.PoolRouter{RPC: rpc, Multicall: mc}
	var pools []*ckPool
	calls = calls[:0]
	for vi := range venues {
		v := &venues[vi]
		if v.Kind != dexquote.V3 && v.Kind != dexquote.CL {
			continue
		}
		fac, err := pr.Factory(ctx, v)
		if err != nil {
			fmt.Fprintln(os.Stderr, "clmm-check:", err)
			return 1
		}
		for i := range toks {
			for j := i + 1; j < len(toks); j++ {
				t0, t1 := toks[i], toks[j]
				if strings.ToLower(t1.a.String()) < strings.ToLower(t0.a.String()) {
					t0, t1 = t1, t0
				}
				for _, prm := range v.Params {
					calls = append(calls, dexquote.PoolCall(v.Kind, fac, dexquote.Hop{In: t0.a, Out: t1.a, Param: prm}))
					pools = append(pools, &ckPool{venue: v, t0: t0, t1: t1, param: prm})
				}
			}
		}
	}
	if res, err = multicall.Do(ctx, rpc, mc, calls, blk); err != nil {
		fmt.Fprintln(os.Stderr, "clmm-check: getPool:", err)
		return 1
	}
	found := pools[:0]
	for i, r := range res {
		if a, ok := dexquote.PoolAt(r); ok {
			pools[i].addr = a.String()
			found = append(found, pools[i])
		}
	}
	fmt.Printf("pools: %d keys asked, %d exist\n", len(calls), len(found))

	// 3. load each pool at the block (skip empty ones)
	var live []*ckPool
	for _, p := range found {
		t0 := time.Now()
		s, err := clmm.Load(ctx, rpc, mc, p.addr, blk, *span)
		p.loadTime = time.Since(t0)
		if err != nil {
			fmt.Printf("  skip %s %s: %v\n", p.label(), p.addr, err)
			continue
		}
		if s.Liquidity.IsZero() {
			continue
		}
		p.snap = s
		live = append(live, p)
	}
	sort.Slice(live, func(i, j int) bool { return live[j].snap.Liquidity.Lt(&live[i].snap.Liquidity) })
	if len(live) > *maxPools {
		live = live[:*maxPools]
	}

	// 4-6. local vs quoter at the same block
	r, err := quoteDiff(ctx, rpc, mc, live, moves, blk)
	if err != nil {
		fmt.Fprintln(os.Stderr, "clmm-check:", err)
		return 1
	}
	fmt.Printf("\n%-32s %-6s %-6s %6s %5s %5s %6s %6s %8s\n", "pool (venue pair param)", "fee", "ticks", "cases", "exact", "DIFF", "range", "q-fail", "load ms")
	for _, p := range live {
		t := r.per[p]
		if t == nil {
			continue
		}
		fmt.Printf("%-32s %-6d %-6d %6d %5d %5d %6d %6d %8d\n", p.label(), p.snap.FeePips, len(p.snap.Net),
			t.exact+t.diff+t.rangeMiss+t.rpcFail+t.bothFail, t.exact, t.diff, t.rangeMiss, t.rpcFail, p.loadTime.Milliseconds())
	}
	all := r.all
	fmt.Printf("\nALL (OBSERVED, block %d): %d pools, %d quotes compared: exact %d · DIFF %d · local refused (outside loaded words) %d · quoter failed %d · both failed %d\n",
		n, len(live), all.exact+all.diff, all.exact, all.diff, all.rangeMiss, all.rpcFail, all.bothFail)
	if r.rpcCalls > 0 {
		fmt.Printf("speed: local quote p50 %v p99 %v · quoter eth_call %v per call of <= 30 quotes (%d calls, this machine)\n",
			r.pct(0.5), r.pct(0.99), (r.rpcTime / time.Duration(r.rpcCalls)).Round(time.Millisecond), r.rpcCalls)
	}
	rows := r.rows
	if err := os.MkdirAll(*outDir, 0o755); err == nil {
		path := filepath.Join(*outDir, fmt.Sprintf("clmm_check_%d.csv", n))
		if f, err := os.Create(path); err == nil {
			w := csv.NewWriter(f)
			_ = w.Write([]string{"venue", "pair", "param", "pool", "fee_pips", "tick_spacing", "ticks_loaded", "dir", "move",
				"amount_in", "local_out", "quoter_out", "verdict", "ticks_crossed", "local_us"})
			_ = w.WriteAll(rows)
			w.Flush()
			_ = f.Close()
			fmt.Println("csv:", path)
		}
	}
	if all.diff > 0 {
		fmt.Println("verdict: ❌ local maths differs from the pool — do NOT use local quotes")
		return 1
	}
	if *split {
		splitCheck(live, moves)
	}
	if *v2 {
		if code := v2Check(ctx, rpc, mc, venues, toks, moves, blk); code != 0 && *follow == 0 {
			return code
		}
	}
	if *follow > 0 {
		lrpc := rpc
		if *logsURL != "" {
			lrpc = eth.NewClient(*logsURL)
			lrpc.SetRPS(*rps)
		}
		lrpc.MaxThrottleRetries, lrpc.MaxThrottleWait = 4, 8*time.Second // a stall must show, not hide in back-off
		for _, c := range []*eth.Client{rpc, lrpc} {
			c.OnThrottle = func(m string, w time.Duration) {
				fmt.Printf("  (rate-limited: %s, waiting %v)\n", m, w.Round(time.Second))
			}
		}
		venues, _ := dexquote.BaseVenues(cfg.Addr)
		return followCheck(ctx, rpc, lrpc, mc, live, moves, venues, *span, *follow, *driftEvery)
	}
	if all.exact == 0 {
		fmt.Println("verdict: ⚠️ nothing compared")
		return 1
	}
	fmt.Println("verdict: ✅ every compared quote is wei-exact (amountOut and sqrtPriceX96After)")
	return 0
}

// sizeFor is the input that moves the price by `move` at the current liquidity (the real swap crosses ticks,
// so the real move differs: it is only a way to get sizes from tiny to deep for any token decimals).
func sizeFor(s *clmm.Snapshot, zeroForOne bool, move float64) *uint256.Int {
	f := 1 + move
	if zeroForOne {
		f = 1 - move
	}
	scale := uint64(math.Sqrt(f) * 1e12)
	target := new(uint256.Int).Mul(&s.SqrtPriceX96, uint256.NewInt(scale))
	target.Div(target, uint256.NewInt(1e12))
	if target.Lt(clmm.MinSqrtRatio) || !target.Lt(clmm.MaxSqrtRatio) {
		return nil
	}
	var v *uint256.Int
	var err error
	if zeroForOne {
		v, err = clmm.Amount0Delta(target, &s.SqrtPriceX96, &s.Liquidity, true)
	} else {
		v, err = clmm.Amount1Delta(&s.SqrtPriceX96, target, &s.Liquidity, true)
	}
	if err != nil {
		return nil
	}
	return v
}

// abiString decodes a string return (or a bytes32 one, as some old tokens do).
func abiString(r multicall.Result) string {
	b := r.Data
	if !r.OK || len(b) < 32 {
		return ""
	}
	if len(b) >= 96 {
		off := new(uint256.Int).SetBytes32(b[:32])
		if off.IsUint64() && off.Uint64()+32 <= uint64(len(b)) {
			o := int(off.Uint64())
			l := new(uint256.Int).SetBytes32(b[o : o+32])
			if l.IsUint64() && o+32+int(l.Uint64()) <= len(b) {
				return string(b[o+32 : o+32+int(l.Uint64())])
			}
		}
	}
	return strings.TrimRight(string(b[:32]), "\x00")
}

type ckTally struct{ exact, diff, rangeMiss, rpcFail, bothFail int }

type ckResult struct {
	all        ckTally
	per        map[*ckPool]*ckTally
	rows       [][]string
	localTimes []time.Duration
	rpcTime    time.Duration
	rpcCalls   int
}

func (r *ckResult) pct(q float64) time.Duration {
	if len(r.localTimes) == 0 {
		return 0
	}
	return r.localTimes[min(len(r.localTimes)-1, int(q*float64(len(r.localTimes))))]
}

// quoteDiff quotes both directions x moves of every pool locally (p.snap) and with the venue's QuoterV2 at block
// (chunks of 30 quotes per eth_call), and tallies wei-exact matches of amountOut and sqrtPriceX96After.
func quoteDiff(ctx context.Context, rpc multicall.Caller, mc string, live []*ckPool, moves []float64, block any) (*ckResult, error) {
	var cases []*ckCase
	for _, p := range live {
		for _, z := range []bool{true, false} {
			for _, m := range moves {
				in := sizeFor(p.snap, z, m)
				if in == nil || in.IsZero() {
					continue
				}
				c := &ckCase{pool: p, zeroForOne: z, move: m, in: in}
				t0 := time.Now()
				c.local, c.localErr = p.snap.ExactIn(in, z)
				c.localTime = time.Since(t0)
				cases = append(cases, c)
			}
		}
	}
	r := &ckResult{per: map[*ckPool]*ckTally{}}
	for at := 0; at < len(cases); at += 30 {
		part := cases[at:min(at+30, len(cases))]
		calls := make([]multicall.Call, 0, len(part))
		for _, c := range part {
			in, out := c.pool.t0.a, c.pool.t1.a
			if !c.zeroForOne {
				in, out = out, in
			}
			rt := dexquote.Route{Venue: c.pool.venue, Hops: []dexquote.Hop{{In: in, Out: out, Param: c.pool.param}}}
			calls = append(calls, multicall.Call{Target: c.pool.venue.Quoter, Data: rt.Calldata(c.in)})
		}
		t0 := time.Now()
		res, err := multicall.Do(ctx, rpc, mc, calls, block)
		r.rpcTime += time.Since(t0)
		r.rpcCalls++
		if err != nil {
			return nil, fmt.Errorf("quoter: %w", err)
		}
		for i, x := range res {
			if x.OK && len(x.Data) >= 64 { // (amountOut, sqrtPriceX96After, initializedTicksCrossed, gasEstimate)
				part[i].rpcOut = new(uint256.Int).SetBytes32(x.Data[:32])
				part[i].rpcSqrt = new(uint256.Int).SetBytes32(x.Data[32:64])
			}
		}
	}
	for _, c := range cases {
		t := r.per[c.pool]
		if t == nil {
			t = &ckTally{}
			r.per[c.pool] = t
		}
		verdict := ""
		switch {
		case c.localErr != nil && c.rpcOut == nil:
			t.bothFail++
			verdict = "both-fail"
		case c.localErr != nil:
			t.rangeMiss++
			verdict = "local-refused:" + c.localErr.Error()
		case c.rpcOut == nil:
			t.rpcFail++
			verdict = "quoter-failed"
		case c.local.Out.Eq(c.rpcOut) && c.local.SqrtAfter.Eq(c.rpcSqrt):
			t.exact++
			verdict = "exact"
			r.localTimes = append(r.localTimes, c.localTime)
		default:
			t.diff++
			verdict = "DIFF"
			r.localTimes = append(r.localTimes, c.localTime)
		}
		dir := "1->0"
		if c.zeroForOne {
			dir = "0->1"
		}
		lo, ro := "", ""
		if c.localErr == nil {
			lo = c.local.Out.Dec()
		}
		if c.rpcOut != nil {
			ro = c.rpcOut.Dec()
		}
		r.rows = append(r.rows, []string{c.pool.venue.Name, c.pool.t0.sym + "/" + c.pool.t1.sym, strconv.FormatInt(c.pool.param, 10),
			c.pool.addr, strconv.FormatUint(c.pool.snap.FeePips, 10), strconv.Itoa(c.pool.snap.TickSpacing), strconv.Itoa(len(c.pool.snap.Net)),
			dir, strconv.FormatFloat(c.move, 'f', -1, 64), c.in.Dec(), lo, ro, verdict, strconv.Itoa(c.local.Crossed),
			strconv.FormatInt(c.localTime.Microseconds(), 10)})
	}
	for _, t := range r.per {
		r.all.exact += t.exact
		r.all.diff += t.diff
		r.all.rangeMiss += t.rangeMiss
		r.all.rpcFail += t.rpcFail
		r.all.bothFail += t.bothFail
	}
	sort.Slice(r.localTimes, func(i, j int) bool { return r.localTimes[i] < r.localTimes[j] })
	return r, nil
}

// followCheck (X5 step 2): a clmm.Book follows new blocks for d; every driftEvery blocks it proves the book
// (a) equals a fresh load at that block and (b) quotes == QuoterV2 at that block. Exit 1 on any difference.
func followCheck(ctx context.Context, rpc, lrpc *eth.Client, mc string, live []*ckPool, moves []float64, venues []dexquote.Venue,
	span int, d time.Duration, driftEvery int) int {
	book := &clmm.Book{RPC: rpc, Multicall: mc, Span: span, FeeEvery: 30,
		Logs: func(ctx context.Context, hash string, addrs []string) ([]eth.Log, error) {
			var all []eth.Log // in chunks of 10 addresses (publicnode's limit; one call on most RPCs' limits)
			for at := 0; at < len(addrs); at += 10 {
				l, err := lrpc.LogsByBlockHash(ctx, hash, addrs[at:min(at+10, len(addrs))])
				if err != nil {
					return nil, err
				}
				all = append(all, l...)
			}
			return all, nil
		}}
	// step 3 plumbing: the M1 quote path (Quoter.BestOut with the book as Local) vs the plain quoter, same block
	pr := &dexquote.PoolRouter{RPC: rpc, Multicall: mc}
	bq := &dexquote.BookQuoter{Book: book, Pools: pr, Async: func(f func()) { f() }}
	withBook := &dexquote.Quoter{RPC: rpc, Multicall: mc, Venues: venues, Chunk: 30, Local: bq}
	plain := &dexquote.Quoter{RPC: rpc, Multicall: mc, Venues: venues, Chunk: 30}
	routes := pathRoutes(live, 12)
	var pathSame, pathDiff, pathLocal int
	head, err := rpc.BlockNumber(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, "follow:", err)
		return 1
	}
	h, err := chain.HeaderBy(ctx, rpc, "eth_getBlockByNumber", eth.Qty(head-1))
	if err != nil {
		fmt.Fprintln(os.Stderr, "follow:", err)
		return 1
	}
	book.Start(h)
	for _, p := range live {
		if err := book.AddPool(ctx, p.addr, p.venue.Kind == dexquote.CL); err != nil {
			fmt.Fprintf(os.Stderr, "follow: add %s: %v\n", p.label(), err)
			return 1
		}
	}
	fmt.Printf("\nfollow: %d pools loaded at block %d, following for %v (drift + quote check every %d blocks)\n",
		len(live), h.Number, d, driftEvery)
	end := time.Now().Add(d)
	prev := h
	fails := 0
	var checks, stateBad, poolsChecked int
	var q ckTally
	for time.Now().Before(end) {
		tip, err := rpc.BlockNumber(ctx)
		if err != nil {
			fmt.Fprintln(os.Stderr, "follow: block number:", err)
			time.Sleep(2 * time.Second)
			continue
		}
		if tip <= prev.Number+1 {
			time.Sleep(700 * time.Millisecond)
			continue
		}
		for m := prev.Number + 1; m < tip && time.Now().Before(end); m++ { // 1 block behind the tip
			nh, err := chain.HeaderBy(ctx, rpc, "eth_getBlockByNumber", eth.Qty(m))
			if err != nil {
				fmt.Fprintln(os.Stderr, "follow: header:", err)
				break
			}
			if nh.Parent != prev.Hash { // reorg: undo our last block; the gap reloads every pool
				fmt.Printf("  reorg at %d: parent %s, we had %s\n", m, nh.Parent, prev.Hash)
				book.Revert([]chain.Header{prev})
			}
			if err := book.ApplyBlock(ctx, nh); err != nil {
				fails++
				fmt.Printf("  block %d: %v (try %d; the same block again next round)\n", m, err, fails)
				if fails >= 10 {
					fmt.Println("verdict: ⚠️ cannot fetch logs from this RPC (use --logs-rpc)")
					return 1
				}
				time.Sleep(2 * time.Second)
				break
			}
			fails = 0
			prev = nh
			if driftEvery > 0 && int(nh.Number-h.Number)%driftEvery == 0 {
				diffs, n, err := book.Drift(ctx)
				if err != nil {
					fmt.Fprintln(os.Stderr, "follow: drift:", err)
					return 1
				}
				for _, p := range live { // quotes from the book's state vs the quoter, same block
					p.snap = book.Snapshot(p.addr)
				}
				var cur []*ckPool
				for _, p := range live {
					if p.snap != nil {
						cur = append(cur, p)
					}
				}
				r, err := quoteDiff(ctx, rpc, mc, cur, moves, map[string]any{"blockHash": nh.Hash})
				if err != nil {
					fmt.Fprintln(os.Stderr, "follow:", err)
					return 1
				}
				// the M1 path: BestOut with the book vs without, same block, single + 2-hop routes
				for _, rt := range routes {
					snap := book.Snapshot(rt.first)
					if snap == nil {
						continue // reloading
					}
					amt := sizeFor(snap, less0(rt.r), 0.003)
					if amt == nil {
						continue
					}
					amts := []*uint256.Int{amt}
					a, err1 := withBook.BestOut(ctx, []dexquote.Route{rt.r}, amts, nh.Hash)
					b, err2 := plain.BestOut(ctx, []dexquote.Route{rt.r}, amts, nh.Hash)
					if err1 != nil || err2 != nil || a[0].Out == nil || b[0].Out == nil {
						continue
					}
					if a[0].Out.Eq(b[0].Out) {
						pathSame++
					} else {
						pathDiff++
						fmt.Printf("    PATH DIFF %s: book %s quoter %s\n", rt.r.Key(), a[0].Out.Dec(), b[0].Out.Dec())
					}
				}
				pathLocal = int(bq.Local.Load())
				checks++
				poolsChecked += n
				stateBad += len(diffs)
				q.exact += r.all.exact
				q.diff += r.all.diff
				q.rangeMiss += r.all.rangeMiss
				st := book.StatsNow()
				fmt.Printf("  block %d: state %d/%d pools exact · quotes exact %d DIFF %d refused %d · logs %d (swap %d mint %d burn %d) reloads %d (edge %d bad %d dirty %d fail %d) fee changes %d\n",
					nh.Number, n-len(diffs), n, r.all.exact, r.all.diff, r.all.rangeMiss, st.Logs, st.Swaps, st.Mints, st.Burns,
					st.Reloads, st.ReloadEdge, st.ReloadBad, st.ReloadDirty, st.ReloadFail, st.FeeChanges)
				for a, dd := range diffs {
					fmt.Printf("    DRIFT %s: %v\n", a, dd[:min(4, len(dd))])
				}
			}
		}
	}
	st := book.StatsNow()
	fmt.Printf("\nFOLLOW (OBSERVED): %d blocks, %d logs applied (swap %d · mint %d · burn %d), gaps %d, reloads %d (edge %d · bad log %d · dirty %d · failed %d), fee changes %d\n",
		st.Blocks, st.Logs, st.Swaps, st.Mints, st.Burns, st.Gaps, st.Reloads, st.ReloadEdge, st.ReloadBad, st.ReloadDirty, st.ReloadFail, st.FeeChanges)
	fmt.Printf("checks: %d · pool states compared %d, drifted %d · quotes from the book exact %d · DIFF %d · refused %d\n",
		checks, poolsChecked, stateBad, q.exact, q.diff, q.rangeMiss)
	fmt.Printf("M1 quote path (dexquote.Quoter + BookQuoter vs QuoterV2): %d routes x checks, same %d · DIFF %d · answered locally %d\n",
		len(routes), pathSame, pathDiff, pathLocal)
	if stateBad > 0 || q.diff > 0 || pathDiff > 0 {
		fmt.Println("verdict: ❌ the book drifted from the chain")
		return 1
	}
	if checks == 0 {
		fmt.Println("verdict: ⚠️ no check ran (follow longer)")
		return 1
	}
	fmt.Println("verdict: ✅ the book stayed exact from logs alone (state + quotes)")
	return 0
}

type ckRoute struct {
	r     dexquote.Route
	first string // the first hop's pool (sizes the swap)
}

// less0: does the route's first hop sell token0 (the lower address)?
func less0(r dexquote.Route) bool {
	h := r.Hops[0]
	return strings.ToLower(h.In.String()) < strings.ToLower(h.Out.String())
}

// pathRoutes: every live pool as a direct route (token1 -> token0), plus up to max 2-hop routes A -> B -> C
// through two pools that share B (same venue, as the quoter's quoteExactInput needs).
func pathRoutes(live []*ckPool, max int) []ckRoute {
	var out []ckRoute
	for _, p := range live {
		out = append(out, ckRoute{dexquote.Route{Venue: p.venue, Hops: []dexquote.Hop{{In: p.t1.a, Out: p.t0.a, Param: p.param}}}, p.addr})
	}
	n := 0
	for _, p := range live {
		for _, q := range live {
			if n >= max || p == q || p.venue != q.venue {
				continue
			}
			var a, b, c dexquote.Addr
			switch {
			case p.t1.a == q.t0.a:
				a, b, c = p.t0.a, p.t1.a, q.t1.a
			case p.t0.a == q.t0.a:
				a, b, c = p.t1.a, p.t0.a, q.t1.a
			default:
				continue
			}
			if a == c {
				continue
			}
			out = append(out, ckRoute{dexquote.Route{Venue: p.venue, Hops: []dexquote.Hop{{In: a, Out: b, Param: p.param},
				{In: b, Out: c, Param: q.param}}}, p.addr})
			n++
		}
	}
	return out
}

// splitCheck (X10 step 1): for every pair with >= 2 loaded pools, both directions, sizes from the deepest pool:
// best single pool vs clmm.BestSplit over all of them (exact outputs, same block). OBSERVED gain in bps.
func splitCheck(live []*ckPool, moves []float64) {
	type pair struct{ a, b dexquote.Addr }
	groups := map[pair][]*ckPool{}
	var order []pair
	for _, p := range live {
		k := pair{p.t0.a, p.t1.a}
		if groups[k] == nil {
			order = append(order, k)
		}
		groups[k] = append(groups[k], p)
	}
	fmt.Printf("\nsplit (X10, OBSERVED, exact local quotes at the same block): best single pool vs greedy split over the pair's pools\n")
	fmt.Printf("%-16s %-11s %7s %5s %12s %10s %15s %s\n", "pair", "side", "move", "used", "single out", "gain bps", "gain (out tok)", "split ms")
	var gains []float64
	refused := 0
	for _, k := range order {
		ps := groups[k]
		if len(ps) < 2 {
			continue
		}
		deep := ps[0]
		for _, p := range ps {
			if p.snap.Liquidity.Gt(&deep.snap.Liquidity) {
				deep = p
			}
		}
		for _, z := range []bool{true, false} {
			legs := make([]clmm.Leg, len(ps))
			for i, p := range ps {
				legs[i] = clmm.Leg{Pool: p.snap, ZeroForOne: z}
			}
			outTok, dir := deep.t1, "sell "+deep.t0.sym
			if !z {
				outTok, dir = deep.t0, "sell "+deep.t1.sym
			}
			for _, m := range moves {
				amt := sizeFor(deep.snap, z, m)
				if amt == nil || amt.IsZero() {
					continue
				}
				if _, alone := clmm.BestSingle([]clmm.Leg{{Pool: deep.snap, ZeroForOne: z}}, amt); alone == nil {
					refused++ // the deepest pool alone leaves its loaded ticks: "single" would be a shallow pool (no fair baseline)
					continue
				}
				_, single := clmm.BestSingle(legs, amt)
				t0 := time.Now()
				sp, err := clmm.BestSplit(legs, amt, 64)
				ms := float64(time.Since(t0).Microseconds()) / 1000
				if single == nil || err != nil {
					continue
				}
				g := new(uint256.Int).Sub(sp.Out, single)
				if sp.Out.Lt(single) {
					g.SetUint64(0)
				}
				gf, _ := new(big.Float).SetInt(g.ToBig()).Float64()
				sf, _ := new(big.Float).SetInt(single.ToBig()).Float64()
				bps := gf / sf * 1e4
				gains = append(gains, bps)
				used := 0
				for _, in := range sp.In {
					if !in.IsZero() {
						used++
					}
				}
				fmt.Printf("%-16s %-11s %7g %2d/%-2d %12.4g %10.2f %10.4g %s %.2f\n", deep.t0.sym+"/"+deep.t1.sym, dir, m,
					used, len(ps), sf/math.Pow10(outTok.dec), bps, gf/math.Pow10(outTok.dec), outTok.sym, ms)
			}
		}
	}
	if len(gains) == 0 {
		fmt.Println("split: no pair with 2+ pools")
		return
	}
	sort.Float64s(gains)
	q := func(p float64) float64 { return gains[min(len(gains)-1, int(p*float64(len(gains))))] }
	fmt.Printf("split gain over the best single pool: %d cases · p10 %.2f · median %.2f · p90 %.2f · max %.2f bps (OBSERVED; before the gas of extra legs)\n",
		len(gains), q(0.1), q(0.5), q(0.9), gains[len(gains)-1])
	fmt.Printf("split: %d cases skipped (the deepest pool alone refused the size: widen --span)\n", refused)
}

// v2Check: every Aerodrome V2 pool (volatile + stable) of every token pair, local AmountOut vs the pool's
// getAmountOut(amount, tokenIn) at the same block, both directions, sizes = moves x the input reserve.
func v2Check(ctx context.Context, rpc multicall.Caller, mc string, venues []dexquote.Venue, toks []ckToken, moves []float64, blk string) int {
	var aero *dexquote.Venue
	for i := range venues {
		if venues[i].Kind == dexquote.Solidly {
			aero = &venues[i]
		}
	}
	if aero == nil {
		fmt.Println("v2: no Solidly venue in the config")
		return 1
	}
	var calls []multicall.Call
	type key struct {
		t0, t1 ckToken
		stable int64
	}
	var keys []key
	for i := range toks {
		for j := i + 1; j < len(toks); j++ {
			t0, t1 := toks[i], toks[j]
			if strings.ToLower(t1.a.String()) < strings.ToLower(t0.a.String()) {
				t0, t1 = t1, t0
			}
			for _, st := range []int64{0, 1} {
				calls = append(calls, dexquote.PoolCall(dexquote.Solidly, aero.Factory, dexquote.Hop{In: t0.a, Out: t1.a, Param: st}))
				keys = append(keys, key{t0, t1, st})
			}
		}
	}
	res, err := multicall.Do(ctx, rpc, mc, calls, blk)
	if err != nil {
		fmt.Println("v2: getPool:", err)
		return 1
	}
	selOut := sel4("getAmountOut(uint256,address)")
	exact, diff, fail := 0, 0, 0
	fmt.Printf("\nAERODROME V2 (local vs pool.getAmountOut, same block)\n%-22s %-7s %6s %6s %5s\n", "pair", "type", "fee", "exact", "DIFF")
	for i, r := range res {
		addr, ok := dexquote.PoolAt(r)
		if !ok {
			continue
		}
		p, err := clmm.LoadV2(ctx, rpc, mc, addr.String(), blk)
		if err != nil || p.R0.IsZero() || p.R1.IsZero() {
			continue
		}
		var cs []multicall.Call
		type cse struct {
			z  bool
			in *uint256.Int
		}
		var cases []cse
		for _, z := range []bool{true, false} {
			rin := &p.R0
			tin := keys[i].t0.a
			if !z {
				rin, tin = &p.R1, keys[i].t1.a
			}
			for _, m := range moves {
				in := new(uint256.Int).Div(new(uint256.Int).Mul(rin, uint256.NewInt(uint64(m*1e9))), uint256.NewInt(1e9))
				if in.IsZero() {
					continue
				}
				var w [64]byte
				in.WriteToSlice(w[:32])
				copy(w[44:64], tin[:])
				cs = append(cs, multicall.Call{Target: addr.String(), Data: append(append([]byte{}, selOut...), w[:]...)})
				cases = append(cases, cse{z, in})
			}
		}
		out, err := multicall.Do(ctx, rpc, mc, cs, blk)
		if err != nil {
			fmt.Println("v2: getAmountOut:", err)
			return 1
		}
		e, dd := 0, 0
		for k, c := range cases {
			local, lerr := p.AmountOut(c.in, c.z)
			if !out[k].OK || len(out[k].Data) < 32 {
				if lerr == nil {
					fail++
				}
				continue
			}
			chain := new(uint256.Int).SetBytes32(out[k].Data[:32])
			if lerr == nil && local.Eq(chain) {
				e++
			} else {
				dd++
				fmt.Printf("    DIFF %s z=%v in %s: local %v (%v) pool %s\n", addr, c.z, c.in, local, lerr, chain)
			}
		}
		typ := "volatile"
		if p.Stable {
			typ = "stable"
		}
		fmt.Printf("%-22s %-7s %6d %6d %5d\n", keys[i].t0.sym+"/"+keys[i].t1.sym, typ, p.FeeBps, e, dd)
		exact += e
		diff += dd
	}
	fmt.Printf("V2 ALL (OBSERVED, block %s): exact %d · DIFF %d · pool reverted where we did not %d\n", blk, exact, diff, fail)
	if diff > 0 || fail > 0 {
		fmt.Println("verdict: ❌ Aerodrome V2 local maths differs")
		return 1
	}
	fmt.Println("verdict: ✅ Aerodrome V2 local quotes are wei-exact")
	return 0
}
