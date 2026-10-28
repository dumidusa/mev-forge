package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/chainconf"
	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/dumidu/mev-sim/internal/hypersync"
	"github.com/dumidu/mev-sim/internal/liq"
	"github.com/dumidu/mev-sim/internal/morphosync"
	"github.com/dumidu/mev-sim/internal/oracle"
	"github.com/dumidu/mev-sim/internal/oraclesync"
	"github.com/dumidu/mev-sim/internal/pricecheck"
	"github.com/dumidu/mev-sim/internal/protocols/morpho"
	"github.com/dumidu/mev-sim/internal/validity"
	"github.com/holiman/uint256"
)

// validity-check (R5, risk 1) proves, read-only, that Base validity
// transactions can watch our liquidation triggers:
//
//  1. feeds      per Chainlink aggregator: find the s_transmissions slot
//     (eth_createAccessList of latestRoundData, else a slot search)
//     and prove eth_getStorageAt == latestRoundData().answer
//  2. positions  sample of Morpho positions: eth_getStorageAt == our exact state
//  3. triggers   the positions closest to liquidation: exact trigger answer X,
//     how far the feed must move, and the 4 predicates we would send
//  4. sequencer  (--ping-sequencer) base_sendRawTransactionValidity exists:
//     sends an INVALID tx (0x00) that the sequencer must reject
func cmdValidityCheck(args []string) int {
	fs := flag.NewFlagSet("validity-check", flag.ExitOnError)
	path := fs.String("config", "config/base.json", "chain config")
	sample := fs.Int("sample", 200, "Morpho positions whose storage slot is checked")
	nearest := fs.Int("nearest", 15, "positions closest to liquidation to show triggers for")
	minDebt := fs.Float64("min-debt-usd", 100, "hide waiting positions with less debt than this (USD, DefiLlama; ASSUMED cut)")
	ping := fs.Bool("ping-sequencer", false, "also check the sequencer accepts the method (sends an invalid 0x00 tx; it must be rejected)")
	sequencer := fs.String("sequencer", "https://mainnet-sequencer.base.org", "sequencer endpoint (docs.base.org Connect to Base)")
	outDir := fs.String("out-dir", "results/11-same-block", "report folder")
	cachePath := fs.String("cache", "", "Morpho discovery cache (default data/morpho_<chain>_discovery.json)")
	fs.Parse(args)

	cfg, err := chainconf.Load(*path)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	if *cachePath == "" {
		*cachePath = filepath.Join("data", "morpho_"+cfg.Chain+"_discovery.json")
	}
	httpURL, err := cfg.RPCURL()
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	token := os.Getenv(cfg.HyperSync.TokenEnv)
	if token == "" {
		fmt.Fprintf(os.Stderr, "error: env %s is not set\n", cfg.HyperSync.TokenEnv)
		return 1
	}
	logf := func(format string, a ...any) { fmt.Fprintln(os.Stderr, cfg.Redact(fmt.Sprintf(format, a...))) }
	fail := func(what string, err error) int { logf("error: %s: %v", what, err); return 1 }
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM) // SIGTERM = docker stop: still write the report
	defer stop()
	rpc := eth.NewClient(httpURL)
	rpc.MaxRetries = 3
	morphoAddr, mc := cfg.Addr("morpho_blue"), cfg.Addr("multicall3")

	if err := os.MkdirAll(*outDir, 0o755); err != nil {
		return fail("out dir", err)
	}
	stamp := time.Now().UTC().Format("20060102-1504")
	repPath := filepath.Join(*outDir, "validity_check_"+stamp+".txt")
	f, err := os.Create(repPath)
	if err != nil {
		return fail("report", err)
	}
	defer f.Close()
	w := io.MultiWriter(os.Stdout, f)

	// ---- state at one block T: markets, positions, oracles
	head, err := chain.HeaderBy(ctx, rpc, "eth_getBlockByNumber", "latest")
	if err != nil {
		return fail("rpc head", err)
	}
	hsH, _, err := hsHeight(ctx, cfg.HyperSync.URL, token)
	if err != nil {
		return fail("hypersync height", err)
	}
	hs := hypersync.New(cfg.HyperSync.URL, token)
	disc, pairs, err := discover(ctx, cfg.ChainID, rpc, hs, morphoAddr, *cachePath, min(head.Number, hsH)-2, logf)
	if err != nil {
		return fail("discover", err)
	}
	if head, err = chain.HeaderBy(ctx, rpc, "eth_getBlockByNumber", "latest"); err != nil {
		return fail("rpc head", err)
	}
	snap, err := chain.HeaderBy(ctx, rpc, "eth_getBlockByNumber", eth.Qty(head.Number-2))
	if err != nil {
		return fail("snapshot header", err)
	}
	ms := &morphosync.Syncer{S: morpho.NewState(), RPC: rpc, Morpho: morphoAddr, Multicall: mc, Batch: 300, Parallel: 4}
	if err := ms.Snapshot(ctx, disc.CreateLogs, pairs, snap.Hash, nil); err != nil {
		return fail("snapshot morpho", err)
	}
	var refs []oraclesync.MarketRef
	for id, m := range ms.S.Markets {
		if !m.TotalBorrowAssets.IsZero() {
			refs = append(refs, oraclesync.MarketRef{ID: id, Oracle: oracle.Addr(m.Params.Oracle)})
		}
	}
	osy := &oraclesync.Syncer{S: oracle.NewState(), RPC: rpc, Hot: rpc, Multicall: mc, Batch: 200, Parallel: 4, Logf: logf}
	if _, err := osy.Load(ctx, refs, snap.Hash); err != nil {
		return fail("load oracles", err)
	}
	_, _, views := seedRates(ctx, osy.Read, ms.S, snap.Hash)
	rates := &liq.Rates{At: readRateAtTarget(ctx, osy.Read, ms.S, snap.Hash)}
	var proof map[morpho.Addr]liq.IRMProof
	rates.Exact, proof = liq.ProveIRM(ms.S, rates.At, views, snap.Timestamp)
	fmt.Fprintf(w, "irm       %s\n", irmLine(rates.Exact, proof, len(views)))
	meta := map[oracle.Addr]tokenMeta{}
	var toks []oracle.Addr
	for _, r := range refs {
		m := ms.S.Markets[r.ID]
		toks = append(toks, oracle.Addr(m.Params.CollateralToken), oracle.Addr(m.Params.LoanToken))
	}
	readMeta(ctx, osy.Read, toks, snap.Hash, meta)
	llama := map[oracle.Addr]pricecheck.Price{}
	{
		ts := make([]pricecheck.Addr, len(toks))
		for i, t := range toks {
			ts[i] = pricecheck.Addr(t)
		}
		c, cancel := context.WithTimeout(ctx, 30*time.Second)
		ps, err := pricecheck.New(cfg.Chain).Current(c, ts)
		cancel()
		if err != nil {
			logf("      DefiLlama prices: %v (no dust / mock filter)", err)
		}
		for a, p := range ps {
			llama[oracle.Addr(a)] = p
		}
	}
	fmt.Fprintf(w, "validity-check  Base block %d (%s UTC) · %d markets with debt · %d oracles\n\n", snap.Number, stamp, len(refs), len(osy.S.Oracles))

	// ---- 1. feeds: where does each aggregator keep its answer?
	fmt.Fprintf(w, "== 1. Chainlink aggregators: s_transmissions slot (must be EXACT)\n")
	bases := map[oracle.Addr]uint64{}
	var aggs []*oracle.Feed
	seen := map[oracle.Addr]bool{}
	for _, fd := range osy.S.Feeds {
		if fd.Mode == oracle.FeedEvent && len(fd.Oracles) > 0 && !seen[fd.Aggregator] {
			seen[fd.Aggregator] = true
			aggs = append(aggs, fd)
		}
	}
	sort.Slice(aggs, func(i, j int) bool { return aggs[i].Desc < aggs[j].Desc })
	feedOK := 0
	for _, fd := range aggs {
		base, round, answer, how, err := findTransmissionSlot(ctx, rpc, fd.Aggregator, snap.Number)
		if err != nil {
			fmt.Fprintf(w, "FAIL  %-16s aggregator %s: %v\n", orAddr(fd.Desc, fd.Proxy), fd.Aggregator, err)
			continue
		}
		bases[fd.Aggregator] = base
		feedOK++
		next := validity.TransmissionSlot(base, round+1)
		nw, _ := storageAt(ctx, rpc, fd.Aggregator.String(), &next, snap.Number)
		empty := "empty ✓"
		if !nw.IsZero() {
			empty = "NOT empty ✗"
		}
		fmt.Fprintf(w, "PASS  %-16s aggregator %s: s_transmissions = slot %d (%s), round %d answer %s == latestRoundData ✓, slot of round %d %s  [EXACT]\n",
			orAddr(fd.Desc, fd.Proxy), fd.Aggregator, base, how, round, answer.Dec(), round+1, empty)
	}
	fmt.Fprintf(w, "feeds ready: %d / %d\n\n", feedOK, len(aggs))

	// ---- 2. positions: our state == chain storage
	fmt.Fprintf(w, "== 2. Morpho position storage (keccak(user, keccak(id, 2)) + 1)\n")
	var keys []morpho.PosKey
	for k, p := range ms.S.Positions {
		if !p.BorrowShares.IsZero() {
			keys = append(keys, k)
		}
		if len(keys) >= *sample {
			break
		}
	}
	bad := 0
	for _, k := range keys {
		slot := validity.MorphoPositionSlot(k.Market, k.User)
		got, err := storageAt(ctx, rpc, morphoAddr, &slot, snap.Number)
		want := validity.MorphoPositionWord(ms.S.Positions[k])
		if err != nil || !got.Eq(&want) {
			bad++
			if bad <= 3 {
				fmt.Fprintf(w, "FAIL  %s %s: chain %s, ours %s (%v)\n", k.Market.String()[:10], k.User, got.Hex(), want.Hex(), err)
			}
		}
	}
	mark := "PASS"
	if bad > 0 || len(keys) == 0 {
		mark = "FAIL"
	}
	fmt.Fprintf(w, "%s  %d positions checked, %d mismatches  [EXACT]\n\n", mark, len(keys), bad)

	// ---- 3. triggers for the positions closest to liquidation
	fmt.Fprintf(w, "== 3. Triggers: the positions closest to liquidation (what we would pre-sign)\n")
	type near struct {
		k    morpho.PosKey
		pair string
		move float64 // % the feed must move
		t    validity.Trigger
		feed *oracle.Feed
	}
	var list []near
	for _, r := range refs {
		o := osy.Markets[r.ID]
		if o == nil || o.Kind != oracle.KindChainlinkV2 || o.Feeds[0] == nil || o.Feeds[0].Mode != oracle.FeedEvent {
			continue
		}
		m := ms.S.Markets[r.ID]
		a, _, err := rates.Accrue(r.ID, m, snap.Timestamp)
		if err != nil || !o.OK {
			continue
		}
		// pre-filter with the index threshold, exact trigger on the closest ones
		idx := liq.NewIndex()
		for k, p := range ms.S.Positions {
			if k.Market == r.ID {
				idx.Update(k, p)
			}
		}
		tAt := liq.Threshold(&a, &o.Price)
		users := idx.Above(r.ID, tAt*0.9, nil) // within ~10% of liquidation
		for i, u := range users {
			if i >= 200 {
				break
			}
			k := morpho.PosKey{Market: r.ID, User: u}
			p := ms.S.Positions[k]
			t, err := validity.FindTrigger(o, 0, p, &a)
			if err != nil {
				continue
			}
			cur := liq.Float(&o.Feeds[0].Answer)
			list = append(list, near{k: k, pair: d0pair(meta, m), move: 100 * (liq.Float(&t.Answer) - cur) / cur, t: t, feed: o.Feeds[0]})
		}
	}
	// A: waiting positions (the ones a validity tx is for), closest first
	// B: already liquidatable but still there = nobody wants them (dust, no
	//    exit, fake / mispriced token): ignore for pre-signing, worth a look later
	var waiting, stuck []near
	for _, n := range list {
		if n.t.AlreadyIn {
			stuck = append(stuck, n)
		} else {
			waiting = append(waiting, n)
		}
	}
	sort.Slice(waiting, func(i, j int) bool { return waiting[i].move > waiting[j].move })
	fmt.Fprintf(w, "A. waiting: the next positions a price update would make liquidatable (closest first; debt >= $%.0f, oracle checked vs DefiLlama)\n", *minDebt)
	shown, dust, mock := 0, 0, 0
	for _, n := range waiting {
		m := ms.S.Markets[n.k.Market]
		coll, loan := meta[oracle.Addr(m.Params.CollateralToken)], meta[oracle.Addr(m.Params.LoanToken)]
		cp, okC := llama[oracle.Addr(m.Params.CollateralToken)]
		lp, okL := llama[oracle.Addr(m.Params.LoanToken)]
		if v := pricecheck.Check(priceFloat(&osy.Markets[n.k.Market].Price, coll, loan), cp, lp, okC, okL); !v.OK && len(llama) > 0 {
			mock++
			continue
		}
		a, _, _ := rates.Accrue(n.k.Market, m, snap.Timestamp)
		h, _ := morpho.CheckHealth(ms.S.Positions[n.k], &a, &osy.Markets[n.k.Market].Price)
		debtUSD := amount(&h.Borrowed, loan.decimals) * lp.USD
		if okL && debtUSD < *minDebt {
			dust++
			continue
		}
		if shown >= *nearest {
			continue
		}
		shown++
		fmt.Fprintf(w, "   %-18s %s · debt %s %s (%s) · trigger: %s <= %s (now %s) · feed must fall %.3f%% · %s\n", n.pair, short(n.k.User),
			f6(amount(&h.Borrowed, loan.decimals)), loan.symbol, usd(debtUSD, okL), orAddr(n.feed.Desc, n.feed.Proxy),
			f6(liq.Float(&n.t.Answer)/math.Pow10(int(n.feed.Decimals))), f6(liq.Float(&n.feed.Answer)/math.Pow10(int(n.feed.Decimals))), -n.move,
			byInterest(rates, n.k, m, ms.S.Positions[n.k], &osy.Markets[n.k.Market].Price, snap.Timestamp))
	}
	fmt.Fprintf(w, "   (hidden: %d dust under $%.0f, %d in markets whose oracle does not match DefiLlama)\n", dust, *minDebt, mock)
	fmt.Fprintf(w, "B. stuck: liquidatable NOW but nobody liquidates them: %d positions (dust, no DEX exit, fake or mispriced token)\n", len(stuck))
	for i, n := range stuck {
		if i >= 5 {
			fmt.Fprintf(w, "   ... (%d more)\n", len(stuck)-5)
			break
		}
		fmt.Fprintf(w, "   %-18s %s\n", n.pair, short(n.k.User))
	}
	if len(waiting) > 0 && bases[waiting[0].feed.Aggregator] != 0 {
		n := waiting[0]
		round, _, err := latestRound(ctx, rpc, n.feed.Aggregator, snap.Number)
		if err == nil {
			plan := validity.LiquidationPlan{Aggregator: n.feed.Aggregator.String(), NextRound: round + 1, TxSlotBase: bases[n.feed.Aggregator],
				Trigger: n.t, Morpho: strings.ToLower(morphoAddr), Market: n.k.Market, User: n.k.User, Position: *ms.S.Positions[n.k],
				MaxBlock: snap.Number + 29}
			b, _ := json.MarshalIndent(plan.Predicates(), "", "  ")
			fmt.Fprintf(w, "\npredicates we would send for the closest WAITING one (%s %s; dry, nothing sent):\n%s\n", n.pair, short(n.k.User), b)
		}
	}
	fmt.Fprintln(w)

	// ---- 4. sequencer method
	if *ping {
		fmt.Fprintf(w, "== 4. Sequencer: base_sendRawTransactionValidity\n")
		body, _ := validity.Request(1, []byte{0x00}, []validity.Predicate{validity.BlockNumber("<=", head.Number+10)})
		msg, err := postJSON(ctx, *sequencer, body)
		switch {
		case err != nil:
			fmt.Fprintf(w, "FAIL  %s: %v\n", *sequencer, err)
		case strings.Contains(strings.ToLower(msg), "method not found") || strings.Contains(msg, "-32601"):
			fmt.Fprintf(w, "FAIL  method not available: %s\n", msg)
		default:
			fmt.Fprintf(w, "PASS  method exists; our invalid tx was rejected as expected: %s  [OBSERVED]\n", msg)
		}
	}
	fmt.Printf("\nsaved     %s\n", repPath)
	return 0
}

