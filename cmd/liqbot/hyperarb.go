package main

// Idea F step 1, DRY RUN: `liqbot hyper-arb` follows HyperEVM blocks and finds two-pool arbitrage gaps on the venues
// results/72 verified, sized with the EXACT local pool maths (internal/clmm: Uniswap V3 forks + Uniswap V2 forks,
// searched by internal/modules/backrun.Best). It logs "would send: profit $X, gas $Y" and NEVER signs or sends;
// it needs no key.
//
//	every --poll: header("latest") ─► eth_getLogs(our pools, last+1..head) ─► Book.ApplyLogs block by block
//	   ─► at the head: every pair, every (cheap pool, dear pool): Best(Y → X → Y) ≤ min(--max-usd, Morpho's Y balance)
//	   ─► NET = GROSS − gas (gas x (base fee + --prio-gwei) x HYPE) ─► gap tracker: opened / still open / closed
//
// Range mode (no per-block header or receipts): the public node allows ~30-40 requests/min (OBSERVED 2026-11-22),
// HyperEVM makes 1 block/s. State is read BY NUMBER (Book.BlockRef). A gap still open at the next poll is what a tx
// sent at first sight (landing 1 block later) would have found: the "catchable" UPPER bound for us.
//
// Flash source for the real bot (step 2): Morpho Blue flashLoan, fee 0 (results/72) -> sizes are capped by Morpho's
// balance of the start token. Algebra / PancakeSwap-V3-style / V4-style venues are NOT simulated (tools/hyperevm_arb_pools.py).

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"flag"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/chainconf"
	"github.com/dumidu/mev-sim/internal/clmm"
	"github.com/dumidu/mev-sim/internal/dexquote"
	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/dumidu/mev-sim/internal/modules/backrun"
	"github.com/dumidu/mev-sim/internal/multicall"
	"github.com/holiman/uint256"
)

// topicV2Swap (mevshare.go) = Uniswap V2 Swap(address,uint256,uint256,uint256,uint256,address): here only for the
// V2 fee check (hyperarb_test.go pins it).

type haPoolCfg struct {
	Address     string  `json:"address"`
	Venue       string  `json:"venue"`
	Kind        string  `json:"kind"` // v3 | v2
	Factory     string  `json:"factory"`
	Token0      string  `json:"token0"`
	Token1      string  `json:"token1"`
	Fee         *int64  `json:"fee"`
	TickSpacing *int64  `json:"tick_spacing"`
	V2FeeBps    *uint64 `json:"v2_fee_bps"`
	VerifiedBy  string  `json:"verified_by"`
	Swaps       int     `json:"swaps"`
}

type haConfig struct {
	Pools []haPoolCfg `json:"pools"`
}

// haLookup = the factory call whose answer must be the pool (the study's verification, repeated at start)
func haLookup(p haPoolCfg) (multicall.Call, error) {
	t0, e0 := eth.ParseBytes(p.Token0)
	t1, e1 := eth.ParseBytes(p.Token1)
	if e0 != nil || e1 != nil || len(t0) != 20 || len(t1) != 20 {
		return multicall.Call{}, fmt.Errorf("pool %s: bad token address", p.Address)
	}
	w := func(b []byte) []byte { x := make([]byte, 32); copy(x[12:], b); return x }
	args := append(w(t0), w(t1)...)
	switch {
	case p.Kind == "v2":
		return multicall.Call{Target: p.Factory, Data: append(sel4("getPair(address,address)"), args...)}, nil
	case p.VerifiedBy == "getPool(fee)" && p.Fee != nil:
		return multicall.Call{Target: p.Factory, Data: append(append(sel4("getPool(address,address,uint24)"), args...), word32i(*p.Fee)...)}, nil
	case p.VerifiedBy == "getPool(tickSpacing)" && p.TickSpacing != nil:
		return multicall.Call{Target: p.Factory, Data: append(append(sel4("getPool(address,address,int24)"), args...), word32i(*p.TickSpacing)...)}, nil
	}
	return multicall.Call{}, fmt.Errorf("pool %s: no lookup for %s/%s", p.Address, p.Kind, p.VerifiedBy)
}

