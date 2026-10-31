package main

// M3 dry run: `liqbot m3-detect` follows Base blocks on PUBLIC RPCs and replays each block tx by tx on exact local
// copies of the pools (internal/clmm), logging every two-pool backrun gap a swap opens: its best size, GROSS profit,
// and whether a later tx in the same block took it (a rival) or it stayed open. A separate process: it shares
// nothing with `detect` (own RPC budget, own files), it NEVER signs or sends anything, no keys.
//
//	header ─► getLogs(our pools) ─► Replay (tx by tx on pre-block copies) ─► opps CSV + report
//	                              └► Book.ApplyLogs (canonical state) ─► replay end state == book state? (exactness)
//
// NET for us (ESTIMATED) = GROSS x (1 - tip share) - gas; tip share default 56 % = what R9 winners paid (OBSERVED).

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

type m3Pool struct {
	addr   string
	label  string
	pair   int
	v2, cl bool // Aerodrome V2 · Slipstream (live fee)
}

type m3Pair struct {
	name   string
	t0, t1 ckToken
	y      ckToken // the token the cycle counts in
	yIs0   bool
}

type m3Row struct {
	o                *backrun.Opp
	pair             string
	buy, sell        string
	grossUSD, netUSD float64 // net = gross x (1 - tip) - gas (ESTIMATED)
	gasUSD, sizeUSD  float64
	bestOfTx         bool // the biggest gap this tx opened on this pair (one arb per swap is counted)
}