func d0pair(meta map[oracle.Addr]tokenMeta, m *morpho.Market) string {
	c, l := meta[oracle.Addr(m.Params.CollateralToken)], meta[oracle.Addr(m.Params.LoanToken)]
	return c.symbol + "/" + l.symbol
}

func storageAt(ctx context.Context, rpc *eth.Client, addr string, slot *uint256.Int, block uint64) (uint256.Int, error) {
	var out uint256.Int
	var res string
	b := slot.Bytes32()
	c, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := rpc.Call(c, "eth_getStorageAt", []any{addr, eth.Hex(b[:]), eth.Qty(block)}, &res); err != nil {
		return out, err
	}
	raw, err := eth.ParseBytes(res)
	if err != nil || len(raw) > 32 {
		return out, fmt.Errorf("bad storage answer %q", res)
	}
	out.SetBytes(raw)
	return out, nil
}

// latestRound calls latestRoundData() on the aggregator itself (not the
// proxy): roundId = latestAggregatorRoundId, answer.
func latestRound(ctx context.Context, rpc *eth.Client, agg oracle.Addr, block uint64) (uint32, uint256.Int, error) {
	var out string
	c, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := rpc.Call(c, "eth_call", []any{map[string]string{"to": agg.String(), "data": eth.Hex(oracle.SelLatestRoundData)}, eth.Qty(block)}, &out); err != nil {
		return 0, uint256.Int{}, err
	}
	b, err := eth.ParseBytes(out)
	if err != nil || len(b) < 64 {
		return 0, uint256.Int{}, fmt.Errorf("latestRoundData: %q", out)
	}
	var r, a uint256.Int
	r.SetBytes32(b[:32])
	a.SetBytes32(b[32:64])
	if !r.IsUint64() || r.Uint64() > math.MaxUint32 {
		return 0, a, fmt.Errorf("roundId %s is not an aggregator round (a proxy?)", r.Dec())
	}
	return uint32(r.Uint64()), a, nil
}