// word32i = a signed int as a 32-byte two's complement ABI word
func word32i(v int64) []byte {
	b := make([]byte, 32)
	u := uint64(v)
	if v < 0 {
		for i := range b[:24] {
			b[i] = 0xff
		}
	}
	for i := 0; i < 8; i++ {
		b[31-i] = byte(u >> (8 * i))
	}
	return b
}

// haGasUSD = gas x (base fee + priority) x USD per wei of the gas token
func haGasUSD(gas, baseFeeWei uint64, prioGwei, usdPerWei float64) float64 {
	return float64(gas) * (float64(baseFeeWei) + prioGwei*1e9) * usdPerWei
}

// haV2FeeCheck: a Uniswap V2 Swap log + the Sync log the pair emitted just before it (same tx) -> did the pair pay
// exactly what our classic maths says at feeBps? pre-swap reserves = post (Sync) - in + out. "exact" = out equals
// our getAmountOut (the router asked for the full amount: fee confirmed) · "below" = paid less (a caller asked for
// less: says nothing) · "above" = paid MORE than our maths allows = the real fee is LOWER than feeBps (⚠ wrong fee).
func haV2FeeCheck(swap, sync eth.Log, feeBps uint64) string {
	if len(swap.Data) < 128 || len(sync.Data) < 64 {
		return "skip"
	}
	word := func(b []byte, i int) *uint256.Int { return new(uint256.Int).SetBytes32(b[32*i : 32*i+32]) }
	in0, in1, out0, out1 := word(swap.Data, 0), word(swap.Data, 1), word(swap.Data, 2), word(swap.Data, 3)
	post0, post1 := word(sync.Data, 0), word(sync.Data, 1)
	var in, out *uint256.Int
	var zeroForOne bool
	switch {
	case !in0.IsZero() && in1.IsZero() && out0.IsZero() && !out1.IsZero():
		in, out, zeroForOne = in0, out1, true
	case in0.IsZero() && !in1.IsZero() && !out0.IsZero() && out1.IsZero():
		in, out, zeroForOne = in1, out0, false
	default:
		return "skip" // a two-sided / flash-swap shape
	}
	p := &clmm.V2Pool{Classic: true, FeeBps: feeBps}
	r0 := new(uint256.Int).Add(post0, out0)
	r1 := new(uint256.Int).Add(post1, out1)
	if r0.Lt(in0) || r1.Lt(in1) {
		return "skip"
	}
	p.R0.Sub(r0, in0)
	p.R1.Sub(r1, in1)
	want, err := p.AmountOut(in, zeroForOne)
	if err != nil {
		return "skip"
	}
	switch {
	case out.Eq(want):
		return "exact"
	case out.Lt(want):
		return "below"
	}
	return "above"
}

// haObs = one profitable gap seen at a poll; haGap = its life across polls
type haObs struct {
	key, pair, buy, sell        string
	gross, net, size, gas, prof float64
}

type haGap struct {
	haObs
	first, last, closedAt uint64
	polls                 int // polls it was seen open in a row
	maxNet                float64
}

type haTracker struct {
	open map[string]*haGap
	done []*haGap
}

// step: the gaps seen at this poll (block = the head evaluated). New key -> opened; known key -> still open; a known
// key not seen -> closed at this block.
func (t *haTracker) step(block uint64, seen []haObs) (opened, closed []*haGap) {
	if t.open == nil {
		t.open = map[string]*haGap{}
	}
	now := map[string]bool{}
	for _, o := range seen {
		now[o.key] = true
		if g := t.open[o.key]; g != nil {
			g.last, g.polls = block, g.polls+1
			g.maxNet = math.Max(g.maxNet, o.net)
			continue
		}
		g := &haGap{haObs: o, first: block, last: block, polls: 1, maxNet: o.net}
		t.open[o.key] = g
		opened = append(opened, g)
	}
	keys := make([]string, 0, len(t.open))
	for k := range t.open {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if !now[k] {
			g := t.open[k]
			g.closedAt = block
			delete(t.open, k)
			t.done = append(t.done, g)
			closed = append(closed, g)
		}
	}
	return opened, closed
}