func cmdM3Detect(args []string) int {
	fs := flag.NewFlagSet("m3-detect", flag.ExitOnError)
	cfgPath := fs.String("config", "config/base.json", "chain config (venues, multicall3, weth, usdc)")
	rpcURL := fs.String("rpc", "https://mainnet.base.org", "RPC for headers + eth_call (public, no key)")
	logsURL := fs.String("logs-rpc", "https://base-rpc.publicnode.com", "RPC for eth_getLogs (mainnet.base.org limits it)")
	rps := fs.Float64("rps", 8, "max requests per second per RPC")
	tokens := fs.String("tokens", defaultCheckTokens+",aero=0x940181a94A35A4569E4529A3CDfB74e38FD98631",
		"tokens: config name or name=0xaddress; every pair with 2+ pools is watched")
	d := fs.Duration("duration", time.Hour, "how long to follow")
	maxUSD := fs.Float64("max-usd", 20000, "largest arb input searched, USD (our size cap)")
	minUSD := fs.Float64("min-usd", 0.10, "log gaps worth at least this GROSS, USD")
	gas := fs.Uint64("gas", 250000, "gas per backrun tx (ASSUMED: 2 swaps + flash/transfer)")
	l1USD := fs.Float64("l1-usd", 0.002, "L1 data fee per tx, USD (ASSUMED)")
	tipShare := fs.Float64("tip-share", 0.56, "share of GROSS paid as priority fee to win (R9 winners, OBSERVED median)")
	span := fs.Int("span", 3, "bitmap words loaded each side of the price word")
	outDir := fs.String("out-dir", "results/46-m3-backrun", "where the CSV goes")
	every := fs.Duration("report-every", 10*time.Minute, "print a running report this often")
	_ = fs.Parse(args)

	cfg, err := chainconf.Load(*cfgPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "m3-detect:", err)
		return 1
	}
	ctx := context.Background()
	rpc, lrpc := eth.NewClient(*rpcURL), eth.NewClient(*logsURL)
	for _, c := range []*eth.Client{rpc, lrpc} {
		c.MaxRetries = 3
		c.SetRPS(*rps)
		c.MaxThrottleRetries, c.MaxThrottleWait = 4, 8*time.Second
		c.OnThrottle = func(m string, w time.Duration) {
			fmt.Printf("  (rate-limited: %s, waiting %v)\n", m, w.Round(time.Second))
		}
	}
	mc := cfg.Addr("multicall3")
	headN, err := rpc.BlockNumber(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, "m3-detect: block number:", err)
		return 1
	}
	start, err := chain.HeaderBy(ctx, rpc, "eth_getBlockByNumber", eth.Qty(headN-1))
	if err != nil {
		fmt.Fprintln(os.Stderr, "m3-detect: header:", err)
		return 1
	}
	blk := eth.Qty(start.Number)

	// 1. tokens (symbol + decimals also prove each address is a token)
	var toks []ckToken
	for _, t := range strings.Split(*tokens, ",") {
		name, addr, found := strings.Cut(strings.TrimSpace(t), "=")
		if !found {
			addr = cfg.Addr(name)
		}
		a, err := dexquote.ParseAddr(addr)
		if err != nil {
			fmt.Fprintf(os.Stderr, "m3-detect: token %q: %v\n", t, err)
			return 2
		}
		toks = append(toks, ckToken{name: name, a: a})
	}
	var calls []multicall.Call
	for _, t := range toks {
		calls = append(calls, multicall.Call{Target: t.a.String(), Data: sel4("symbol()")},
			multicall.Call{Target: t.a.String(), Data: sel4("decimals()")})
	}
	res, err := multicall.Do(ctx, rpc, mc, calls, blk)
	if err != nil {
		fmt.Fprintln(os.Stderr, "m3-detect: symbols:", err)
		return 1
	}
	for i := range toks {
		toks[i].sym = abiString(res[2*i])
		if r := res[2*i+1]; r.OK && len(r.Data) >= 32 {
			toks[i].dec = int(new(uint256.Int).SetBytes32(r.Data[:32]).Uint64())
		}
		if toks[i].sym == "" {
			fmt.Fprintf(os.Stderr, "m3-detect: %s (%s) has no symbol(): not a token?\n", toks[i].name, toks[i].a)
			return 1
		}
	}
	weth, usdc := strings.ToLower(cfg.Addr("weth")), strings.ToLower(cfg.Addr("usdc"))

	// 2. every pool of every pair: Uniswap V3 tiers, Slipstream spacings (3 deployments), Aerodrome V2 vol + stable
	venues, err := dexquote.BaseVenues(cfg.Addr)
	if err != nil {
		fmt.Fprintln(os.Stderr, "m3-detect:", err)
		return 1
	}
	pr := &dexquote.PoolRouter{RPC: rpc, Multicall: mc}
	var pairs []m3Pair
	var cands []m3Pool
	calls = calls[:0]
	for i := range toks {
		for j := i + 1; j < len(toks); j++ {
			t0, t1 := toks[i], toks[j]
			if strings.ToLower(t1.a.String()) < strings.ToLower(t0.a.String()) {
				t0, t1 = t1, t0
			}
			p := m3Pair{name: t0.sym + "/" + t1.sym, t0: t0, t1: t1, y: t0, yIs0: true}
			for _, pick := range []string{usdc, weth} { // count in USDC, else WETH, else token0
				if strings.ToLower(t1.a.String()) == pick {
					p.y, p.yIs0 = t1, false
					break
				}
				if strings.ToLower(t0.a.String()) == pick {
					break
				}
			}
			pairs = append(pairs, p)
			for vi := range venues {
				v := &venues[vi]
				var fac dexquote.Addr
				switch v.Kind {
				case dexquote.Solidly:
					fac = v.Factory
				case dexquote.V3, dexquote.CL:
					if fac, err = pr.Factory(ctx, v); err != nil {
						fmt.Fprintln(os.Stderr, "m3-detect:", err)
						return 1
					}
				default:
					continue
				}
				for _, prm := range v.Params {
					calls = append(calls, dexquote.PoolCall(v.Kind, fac, dexquote.Hop{In: t0.a, Out: t1.a, Param: prm}))
					cands = append(cands, m3Pool{label: fmt.Sprintf("%s %s %d", v.Name, p.name, prm), pair: len(pairs) - 1,
						v2: v.Kind == dexquote.Solidly, cl: v.Kind == dexquote.CL})
				}
			}
		}
	}
	if res, err = multicall.Do(ctx, rpc, mc, calls, blk); err != nil {
		fmt.Fprintln(os.Stderr, "m3-detect: getPool:", err)
		return 1
	}

	// 3. load them into a book at the start block (inline: this is a study, the loop may wait)
	book := &clmm.Book{RPC: rpc, Multicall: mc, Span: *span,
		Logs: func(ctx context.Context, hash string, addrs []string) ([]eth.Log, error) {
			return chunkedLogs(ctx, lrpc, hash, addrs)
		}}
	book.Start(start)
	byPair := map[int][]m3Pool{}
	for i, r := range res {
		a, ok := dexquote.PoolAt(r)
		if !ok {
			continue
		}
		p := cands[i]
		p.addr = strings.ToLower(a.String())
		if p.v2 {
			err = book.AddV2(ctx, p.addr)
		} else {
			err = book.AddPool(ctx, p.addr, p.cl)
		}
		if err != nil {
			fmt.Printf("  skip %s: %v\n", p.label, err)
			continue
		}
		if s, v := book.Snapshot(p.addr), book.V2Snapshot(p.addr); (s != nil && s.Liquidity.IsZero()) ||
			(v != nil && (v.R0.IsZero() || v.R1.IsZero())) {
			continue // empty pool: no gap can be taken there
		}
		byPair[p.pair] = append(byPair[p.pair], p)
	}
	var pools []m3Pool
	nPairs := 0
	for pi := range pairs {
		if len(byPair[pi]) >= 2 {
			pools = append(pools, byPair[pi]...)
			nPairs++
		}
	}
	fmt.Printf("m3-detect: block %d · %d tokens · %d pools on %d pairs with 2+ pools · following %v · DRY RUN, sends nothing\n",
		start.Number, len(toks), len(pools), nPairs, *d)
	for _, p := range pools {
		fmt.Printf("  %-36s %s\n", p.label, p.addr)
	}
	if nPairs == 0 {
		fmt.Println("verdict: ⚠️ no pair has 2+ pools")
		return 1
	}

	// 4. follow
	var rows []m3Row
	var blocks, txs, evals, exact, drift, badLogs, fails int
	var replayTime time.Duration
	var topUSD float64 // the biggest gap seen, even below --min-usd (is the search alive?)
	var topPair string
	t0 := time.Now()
	end, nextReport := t0.Add(*d), t0.Add(*every)
	prev := start
	for time.Now().Before(end) {
		tip, err := rpc.BlockNumber(ctx)
		if err != nil || tip <= prev.Number+1 {
			time.Sleep(700 * time.Millisecond)
			continue
		}
		for m := prev.Number + 1; m < tip && time.Now().Before(end); m++ { // 1 block behind the tip
			nh, err := chain.HeaderBy(ctx, rpc, "eth_getBlockByNumber", eth.Qty(m))
			if err != nil {
				break
			}
			if nh.Parent != prev.Hash {
				fmt.Printf("  reorg at %d\n", m)
				book.Revert([]chain.Header{prev})
			}
			addrs := book.Pools()
			logs, err := chunkedLogs(ctx, lrpc, nh.Hash, addrs)
			if err != nil {
				if fails++; fails >= 10 {
					fmt.Println("verdict: ⚠️ cannot fetch logs (try another --logs-rpc)")
					return 1
				}
				time.Sleep(2 * time.Second)
				break
			}
			fails = 0
			// pre-block copies (state after m-1); a pool the book is reloading sits this block out
			usd := m3Prices(book, pools, pairs, weth, usdc)
			rp := &backrun.Replay{}
			for _, pa := range pairs {
				py := usd[strings.ToLower(pa.y.a.String())]
				bp := &backrun.Pair{Name: pa.name, YIs0: pa.yIs0}
				if py > 0 {
					bp.Probe, bp.Max, bp.MinGross = units(5, py), units(*maxUSD, py), units(*minUSD, py)
				} else {
					bp.Max = new(uint256.Int) // no USD price: nothing searched
				}
				rp.Pairs = append(rp.Pairs, bp)
			}
			for _, p := range pools {
				q := &backrun.Pool{Addr: p.addr, Label: p.label, Pair: p.pair}
				if p.v2 {
					q.V2 = book.V2Snapshot(p.addr)
				} else {
					q.CL = book.Snapshot(p.addr)
				}
				if q.V2 != nil || q.CL != nil {
					rp.Pools = append(rp.Pools, q)
				}
			}
			if err := book.ApplyLogs(ctx, nh, logs, addrs); err != nil {
				fmt.Printf("  block %d: book: %v\n", m, err)
			}
			for _, q := range rp.Pools { // the fee read AT this block (Slipstream fees move with no pool event)
				if v := book.V2Snapshot(q.Addr); q.V2 != nil && v != nil {
					q.V2.FeeBps = v.FeeBps
				} else if s := book.Snapshot(q.Addr); q.CL != nil && s != nil {
					q.CL.FeePips = s.FeePips
				}
			}
			ts := time.Now()
			opps, bad := rp.Block(nh.Number, logs)
			replayTime += time.Since(ts)
			for pi, t := range rp.Top {
				if py := usd[strings.ToLower(pairs[pi].y.a.String())]; t != nil && toF(t)*py > topUSD {
					topUSD, topPair = toF(t)*py, pairs[pi].name
				}
			}
			for _, q := range rp.Pools { // the replay's end state must be the book's state at m (exactness)
				if q.V2 != nil {
					if v := book.V2Snapshot(q.Addr); v != nil {
						if v.R0.Eq(&q.V2.R0) && v.R1.Eq(&q.V2.R1) {
							exact++
						} else {
							drift++
						}
					}
				} else if s := book.Snapshot(q.Addr); s != nil {
					if dd := q.CL.Diff(s); len(dd) == 0 {
						exact++
					} else {
						drift++
						if drift <= 5 {
							fmt.Printf("  DRIFT block %d %s: %v\n", m, q.Label, dd[:min(3, len(dd))])
						}
					}
				}
			}
			blocks++
			txs += rp.Txs
			evals += rp.Evals
			badLogs += bad
			gasUSD := float64(*gas)*float64(nh.BaseFee)*usd[weth] + *l1USD
			best := map[[2]uint64]int{} // (tx, pair) -> row with the biggest gap
			for _, o := range opps {
				pa := pairs[o.Pair]
				py := usd[strings.ToLower(pa.y.a.String())]
				g := toF(o.Profit) * py
				r := m3Row{o: o, pair: pa.name, buy: labelOf(pools, o.Buy), sell: labelOf(pools, o.Sell), grossUSD: g,
					gasUSD: gasUSD, sizeUSD: toF(o.In) * py, netUSD: g*(1-*tipShare) - gasUSD}
				k := [2]uint64{o.TxIndex, uint64(o.Pair)}
				if j, ok := best[k]; !ok || rows[j].grossUSD < g {
					if ok {
						rows[j].bestOfTx = false
					}
					r.bestOfTx = true
					best[k] = len(rows)
				}
				rows = append(rows, r)
				if r.bestOfTx && g >= 1 {
					fmt.Printf("  block %d tx %d %-16s GROSS $%.2f size $%.0f  %s -> %s  %s\n", nh.Number, o.TxIndex, pa.name, g,
						r.sizeUSD, r.buy, r.sell, closedText(o))
				}
			}
			prev = nh
			if time.Now().After(nextReport) {
				m3Report(rows, blocks, txs, evals, exact, drift, badLogs, replayTime, time.Since(t0), false)
				fmt.Printf("biggest gap seen (any size): $%.4f GROSS on %s\n", topUSD, topPair)
				nextReport = time.Now().Add(*every)
			}
		}
	}
	m3Report(rows, blocks, txs, evals, exact, drift, badLogs, replayTime, time.Since(t0), true)
	fmt.Printf("biggest gap seen (any size): $%.4f GROSS on %s\n", topUSD, topPair)
	if err := m3CSV(*outDir, start.Number, rows); err != nil {
		fmt.Fprintln(os.Stderr, "m3-detect: csv:", err)
	}
	if drift > 0 {
		fmt.Println("verdict: ❌ the replay's end state differs from the book: numbers not trusted")
		return 1
	}
	return 0
}