// findTransmissionSlot finds the s_transmissions mapping slot of an
// aggregator: the storage keys latestRoundData() reads (eth_createAccessList)
// are matched against keccak(round, base) for base 0..255; without access
// lists, bases 0..63 are read directly. Either way the found slot must hold
// the answer latestRoundData returns.
func findTransmissionSlot(ctx context.Context, rpc *eth.Client, agg oracle.Addr, block uint64) (base uint64, round uint32, answer uint256.Int, how string, err error) {
	round, answer, err = latestRound(ctx, rpc, agg, block)
	if err != nil {
		return
	}
	check := func(b uint64) bool {
		s := validity.TransmissionSlot(b, round)
		w, err := storageAt(ctx, rpc, agg.String(), &s, block)
		if err != nil {
			return false
		}
		a, ok := validity.AnswerOf(&w)
		return ok && a.Eq(&answer)
	}
	var al struct {
		AccessList []struct {
			Address     string   `json:"address"`
			StorageKeys []string `json:"storageKeys"`
		} `json:"accessList"`
	}
	c, cancel := context.WithTimeout(ctx, 10*time.Second)
	aerr := rpc.Call(c, "eth_createAccessList", []any{map[string]string{"to": agg.String(), "data": eth.Hex(oracle.SelLatestRoundData)}, eth.Qty(block)}, &al)
	cancel()
	if aerr == nil {
		for _, e := range al.AccessList {
			if !strings.EqualFold(e.Address, agg.String()) {
				continue
			}
			for _, key := range e.StorageKeys {
				k, err := uint256.FromHex("0x" + strings.TrimLeft(strings.TrimPrefix(strings.ToLower(key), "0x"), "0"))
				if err != nil {
					continue
				}
				for b := uint64(0); b < 256; b++ {
					if s := validity.TransmissionSlot(b, round); s.Eq(k) && check(b) {
						return b, round, answer, "access list", nil
					}
				}
			}
		}
	}
	for b := uint64(0); b < 64; b++ {
		if check(b) {
			return b, round, answer, "slot search", nil
		}
	}
	return 0, round, answer, "", fmt.Errorf("no slot 0..63 holds the answer (not an OCR2Aggregator layout? access list: %v)", aerr)
}

func postJSON(ctx context.Context, url string, body []byte) (string, error) {
	c, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(c, "POST", url, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	return fmt.Sprintf("HTTP %d %s", resp.StatusCode, strings.TrimSpace(string(b))), nil
}

// byInterest: when the position becomes liquidatable by interest alone at
// today's price (exact IRM, 3c). A validity tx cannot wait for that (60 s
// max): it is a TIME trigger for the normal path (W5.1b).
func byInterest(r *liq.Rates, k morpho.PosKey, m *morpho.Market, p *morpho.Position, price *uint256.Int, now uint64) string {
	rt := r.RateAt(k.Market, m)
	if rt == nil || p == nil {
		return "by interest: ? (IRM not proven)"
	}
	const week = 7 * 24 * 3600
	at, ok := morpho.LiquidatableAt(p, m, rt, price, now, week)
	if !ok {
		return "by interest: > 7 d"
	}
	return fmt.Sprintf("by interest: in %.1f h (EXACT at this price)", float64(at-now)/3600)
}