// haLegs: the two exact legs of Y -> X (on buy) -> Y (on sell). yIs0 = Y is the pair's token0.
func haLegs(buyCL, sellCL *clmm.Snapshot, buyV2, sellV2 *clmm.V2Pool, yIs0 bool) (backrun.Leg, backrun.Leg) {
	var buy, sell backrun.Leg
	if buyCL != nil {
		buy = backrun.CLLeg(buyCL, yIs0) // sell Y: zeroForOne when Y is token0
	} else {
		buy = backrun.V2Leg(buyV2, yIs0)
	}
	if sellCL != nil {
		sell = backrun.CLLeg(sellCL, !yIs0) // sell X back
	} else {
		sell = backrun.V2Leg(sellV2, !yIs0)
	}
	return buy, sell
}

// haProbeOK: does a tiny input already make money? (profit is concave in the input: if the first unit loses, every
// size loses -> skip the full search)
func haProbeOK(buy, sell backrun.Leg, probe *uint256.Int) bool {
	if probe == nil || probe.IsZero() {
		return false
	}
	mid, err := buy(probe)
	if err != nil || mid.IsZero() {
		return false
	}
	out, err := sell(mid)
	return err == nil && out.Gt(probe)
}

type haPool struct {
	m3Pool
	cfg haPoolCfg
}