func chunkedLogs(ctx context.Context, c *eth.Client, hash string, addrs []string) ([]eth.Log, error) {
	var all []eth.Log // publicnode: at most 10 addresses per call
	for at := 0; at < len(addrs); at += 10 {
		l, err := c.LogsByBlockHash(ctx, hash, addrs[at:min(at+10, len(addrs))])
		if err != nil {
			return nil, err
		}
		all = append(all, l...)
	}
	return all, nil
}

// m3Prices: USD per raw unit of each token: USDC = 1e-6 (ASSUMED $1); others from their deepest pool against USDC,
// then against WETH (mid price, ESTIMATED: good enough to put $ on a gap, not for trading).
func m3Prices(book *clmm.Book, pools []m3Pool, pairs []m3Pair, weth, usdc string) map[string]float64 {
	usd := map[string]float64{usdc: 1e-6}
	for _, base := range []string{usdc, weth} {
		depth := map[string]float64{}
		for _, p := range pools {
			pa := pairs[p.pair]
			a0, a1 := strings.ToLower(pa.t0.a.String()), strings.ToLower(pa.t1.a.String())
			var other string
			switch base {
			case a0:
				other = a1
			case a1:
				other = a0
			default:
				continue
			}
			if usd[base] == 0 || (usd[other] != 0 && depth[other] == 0) {
				continue // base unknown, or other priced in an earlier round
			}
			px, dep := midPrice(book, p) // token1 per token0, raw units
			if px <= 0 || dep <= depth[other] {
				continue
			}
			depth[other] = dep
			if other == a0 {
				usd[other] = px * usd[base]
			} else {
				usd[other] = usd[base] / px
			}
		}
	}
	return usd
}

