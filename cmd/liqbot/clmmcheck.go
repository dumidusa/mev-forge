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
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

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
		calls = append(calls, multicall.Call{Target: t.a.String(), Data: sel4("symbol()")})
	}
	res, err := multicall.Do(ctx, rpc, mc, calls, blk)
	if err != nil {
		fmt.Fprintln(os.Stderr, "clmm-check: symbols:", err)
		return 1
	}
	for i := range toks {
		toks[i].sym = abiString(res[i])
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

	// 4. the cases: both directions x moves, sized at the current liquidity; quote locally (timed)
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

	// 5. the same swaps through the venue's QuoterV2, same block (chunks of 30 quotes per eth_call)
	var rpcTime time.Duration
	var rpcCalls int
	for at := 0; at < len(cases); at += 30 {
		part := cases[at:min(at+30, len(cases))]
		calls = calls[:0]
		for _, c := range part {
			in, out := c.pool.t0.a, c.pool.t1.a
			if !c.zeroForOne {
				in, out = out, in
			}
			r := dexquote.Route{Venue: c.pool.venue, Hops: []dexquote.Hop{{In: in, Out: out, Param: c.pool.param}}}
			calls = append(calls, multicall.Call{Target: c.pool.venue.Quoter, Data: r.Calldata(c.in)})
		}
		t0 := time.Now()
		res, err := multicall.Do(ctx, rpc, mc, calls, blk)
		rpcTime += time.Since(t0)
		rpcCalls++
		if err != nil {
			fmt.Fprintln(os.Stderr, "clmm-check: quoter:", err)
			return 1
		}
		for i, r := range res {
			if r.OK && len(r.Data) >= 64 { // (amountOut, sqrtPriceX96After, initializedTicksCrossed, gasEstimate)
				part[i].rpcOut = new(uint256.Int).SetBytes32(r.Data[:32])
				part[i].rpcSqrt = new(uint256.Int).SetBytes32(r.Data[32:64])
			}
		}
	}

	// 6. compare + report
	type tally struct{ exact, diff, rangeMiss, rpcFail, bothFail int }
	var all tally
	per := map[*ckPool]*tally{}
	var localTimes []time.Duration
	var rows [][]string
	for _, c := range cases {
		t := per[c.pool]
		if t == nil {
			t = &tally{}
			per[c.pool] = t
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
			localTimes = append(localTimes, c.localTime)
		default:
			t.diff++
			verdict = "DIFF"
			localTimes = append(localTimes, c.localTime)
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
		rows = append(rows, []string{c.pool.venue.Name, c.pool.t0.sym + "/" + c.pool.t1.sym, strconv.FormatInt(c.pool.param, 10),
			c.pool.addr, strconv.FormatUint(c.pool.snap.FeePips, 10), strconv.Itoa(c.pool.snap.TickSpacing), strconv.Itoa(len(c.pool.snap.Net)),
			dir, strconv.FormatFloat(c.move, 'f', -1, 64), c.in.Dec(), lo, ro, verdict, strconv.Itoa(c.local.Crossed),
			strconv.FormatInt(c.localTime.Microseconds(), 10)})
	}
	fmt.Printf("\n%-32s %-6s %-6s %6s %5s %5s %6s %6s %8s\n", "pool (venue pair param)", "fee", "ticks", "cases", "exact", "DIFF", "range", "q-fail", "load ms")
	for _, p := range live {
		t := per[p]
		if t == nil {
			continue
		}
		fmt.Printf("%-32s %-6d %-6d %6d %5d %5d %6d %6d %8d\n", p.label(), p.snap.FeePips, len(p.snap.Net),
			t.exact+t.diff+t.rangeMiss+t.rpcFail+t.bothFail, t.exact, t.diff, t.rangeMiss, t.rpcFail, p.loadTime.Milliseconds())
		all.exact += t.exact
		all.diff += t.diff
		all.rangeMiss += t.rangeMiss
		all.rpcFail += t.rpcFail
		all.bothFail += t.bothFail
	}
	sort.Slice(localTimes, func(i, j int) bool { return localTimes[i] < localTimes[j] })
	pct := func(q float64) time.Duration {
		if len(localTimes) == 0 {
			return 0
		}
		return localTimes[min(len(localTimes)-1, int(q*float64(len(localTimes))))]
	}
	fmt.Printf("\nALL (OBSERVED, block %d): %d pools, %d quotes compared: exact %d · DIFF %d · local refused (outside loaded words) %d · quoter failed %d · both failed %d\n",
		n, len(live), all.exact+all.diff, all.exact, all.diff, all.rangeMiss, all.rpcFail, all.bothFail)
	if rpcCalls > 0 {
		fmt.Printf("speed: local quote p50 %v p99 %v · quoter eth_call %v per call of <= 30 quotes (%d calls, this machine)\n",
			pct(0.5), pct(0.99), (rpcTime / time.Duration(rpcCalls)).Round(time.Millisecond), rpcCalls)
	}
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