func cmdHyperArb(args []string) int {
	fs := flag.NewFlagSet("hyper-arb", flag.ExitOnError)
	cfgPath := fs.String("config", "config/hyperevm.json", "chain config (multicall3, weth = WHYPE, usdc, morpho_blue)")
	poolsPath := fs.String("pools", "config/hyperevm_arb.json", "pool list (tools/hyperevm_arb_pools.py)")
	rpcURL := fs.String("rpc", envOr("HYPEREVM_RPC_URL", "https://rpc.hyperliquid.xyz/evm"), "HyperEVM RPC (env HYPEREVM_RPC_URL; public = no key)")
	rps := fs.Float64("rps", 0.6, "max requests per second (public node: ~30-40/min, OBSERVED)")
	poll := fs.Duration("poll", 4*time.Second, "how often to read the head + the new logs")
	d := fs.Duration("duration", time.Hour, "how long to follow")
	maxUSD := fs.Float64("max-usd", 2000, "largest arb input searched, USD (also capped by Morpho's balance)")
	minNet := fs.Float64("min-net-usd", 0.01, "log a gap when NET >= this")
	gas := fs.Uint64("gas", 320000, "gas per arb tx: HyperArb.arb() 294k (CL+CL) / 238k (CL+V2) on a fork + 21k base + calldata (OBSERVED 2026-11-23)")
	prio := fs.Float64("prio-gwei", 0.1, "priority fee we would pay (winners' gas price p50 0.19 gwei at base 0.1, results/72)")
	span := fs.Int("span", 3, "bitmap words loaded each side of the price word")
	maxRange := fs.Uint64("max-range", 200, "blocks per eth_getLogs (node limit 1,000)")
	outDir := fs.String("out-dir", "results/73-hyperevm-arb-dry", "where the CSV + report go")
	every := fs.Duration("report-every", 10*time.Minute, "print a running report this often")
	driftEvery := fs.Duration("drift-every", 5*time.Minute, "re-read a few pools from the chain and compare (exactness)")
	maxPools := fs.Int("max-pools", 0, "load at most N pools (0 = all; small sample first)")
	latestOnly := fs.String("latest-only", "auto", "the node's eth_call ignores the block parameter (auto = yes for rpc.hyperliquid.xyz, OBSERVED 2026-11-23)")
	_ = fs.Parse(args)

	cfg, err := chainconf.Load(*cfgPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "hyper-arb:", err)
		return 1
	}
	raw, err := os.ReadFile(*poolsPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "hyper-arb:", err)
		return 1
	}
	var pc haConfig
	if err := json.Unmarshal(raw, &pc); err != nil {
		fmt.Fprintln(os.Stderr, "hyper-arb: pools:", err)
		return 1
	}
	if *maxPools > 0 && len(pc.Pools) > *maxPools {
		pc.Pools = pc.Pools[:*maxPools]
	}
	ctx := context.Background()
	rpc := eth.NewClient(*rpcURL)
	rpc.MaxRetries = 4
	rpc.SetRPS(*rps)
	rpc.MaxThrottleRetries, rpc.MaxThrottleWait = 8, 30*time.Second
	rpc.OnThrottle = func(m string, w time.Duration) {
		fmt.Printf("  (rate-limited: %s, waiting %v)\n", m, w.Round(time.Second))
	}
	mc := cfg.Addr("multicall3")
	whype, usdc := strings.ToLower(cfg.Addr("weth")), strings.ToLower(cfg.Addr("usdc"))
	morpho := strings.ToLower(cfg.Addr("morpho_blue"))

	var start chain.Header
	for i := 0; ; i++ { // the head read can answer "invalid block height": bounded retries
		if start, err = chain.HeaderBy(ctx, rpc, "eth_getBlockByNumber", "latest"); err == nil && start.Number > 5 {
			break
		}
		if i == 5 {
			fmt.Fprintln(os.Stderr, "hyper-arb: head:", err)
			return 1
		}
		time.Sleep(3 * time.Second)
	}
	start.Number -= 3 // a few blocks back: the newest one is sometimes not served yet
	blk := eth.Qty(start.Number)

	// 1. verify every pool on-chain: factory() == the venue's factory AND the factory's lookup returns the pool
	var calls []multicall.Call
	var ok []bool
	for _, p := range pc.Pools {
		lk, err := haLookup(p)
		if err != nil {
			fmt.Fprintln(os.Stderr, "hyper-arb:", err)
			return 2
		}
		calls = append(calls, multicall.Call{Target: p.Address, Data: sel4("factory()")}, lk)
	}
	res, err := mcChunked(ctx, rpc, mc, calls, blk)
	if err != nil {
		fmt.Fprintln(os.Stderr, "hyper-arb: verify:", err)
		return 1
	}
	nOK := 0
	for i, p := range pc.Pools {
		f, ok1 := dexquote.PoolAt(res[2*i])
		got, ok2 := dexquote.PoolAt(res[2*i+1])
		good := ok1 && ok2 && strings.EqualFold(f.String(), p.Factory) && strings.EqualFold(got.String(), p.Address)
		ok = append(ok, good)
		if good {
			nOK++
		} else {
			fmt.Printf("  ❌ not verified, skipped: %s %s\n", p.Venue, p.Address)
		}
	}
	fmt.Printf("verify: %d / %d pools VERIFIED on-chain at block %d (factory() + factory lookup)\n", nOK, len(pc.Pools), start.Number)

	// 2. tokens (symbol + decimals) and pairs
	tokIdx := map[string]int{}
	var toks []ckToken
	for i, p := range pc.Pools {
		if !ok[i] {
			continue
		}
		for _, t := range []string{p.Token0, p.Token1} {
			t = strings.ToLower(t)
			if _, seen := tokIdx[t]; !seen {
				a, _ := dexquote.ParseAddr(t)
				tokIdx[t] = len(toks)
				toks = append(toks, ckToken{a: a})
			}
		}
	}
	calls = calls[:0]
	for _, t := range toks {
		calls = append(calls, multicall.Call{Target: t.a.String(), Data: sel4("symbol()")}, multicall.Call{Target: t.a.String(), Data: sel4("decimals()")},
			multicall.Call{Target: t.a.String(), Data: append(sel4("balanceOf(address)"), haWord20(morpho)...)})
	}
	if res, err = mcChunked(ctx, rpc, mc, calls, blk); err != nil {
		fmt.Fprintln(os.Stderr, "hyper-arb: tokens:", err)
		return 1
	}
	morphoBal := map[string]*uint256.Int{}
	for i := range toks {
		toks[i].sym = abiString(res[3*i])
		if toks[i].sym == "" {
			toks[i].sym = toks[i].a.String()[:8]
		}
		if r := res[3*i+1]; r.OK && len(r.Data) >= 32 {
			toks[i].dec = int(new(uint256.Int).SetBytes32(r.Data[:32]).Uint64())
		}
		bal := new(uint256.Int)
		if r := res[3*i+2]; r.OK && len(r.Data) >= 32 {
			bal.SetBytes32(r.Data[:32])
		}
		morphoBal[strings.ToLower(toks[i].a.String())] = bal
	}
	pairIdx := map[string]int{}
	var pairs []m3Pair
	var pools []haPool
	for i, p := range pc.Pools {
		if !ok[i] {
			continue
		}
		t0, t1 := toks[tokIdx[strings.ToLower(p.Token0)]], toks[tokIdx[strings.ToLower(p.Token1)]]
		k := strings.ToLower(p.Token0 + p.Token1)
		pi, seen := pairIdx[k]
		if !seen {
			pa := m3Pair{name: t0.sym + "/" + t1.sym, t0: t0, t1: t1, y: t0, yIs0: true}
			for _, pick := range []string{usdc, whype} { // count in USDC, else WHYPE, else token0
				if strings.EqualFold(t1.a.String(), pick) {
					pa.y, pa.yIs0 = t1, false
					break
				}
				if strings.EqualFold(t0.a.String(), pick) {
					break
				}
			}
			pi = len(pairs)
			pairIdx[k] = pi
			pairs = append(pairs, pa)
		}
		lbl := p.Venue
		if p.Fee != nil && p.Kind == "v3" {
			lbl = fmt.Sprintf("%s %d", p.Venue, *p.Fee)
		}
		pools = append(pools, haPool{m3Pool: m3Pool{addr: strings.ToLower(p.Address), label: lbl, pair: pi, v2: p.Kind == "v2"}, cfg: p})
	}

	// 3. the book: state by block NUMBER, every pool loaded at the start block
	book := &clmm.Book{RPC: rpc, Multicall: mc, Span: *span, FeeEvery: 30,
		BlockRef: func(h chain.Header) any { return eth.Qty(h.Number) }}
	lo := *latestOnly == "true" || (*latestOnly == "auto" && strings.Contains(*rpcURL, "rpc.hyperliquid.xyz"))
	if lo { // every load answers at "latest": bracket it with a head read (clmm.Book.Head)
		book.Head = func(ctx context.Context) (uint64, error) { return rpc.BlockNumber(ctx) }
		fmt.Println("node mode: LATEST-ONLY (eth_call ignores the block number): loads bracketed by a head read, Mint/Burn in the window -> reload")
	}
	book.Start(start)
	var loaded []haPool
	for i, p := range pools {
		if p.v2 {
			fee := uint64(30)
			if p.cfg.V2FeeBps != nil {
				fee = *p.cfg.V2FeeBps
			}
			err = book.AddV2Classic(ctx, p.addr, fee)
		} else {
			err = book.AddPool(ctx, p.addr, false)
		}
		if err != nil {
			fmt.Printf("  skip %s %s: %v\n", p.label, p.addr, err)
			continue
		}
		loaded = append(loaded, p)
		if (i+1)%20 == 0 {
			fmt.Printf("  loaded %d / %d pools ...\n", i+1, len(pools))
		}
	}
	byPair := map[int][]haPool{}
	for _, p := range loaded {
		byPair[p.pair] = append(byPair[p.pair], p)
	}
	var m3pools []m3Pool
	nPairs := 0
	for pi := range pairs {
		if len(byPair[pi]) >= 2 {
			nPairs++
			for _, p := range byPair[pi] {
				m3pools = append(m3pools, p.m3Pool)
			}
		}
	}
	addrs := book.Pools()
	fmt.Printf("hyper-arb: block %d · %d pools loaded on %d pairs with 2+ pools · poll %v · following %v · DRY RUN, sends nothing\n",
		start.Number, len(loaded), nPairs, *poll, *d)
	if nPairs == 0 {
		fmt.Println("verdict: ⚠️ no pair has 2+ loaded pools")
		return 1
	}

	// 4. follow
	topics := [][]string{{clmm.TopicSwap, clmm.TopicMint, clmm.TopicBurn, clmm.TopicSyncClassic, topicV2Swap}}
	var tr haTracker
	feeCheck := map[string]int{}
	var polls, evals, fails, exact, drift, driftSkip, blocks int
	var evalTime time.Duration
	var bestSeen float64
	var bestPair string
	t0 := time.Now()
	end, nextReport, nextDrift := t0.Add(*d), t0.Add(*every), t0.Add(*driftEvery)
	last := start.Number
	driftAt := 0
	for time.Now().Before(end) {
		h, err := chain.HeaderBy(ctx, rpc, "eth_getBlockByNumber", "latest")
		if err != nil || h.Number <= last {
			time.Sleep(*poll)
			continue
		}
		to := min(h.Number, last+*maxRange)
		var logs []eth.Log
		for at := 0; at < len(addrs) && err == nil; at += 100 {
			var part []eth.Log
			part, err = rpc.GetLogs(ctx, eth.LogFilter{FromBlock: last + 1, ToBlock: to, Addresses: addrs[at:min(at+100, len(addrs))], Topics: topics})
			logs = append(logs, part...)
		}
		if err != nil {
			if fails++; fails >= 10 {
				fmt.Println("verdict: ⚠️ eth_getLogs keeps failing:", err)
				break
			}
			time.Sleep(*poll)
			continue
		}
		fails = 0
		perBlock := map[uint64][]eth.Log{}
		hashOf := map[uint64]string{}
		for _, l := range logs {
			perBlock[l.BlockNumber] = append(perBlock[l.BlockNumber], l)
			hashOf[l.BlockNumber] = l.BlockHash
		}
		for b := last + 1; b <= to; b++ {
			hb := chain.Header{Number: b, Hash: hashOf[b]}
			if hb.Hash == "" {
				hb.Hash = fmt.Sprintf("n%d", b) // no pool log in this block: a placeholder (state is read by number)
			}
			if b == h.Number {
				hb.Hash = h.Hash
			}
			bl := perBlock[b]
			for i, l := range bl { // V2 fee check: Sync then Swap of the same pair, same tx
				if strings.EqualFold(l.Topics[0], topicV2Swap) && i > 0 && strings.EqualFold(bl[i-1].Topics[0], clmm.TopicSyncClassic) &&
					bl[i-1].Address == l.Address && bl[i-1].TxHash == l.TxHash && bl[i-1].LogIndex+1 == l.LogIndex {
					if v := book.V2Snapshot(l.Address); v != nil && v.Classic {
						feeCheck[haV2FeeCheck(l, bl[i-1], v.FeeBps)]++
					}
				}
			}
			if err := book.ApplyLogs(ctx, hb, bl, addrs); err != nil {
				fmt.Printf("  block %d: book: %v\n", b, err)
			}
			blocks++
		}
		last = to
		if to < h.Number {
			continue // catching up: evaluate at the head only
		}
		polls++

		// evaluate every pair at the head
		ts := time.Now()
		usd := m3Prices(book, m3pools, pairs, whype, usdc)
		var seen []haObs
		for pi, ps := range byPair {
			if len(ps) < 2 {
				continue
			}
			pa := pairs[pi]
			ya := strings.ToLower(pa.y.a.String())
			py := usd[ya]
			if py <= 0 {
				continue
			}
			maxIn := units(*maxUSD, py)
			if bal := morphoBal[ya]; bal != nil && bal.Lt(maxIn) {
				maxIn = bal // Morpho can only lend what it holds
			}
			probe := units(1, py)
			for _, bp := range ps {
				for _, sp := range ps {
					if bp.addr == sp.addr {
						continue
					}
					bCL, sCL := book.Snapshot(bp.addr), book.Snapshot(sp.addr)
					bV2, sV2 := book.V2Snapshot(bp.addr), book.V2Snapshot(sp.addr)
					if (bCL == nil && bV2 == nil) || (sCL == nil && sV2 == nil) {
						continue // dirty / reloading: sits this poll out
					}
					buy, sell := haLegs(bCL, sCL, bV2, sV2, pa.yIs0)
					if !haProbeOK(buy, sell, probe) {
						continue
					}
					evals++
					r := backrun.Best(buy, sell, maxIn)
					g := toF(r.Profit) * py
					if g > bestSeen {
						bestSeen, bestPair = g, pa.name
					}
					gu := haGasUSD(*gas, h.BaseFee, *prio, usd[whype])
					if n := g - gu; n >= *minNet {
						seen = append(seen, haObs{key: pa.name + "|" + bp.addr + "|" + sp.addr, pair: pa.name, buy: bp.label, sell: sp.label,
							gross: g, net: n, size: toF(r.In) * py, gas: gu, prof: toF(r.Profit)})
					}
				}
			}
		}
		evalTime += time.Since(ts)
		opened, _ := tr.step(h.Number, seen)
		for _, g := range opened {
			fmt.Printf("  would send: block %d %-14s %s -> %s  size $%.0f  profit $%.4f  gas $%.4f  NET $%.4f\n",
				h.Number, g.pair, g.buy, g.sell, g.size, g.gross, g.gas, g.net)
		}

		// exactness: a few pools re-read from the chain and compared with the book. A latest-only node answers at
		// "latest": the compare counts only if the pool had no log after the book's head up to the head read after
		// the load (else it is skipped, not counted as exact).
		if time.Now().After(nextDrift) && len(loaded) > 0 {
			for k := 0; k < 3; k++ {
				p := loaded[driftAt%len(loaded)]
				driftAt++
				var v, wantV *clmm.V2Pool
				var sn, wantS *clmm.Snapshot
				var err error
				if p.v2 {
					v = book.V2Snapshot(p.addr)
					wantV, err = clmm.LoadV2Classic(ctx, rpc, mc, p.addr, eth.Qty(h.Number), 30)
				} else {
					sn = book.Snapshot(p.addr)
					wantS, err = clmm.Load(ctx, rpc, mc, p.addr, eth.Qty(h.Number), *span)
				}
				if err != nil || (v == nil && sn == nil) {
					continue
				}
				if lo {
					hi, err := rpc.BlockNumber(ctx)
					if err != nil {
						continue
					}
					if hi > h.Number {
						later, err := rpc.GetLogs(ctx, eth.LogFilter{FromBlock: h.Number + 1, ToBlock: hi, Addresses: []string{p.addr}, Topics: topics})
						if err != nil || len(later) > 0 {
							driftSkip++
							continue // the chain moved this pool after the book's head: not comparable
						}
					}
				}
				switch {
				case v != nil && v.R0.Eq(&wantV.R0) && v.R1.Eq(&wantV.R1):
					exact++
				case v != nil:
					drift++
					fmt.Printf("  DRIFT %s %s: reserves %s/%s vs chain %s/%s\n", p.label, p.addr, v.R0.Dec(), v.R1.Dec(), wantV.R0.Dec(), wantV.R1.Dec())
				default:
					if dd := sn.Diff(wantS); len(dd) == 0 {
						exact++
					} else {
						drift++
						fmt.Printf("  DRIFT %s %s: %v\n", p.label, p.addr, dd[:min(3, len(dd))])
					}
				}
			}
			nextDrift = time.Now().Add(*driftEvery)
		}
		if time.Now().After(nextReport) {
			haReport(&tr, polls, blocks, evals, exact, drift, driftSkip, feeCheck, evalTime, time.Since(t0), bestSeen, bestPair, book.StatsNow(), false)
			nextReport = time.Now().Add(*every)
		}
		time.Sleep(*poll)
	}
	haReport(&tr, polls, blocks, evals, exact, drift, driftSkip, feeCheck, evalTime, time.Since(t0), bestSeen, bestPair, book.StatsNow(), true)
	if err := haCSV(*outDir, start.Number, &tr); err != nil {
		fmt.Fprintln(os.Stderr, "hyper-arb: csv:", err)
	}
	if drift > 0 {
		fmt.Println("verdict: ❌ the book differs from the chain: numbers not trusted")
		return 1
	}
	if feeCheck["above"] > 0 {
		fmt.Println("verdict: ⚠️ a V2 pair paid more than 30 bps maths allows: its fee is lower (fix v2_fee_bps)")
	}
	return 0
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func haWord20(addr string) []byte {
	b, _ := eth.ParseBytes(addr)
	w := make([]byte, 32)
	copy(w[32-len(b):], b)
	return w
}