// midPrice: token1 per token0 in raw units + a depth score (CL liquidity, V2 sqrt(r0 r1)) to pick the deepest pool
func midPrice(book *clmm.Book, p m3Pool) (float64, float64) {
	if p.v2 {
		v := book.V2Snapshot(p.addr)
		if v == nil || v.R0.IsZero() || v.Stable {
			return 0, 0 // a stable pool's mid price is not r1/r0
		}
		r0, r1 := toF(&v.R0), toF(&v.R1)
		return r1 / r0, math.Sqrt(r0 * r1)
	}
	s := book.Snapshot(p.addr)
	if s == nil {
		return 0, 0
	}
	x := toF(&s.SqrtPriceX96) / math.Pow(2, 96)
	return x * x, toF(&s.Liquidity)
}

func toF(x *uint256.Int) float64 { f, _ := new(big.Float).SetInt(x.ToBig()).Float64(); return f }

func units(usd, perUnit float64) *uint256.Int {
	b, _ := new(big.Float).SetFloat64(usd / perUnit).Int(nil)
	v, overflow := uint256.FromBig(b)
	if v == nil || overflow {
		return new(uint256.Int)
	}
	return v
}

func labelOf(pools []m3Pool, a string) string {
	for _, p := range pools {
		if p.addr == a {
			return p.label
		}
	}
	return a
}

func closedText(o *backrun.Opp) string {
	switch {
	case o.ClosedBy == -1:
		return "OPEN at block end"
	case o.ClosedBy == -2:
		return "unknown (a log did not fit)"
	case o.ClosedNext:
		return fmt.Sprintf("taken by the next tx %d (backrun)", o.ClosedBy)
	default:
		return fmt.Sprintf("closed by tx %d", o.ClosedBy)
	}
}

func q(v []float64, p float64) float64 {
	if len(v) == 0 {
		return 0
	}
	return v[int(p*float64(len(v)-1))]
}

func m3Report(rows []m3Row, blocks, txs, evals, exact, drift, bad int, replay, el time.Duration, final bool) {
	title := "running"
	if final {
		title = "FINAL"
	}
	var gross, net []float64
	var sumG, sumN float64
	var next, later, open, unk int
	per := map[string]*[2]float64{} // pair -> count, gross
	for _, r := range rows {
		if !r.bestOfTx {
			continue
		}
		gross = append(gross, r.grossUSD)
		net = append(net, r.netUSD)
		sumG += r.grossUSD
		if r.netUSD > 0 {
			sumN += r.netUSD
		}
		switch {
		case r.o.ClosedBy == -1:
			open++
		case r.o.ClosedBy == -2:
			unk++
		case r.o.ClosedNext:
			next++
		default:
			later++
		}
		if per[r.pair] == nil {
			per[r.pair] = &[2]float64{}
		}
		per[r.pair][0]++
		per[r.pair][1] += r.grossUSD
	}
	sort.Float64s(gross)
	sort.Float64s(net)
	n := len(gross)
	day := 86400 / math.Max(el.Seconds(), 1)
	fmt.Printf("\n── M3 backrun detect (%s, %v, OBSERVED unless marked) ──\n", title, el.Round(time.Second))
	perTx := time.Duration(0)
	if txs > 0 {
		perTx = replay / time.Duration(txs)
	}
	fmt.Printf("blocks %d · txs touching our pools %d · arb searches %d · replay %v per tx · end state exact %d / %d pools (bad logs %d)\n",
		blocks, txs, evals, perTx.Round(time.Microsecond), exact, exact+drift, bad)
	if n == 0 {
		fmt.Println("gaps: none above --min-usd yet")
		return
	}
	pc := func(a int) float64 { return 100 * float64(a) / float64(n) }
	fmt.Printf("gaps (best one per swap): %d · GROSS p50 $%.2f p90 $%.2f max $%.2f · sum $%.2f\n", n, q(gross, 0.5), q(gross, 0.9), gross[n-1], sumG)
	fmt.Printf("who took it: next tx (rival backrun) %.0f %% · a later tx %.0f %% · still OPEN at block end %.0f %% · unknown %.0f %%\n",
		pc(next), pc(later), pc(open), pc(unk))
	fmt.Printf("NET for us after the winners' tip + gas (ESTIMATED): p50 $%.2f p90 $%.2f · positive ones sum $%.2f\n", q(net, 0.5), q(net, 0.9), sumN)
	fmt.Printf("per day (ESTIMATED, this window x %.1f): GROSS all bots $%.0f · NET us at 1 %% share $%.2f · 5 %% $%.2f · 20 %% $%.2f\n",
		day, sumG*day, sumN*day*0.01, sumN*day*0.05, sumN*day*0.20)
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
		fmt.Printf("  %-16s %5.0f gaps  GROSS $%9.2f (%4.1f %%)\n", p.k, p.v[0], p.v[1], 100*p.v[1]/sumG)
	}
	if len(ps) > 0 && ps[0].v[1] > sumG/2 {
		fmt.Printf("  ⚠️ concentration: %s = %.0f %% of GROSS\n", ps[0].k, 100*ps[0].v[1]/sumG)
	}
}

func m3CSV(dir string, block uint64, rows []m3Row) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	path := filepath.Join(dir, fmt.Sprintf("m3_detect_%d.csv", block))
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	w := csv.NewWriter(f)
	_ = w.Write([]string{"block", "tx_index", "tx_hash", "pair", "buy", "sell", "in_raw", "profit_raw", "gross_usd", "size_usd",
		"gas_usd", "net_usd", "best_of_tx", "closed_by", "closed_next", "closed_tx"})
	for _, r := range rows {
		_ = w.Write([]string{fmt.Sprint(r.o.Block), fmt.Sprint(r.o.TxIndex), r.o.TxHash, r.pair, r.buy, r.sell, r.o.In.Dec(),
			r.o.Profit.Dec(), fmt.Sprintf("%.4f", r.grossUSD), fmt.Sprintf("%.2f", r.sizeUSD), fmt.Sprintf("%.4f", r.gasUSD),
			fmt.Sprintf("%.4f", r.netUSD), fmt.Sprint(r.bestOfTx), fmt.Sprint(r.o.ClosedBy), fmt.Sprint(r.o.ClosedNext), r.o.ClosedTxHash})
	}
	w.Flush()
	fmt.Println("csv:", path)
	return w.Error()
}