func haReport(tr *haTracker, polls, blocks, evals, exact, drift, driftSkip int, fee map[string]int, evalT, el time.Duration,
	best float64, bestPair string, st clmm.BookStats, final bool) {
	title := "running"
	if final {
		title = "FINAL"
	}
	all := append(append([]*haGap(nil), tr.done...), func() []*haGap {
		var o []*haGap
		for _, g := range tr.open {
			o = append(o, g)
		}
		return o
	}()...)
	var nets []float64
	var sum, catch float64
	var nCatch int
	lived := map[string]int{}
	per := map[string]*[2]float64{}
	for _, g := range all {
		nets = append(nets, g.net)
		sum += g.net
		if g.polls >= 2 { // still open at the next poll: a tx sent at first sight would have found it (UPPER bound)
			catch += g.net
			nCatch++
		}
		switch {
		case g.polls == 1:
			lived["1 poll"]++
		case g.polls <= 3:
			lived["2-3 polls"]++
		default:
			lived["4+ polls"]++
		}
		if per[g.pair] == nil {
			per[g.pair] = &[2]float64{}
		}
		per[g.pair][0]++
		per[g.pair][1] += g.net
	}
	sort.Float64s(nets)
	day := 86400 / math.Max(el.Seconds(), 1)
	perEval := time.Duration(0)
	if evals > 0 {
		perEval = evalT / time.Duration(evals)
	}
	fmt.Printf("\n── hyper-arb DRY RUN (%s, %v; counts OBSERVED, $ ESTIMATED) ──\n", title, el.Round(time.Second))
	fmt.Printf("polls %d · blocks applied %d · searches %d (%v each) · book: swaps %d mints %d burns %d syncs %d reloads %d gaps %d\n",
		polls, blocks, evals, perEval.Round(time.Microsecond), st.Swaps, st.Mints, st.Burns, st.Syncs, st.Reloads, st.Gaps)
	fmt.Printf("exactness: %d pools re-read = book, %d DRIFT, %d skipped (moved after the head) · reloads in a load window %d · V2 fee check (30 bps): exact %d · below %d · above %d · skip %d\n",
		exact, drift, driftSkip, st.ReloadUnsure, fee["exact"], fee["below"], fee["above"], fee["skip"])
	fmt.Printf("biggest GROSS gap seen (any size): $%.4f on %s\n", best, bestPair)
	n := len(nets)
	if n == 0 {
		fmt.Println("would send: nothing above --min-net-usd yet")
		return
	}
	fmt.Printf("would send: %d gaps · NET p10 $%.4f p50 $%.4f p90 $%.4f max $%.4f · sum $%.2f\n",
		n, q(nets, 0.1), q(nets, 0.5), q(nets, 0.9), nets[n-1], sum)
	fmt.Printf("lived: 1 poll %d · 2-3 polls %d · 4+ polls %d  → catchable (open at the next poll) %d gaps, NET $%.2f (UPPER bound)\n",
		lived["1 poll"], lived["2-3 polls"], lived["4+ polls"], nCatch, catch)
	fmt.Printf("per day (x %.1f, ESTIMATED): all would-send $%.2f · catchable $%.2f → per month $%.0f (first-dollar line $100)\n",
		day, sum*day, catch*day, catch*day*30)
	type kv struct {
		k string
		v [2]float64
	}
	var ps []kv
	for k, v := range per {
		ps = append(ps, kv{k, *v})
	}
	sort.Slice(ps, func(i, j int) bool { return ps[i].v[1] > ps[j].v[1] })
	for i, p := range ps {
		if i == 6 {
			break
		}
		fmt.Printf("  %-18s %5.0f gaps  NET $%8.4f (%4.1f %%)\n", p.k, p.v[0], p.v[1], 100*p.v[1]/math.Max(sum, 1e-12))
	}
	if len(ps) > 0 && ps[0].v[1] > sum/2 {
		fmt.Printf("  ⚠️ concentration: %s = %.0f %% of NET\n", ps[0].k, 100*ps[0].v[1]/sum)
	}
}

func haCSV(dir string, block uint64, tr *haTracker) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	path := filepath.Join(dir, fmt.Sprintf("hyper_arb_%d.csv", block))
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	w := csv.NewWriter(f)
	_ = w.Write([]string{"first_block", "last_block", "closed_block", "polls", "pair", "buy", "sell", "size_usd", "gross_usd", "gas_usd", "net_usd", "max_net_usd"})
	rows := append([]*haGap(nil), tr.done...)
	for _, g := range tr.open {
		rows = append(rows, g)
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].first < rows[j].first })
	for _, g := range rows {
		_ = w.Write([]string{fmt.Sprint(g.first), fmt.Sprint(g.last), fmt.Sprint(g.closedAt), fmt.Sprint(g.polls), g.pair, g.buy, g.sell,
			fmt.Sprintf("%.2f", g.size), fmt.Sprintf("%.5f", g.gross), fmt.Sprintf("%.5f", g.gas), fmt.Sprintf("%.5f", g.net), fmt.Sprintf("%.5f", g.maxNet)})
	}
	w.Flush()
	fmt.Println("csv:", path)
	return w.Error()
}
