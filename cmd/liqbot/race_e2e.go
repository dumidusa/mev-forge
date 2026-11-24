package main

// `liqbot validity-race` (2026-11-24, results/76 decision 1): the proof that a "NOW" liquidation can go out as a
// validity tx and cost $0 when a rival takes the position first. It decides whether M1 may send liquidatable-now hits
// (SVR leftovers: 1,476 liqs in the Nov 21 crash, OBSERVED) under validity_only. Until it PASSES that path stays OFF.
//
// The question the docs do not answer: a validity tx whose predicates were TRUE when it was promoted / accepted, and
// that a higher-fee rival makes FALSE in the same block (the position is taken first), is it
//	re-checked at inclusion -> NOT included, no gas           (what M1 needs: a lost race = $0)
//	or included anyway      -> reverts "taken", pays gas      (a lost race = the revert gas, ~$7 at our bid)
//
// Contract: contracts/src/e2e/Race.sol (slot 0 pos, slot 1 gate). Three TEST wallets: A = us, B = the rival, C opens.
//
//	trial LOSE (x N)   A (low tip) and B (high tip) both park take() on {gate == 1, pos == 1}; C sets the gate.
//	                   Both are promoted at once, like rivals parked on one price update; B goes first by fee.
//	                   PASS = A never included (nonce unchanged after its bound) · FAIL = A included + reverted
//	trial WIN          the same with A's tip high: A lands right after the gate, B is not included
//	trial TAKEN        B takes it with a normal tx first; then A parks take() on {pos == 1}: never included
//	trial NOW          gate open, pos open: A's validity tx is TRUE on arrival -> included at once (how fast?)
//
// Cost (mainnet option): C's ~2 txs per trial + one winning take() (~50k gas) at Base's ~0.005 gwei base fee + the tips
// (0.01-0.1 gwei): ESTIMATED well under $0.10 for the whole run. A FAIL costs one reverted take() (~30k gas, cents).

import (
	"context"
	"encoding/hex"
	"flag"
	"fmt"
	"io"
	"math/big"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/dumidu/mev-sim/internal/sender"
	"github.com/dumidu/mev-sim/internal/signer"
	"github.com/dumidu/mev-sim/internal/strategy"
	"github.com/dumidu/mev-sim/internal/validity"
	"github.com/holiman/uint256"
)

// Race.sol selectors (keccak checked in race_e2e_test.go and contracts/test/Race.t.sol)
var (
	selOpen    = []byte{0xfc, 0xff, 0xf1, 0x6f} // open()
	selSetGate = []byte{0xf8, 0x4c, 0x18, 0x3e} // setGate(uint256)
	selTake    = []byte{0x15, 0x90, 0x90, 0xbd} // take()
)

func setGateCall(v uint64) []byte {
	w := uint256.NewInt(v).Bytes32()
	return append(append([]byte{}, selSetGate...), w[:]...)
}

// racer is what one racer's validity tx did (from its nonce and receipt).
type racer struct {
	included bool
	block    uint64
	index    uint64
	status   uint64 // 1 ok, 0 reverted (only when included)
}

func (r racer) before(o racer) bool {
	return r.block < o.block || (r.block == o.block && r.index < o.index)
}

// judgeRace: the verdict of one gated race (pure: tested). usHigh = our tip is the higher one.
//
//	INVALID  the setup did not happen (gate not mined, nobody took it, both took it): no verdict, re-run
//	PASS     the lower tip's tx was NOT included (loss-free) and the higher tip took it
//	FAIL     the lower tip's tx was included and reverted (no re-check at inclusion: a lost race pays gas),
//	         or the lower tip took it (fee order among promoted txs is not what we assume)
func judgeRace(gateMined bool, us, rival racer, usHigh bool) (verdict, why string) {
	hi, lo, hiName, loName := rival, us, "rival", "ours"
	if usHigh {
		hi, lo, hiName, loName = us, rival, "ours", "rival"
	}
	if !gateMined {
		return "INVALID", "the gate tx was not mined: no race happened (re-run)"
	}
	if !hi.included && !lo.included {
		return "INVALID", "neither racer was included (bound passed before the gate? re-run)"
	}
	var bad []string
	if lo.included && lo.status == 1 && (!hi.included || lo.before(hi)) {
		bad = append(bad, fmt.Sprintf("%s (LOWER tip) took it first (block %d idx %d): fee order among promoted txs is not as assumed", loName, lo.block, lo.index))
	}
	for _, x := range []struct {
		r    racer
		name string
	}{{lo, loName + " (lower tip)"}, {hi, hiName + " (higher tip)"}} {
		if x.r.included && x.r.status == 0 && !(x.r == hi && !lo.included) { // a loser that was included = it paid gas
			bad = append(bad, fmt.Sprintf("%s was INCLUDED and REVERTED in block %d: predicates are not re-checked at inclusion -> a lost race pays gas", x.name, x.r.block))
		}
	}
	switch {
	case len(bad) > 0:
		return "FAIL", strings.Join(bad, " · ")
	case hi.included && hi.status == 1 && !lo.included:
		return "PASS", fmt.Sprintf("%s (higher tip) took it in block %d idx %d; %s was never included: $0", hiName, hi.block, hi.index, loName)
	case hi.included && hi.status == 0:
		return "INVALID", fmt.Sprintf("%s (higher tip) reverted with nobody else included: the setup was wrong (gate / pos), re-run", hiName)
	}
	return "INVALID", fmt.Sprintf("unexpected: ours %+v rival %+v", us, rival)
}

func cmdValidityRace(args []string) int {
	fs := flag.NewFlagSet("validity-race", flag.ExitOnError)
	rpcURL := fs.String("rpc", "https://sepolia.base.org", "Base RPC (reads + normal txs)")
	seqURL := fs.String("sequencer", "https://sepolia-sequencer.base.org", "Base sequencer (validity txs)")
	chainID := fs.Uint64("chain-id", 84532, "Base Sepolia")
	mainnet := fs.String("mainnet", "", "run on Base MAINNET with real ETH (ESTIMATED < $0.10): type 'i-pay-real-gas'")
	raceAddr := fs.String("race", "", "deployed Race contract (contracts/src/e2e/Race.sol), 0x..")
	keyA := fs.String("key-a", "", "wallet A (= us) key file, OUTSIDE the repo")
	keyB := fs.String("key-b", "", "wallet B (= the rival) key file")
	keyC := fs.String("key-c", "", "wallet C (opens the race / sets the gate) key file")
	pwA := fs.String("password-env-a", "E2E_PW_A", "env with wallet A's keystore password")
	pwB := fs.String("password-env-b", "E2E_PW_B", "env with wallet B's keystore password")
	pwC := fs.String("password-env-c", "E2E_PW_C", "env with wallet C's keystore password")
	lowGwei := fs.Float64("low-tip-gwei", 0.01, "the losing racer's priority fee per gas")
	highGwei := fs.Float64("high-tip-gwei", 0.1, "the winning racer's priority fee per gas")
	trials := fs.Int("trials", 3, "LOSE trials (each one is a full race)")
	maxETH := fs.Float64("max-wallet-eth", 0.05, "refuse a wallet holding more than this (TEST wallets only, never the bot / lanes / owner)")
	outDir := fs.String("out-dir", "results/34-validity-e2e", "report folder")
	fs.Parse(args)
	switch {
	case *mainnet == "i-pay-real-gas":
		*chainID, *rpcURL, *seqURL = 8453, "https://mainnet.base.org", "https://mainnet-sequencer.base.org"
		fmt.Println("⚠ MAINNET: real ETH pays C's txs + one take() per race (ESTIMATED < $0.10); small TEST wallets only, the bot must not use them")
	case *mainnet != "":
		fmt.Fprintln(os.Stderr, "error: -mainnet must be exactly 'i-pay-real-gas'")
		return 2
	case *chainID != 84532:
		fmt.Fprintln(os.Stderr, "error: validity-race is a TEST: Base Sepolia (84532) only, or -mainnet i-pay-real-gas")
		return 2
	}
	if !strings.HasPrefix(*raceAddr, "0x") || len(*raceAddr) != 42 || *keyA == "" || *keyB == "" || *keyC == "" {
		fmt.Fprintln(os.Stderr, "error: --race 0x.. --key-a FILE --key-b FILE --key-c FILE are required (docs/VALIDITY_E2E.md, race test)")
		return 2
	}
	if !(*lowGwei < *highGwei) || *trials < 1 || *trials > 10 {
		fmt.Fprintln(os.Stderr, "error: need -low-tip-gwei < -high-tip-gwei and 1 <= -trials <= 10")
		return 2
	}
	repo, _ := os.Getwd()
	var ws [3]*signer.Signer
	for i, k := range [][2]string{{*keyA, *pwA}, {*keyB, *pwB}, {*keyC, *pwC}} {
		s, err := signer.Load(k[0], k[1], repo, *chainID)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: key %c: %v\n", 'A'+i, err)
			return 1
		}
		ws[i] = s
	}
	a, b, c := ws[0], ws[1], ws[2]
	if a.Address() == b.Address() || a.Address() == c.Address() || b.Address() == c.Address() {
		fmt.Fprintln(os.Stderr, "error: A, B and C must be three different wallets (a parked tx blocks its own nonce)")
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, 20*time.Minute)
	defer cancel()
	rpc, seq := eth.NewClient(*rpcURL), eth.NewClient(*seqURL)
	rpc.MaxRetries, seq.MaxRetries = 2, 0 // a sequencer refusal is an answer
	stamp := time.Now().UTC().Format("20060102-1504")
	var rep strings.Builder
	w := io.MultiWriter(os.Stdout, &rep)
	pass, fail := 0, 0
	check := func(verdict, what, detail string) {
		switch verdict {
		case "PASS":
			pass++
		case "FAIL":
			fail++
		}
		fmt.Fprintf(w, "%-7s %-34s %s\n", verdict, what, detail)
	}
	if id, err := rpc.ChainID(ctx); err != nil || id != *chainID {
		fmt.Fprintf(w, "FAIL  rpc chain id %d (%v), want %d\n", id, err, *chainID)
		return 1
	}
	addrOf := func(s *signer.Signer) string { ad := s.Address(); return "0x" + hex.EncodeToString(ad[:]) }
	for i, s := range ws { // money guard: test wallets only
		var h string
		if err := rpc.Call(ctx, "eth_getBalance", []any{addrOf(s), "latest"}, &h); err != nil {
			fmt.Fprintf(w, "FAIL  balance of %c: %v\n", 'A'+i, err)
			return 1
		}
		v, _ := new(big.Int).SetString(strings.TrimPrefix(h, "0x"), 16)
		if v != nil && weiETH(v) > *maxETH {
			fmt.Fprintf(w, "REFUSE wallet %c %s holds %.5f ETH > -max-wallet-eth %.3f: use small TEST wallets\n", 'A'+i, s, weiETH(v), *maxETH)
			return 2
		}
	}
	fmt.Fprintf(w, "validity-race  chain %d  %s UTC · A %s (us) · B %s (rival) · C %s (gate) · Race %s · tips %.3f / %.3f gwei\n\n",
		*chainID, stamp, a, b, c, *raceAddr, *lowGwei, *highGwei)

	raceLower := strings.ToLower(*raceAddr)
	to, _ := hex.DecodeString(strings.TrimPrefix(raceLower, "0x"))
	var raceTo [20]byte
	copy(raceTo[:], to)
	low, high := uint64(*lowGwei*1e9), uint64(*highGwei*1e9)
	head := func() (chain.Header, error) { return chain.HeaderBy(ctx, rpc, "eth_getBlockByNumber", "latest") }
	ms := uint64(2000)
	if hN, err := head(); err == nil && hN.Number > 600 {
		if hO, err := chain.HeaderBy(ctx, rpc, "eth_getBlockByNumber", fmt.Sprintf("0x%x", hN.Number-500)); err == nil && blockMs(hN, hO) > 0 {
			ms = blockMs(hN, hO)
		}
	}
	blocks := func(sec uint64) uint64 { return max(sec*1000/ms, 1) }
	fmt.Fprintf(w, "info    block time %d ms (OBSERVED, 500 blocks)\n", ms)
	nonceOf := func(s *signer.Signer) (uint64, error) {
		var h string
		if err := rpc.Call(ctx, "eth_getTransactionCount", []any{addrOf(s), "latest"}, &h); err != nil {
			return 0, err
		}
		return qty(h), nil
	}
	slot := func(i uint64) (uint64, error) {
		var h string
		if err := rpc.Call(ctx, "eth_getStorageAt", []any{raceLower, fmt.Sprintf("0x%x", i), "latest"}, &h); err != nil {
			return 0, err
		}
		return qty(h), nil
	}
	waitHead := func(n uint64) {
		for ctx.Err() == nil {
			if h, err := head(); err == nil && h.Number >= n {
				return
			}
			time.Sleep(300 * time.Millisecond)
		}
	}
	waitReceipt := func(hash string, d time.Duration) *receipt {
		end := time.Now().Add(d)
		for time.Now().Before(end) && ctx.Err() == nil {
			if r, err := getReceipt(ctx, rpc, hash); err == nil && r != nil {
				return r
			}
			time.Sleep(300 * time.Millisecond)
		}
		return nil
	}
	normal := func(s *signer.Signer, data []byte, tip uint64) (*receipt, error) {
		ns, err := sender.New(s, []sender.RPC{rpc, seq})
		if err != nil {
			return nil, err
		}
		if err := ns.Send(ctx, "race", strategy.Tx{To: raceTo, Data: data, GasLimit: 100_000, MaxPriorityWei: tip, Deadline: 1}); err != nil {
			return nil, err
		}
		ps := ns.TakePending()
		r := waitReceipt("0x"+hex.EncodeToString(ps[len(ps)-1].Hash[:]), 60*time.Second)
		if r == nil {
			return nil, fmt.Errorf("not mined in 60 s")
		}
		return r, nil
	}
	pred := func(i, v uint64) validity.Predicate {
		return validity.Storage(raceLower, uint256.NewInt(i), nil, "=", uint256.NewInt(v))
	}
	// park: take() from s as a validity tx; returns its hash, the wallet's nonce before and the bound
	type parked struct {
		s      *signer.Signer
		hash   string
		nonce  uint64
		bound  uint64
		sentAt time.Time
	}
	park := func(s *signer.Signer, tip uint64, preds []validity.Predicate, expiry uint64) (parked, error) {
		vs, err := validity.NewSender(seq, rpc, []*signer.Signer{s})
		if err != nil {
			return parked{}, err
		}
		vs.ExpiryBlocks, vs.BlockMs = expiry, ms
		n, err := nonceOf(s)
		if err != nil {
			return parked{}, err
		}
		h, err := head()
		if err != nil {
			return parked{}, err
		}
		t0 := time.Now()
		if err := vs.Send(ctx, "race", strategy.Tx{To: raceTo, Data: append([]byte{}, selTake...), GasLimit: 100_000, MaxPriorityWei: tip, Deadline: 1,
			Cond: &validity.Cond{Key: "race", Head: h, Preds: preds}}); err != nil {
			return parked{}, err
		}
		p := vs.Waiting()
		if len(p) != 1 {
			return parked{}, fmt.Errorf("not parked")
		}
		return parked{s: s, hash: "0x" + hex.EncodeToString(p[0].Hash[:]), nonce: n, bound: p[0].MaxBlock, sentAt: t0}, nil
	}
	// outcome: after the bound, did the tx land (nonce moved) and how (receipt)?
	outcome := func(p parked) (racer, error) {
		waitHead(p.bound + 1)
		n, err := nonceOf(p.s)
		if err != nil {
			return racer{}, err
		}
		if n == p.nonce {
			return racer{}, nil
		}
		r := waitReceipt(p.hash, 20*time.Second)
		if r == nil {
			return racer{included: true}, fmt.Errorf("nonce moved but no receipt for %s", p.hash)
		}
		return racer{included: true, block: qty(r.BlockNumber), index: qty(r.Index), status: qty(r.Status)}, nil
	}
	openRace := func() error {
		if _, err := normal(c, append([]byte{}, selOpen...), low); err != nil {
			return fmt.Errorf("open(): %w", err)
		}
		if p, err := slot(0); err != nil || p != 1 {
			return fmt.Errorf("pos after open() = %d (%v)", p, err)
		}
		return nil
	}
	gated := []validity.Predicate{pred(1, 1), pred(0, 1)} // gate == 1 AND pos == 1
	exp := blocks(20)

	race := func(name string, usHigh bool) {
		if err := openRace(); err != nil {
			check("INVALID", name, err.Error())
			return
		}
		usTip, rivalTip := low, high
		if usHigh {
			usTip, rivalTip = high, low
		}
		pa, err := park(a, usTip, gated, exp)
		if err != nil {
			check("INVALID", name, "park A: "+err.Error())
			return
		}
		pb, err := park(b, rivalTip, gated, exp)
		if err != nil {
			check("INVALID", name, "park B: "+err.Error())
			outcome(pa) // let A's bound pass before the next race
			return
		}
		if h, err := head(); err == nil {
			waitHead(h.Number + blocks(3))
		}
		if n, _ := nonceOf(a); n != pa.nonce {
			check("FAIL", name, "A was included while the gate was closed: predicates not enforced")
			outcome(pb) // B's bound passes before the next race
			return
		}
		rg, err := normal(c, setGateCall(1), low)
		if err != nil {
			check("INVALID", name, "setGate(1): "+err.Error())
		}
		us, errA := outcome(pa)
		rival, errB := outcome(pb)
		v, why := judgeRace(err == nil && rg != nil, us, rival, usHigh)
		if errA != nil || errB != nil {
			v, why = "INVALID", fmt.Sprintf("read: %v %v", errA, errB)
		}
		gate := "-"
		if rg != nil {
			gate = fmt.Sprintf("block %d idx %d", qty(rg.BlockNumber), qty(rg.Index))
		}
		check(v, name, fmt.Sprintf("%s · gate %s · ours %+v · rival %+v  [OBSERVED]", why, gate, us, rival))
	}

	for i := 1; i <= *trials; i++ {
		race(fmt.Sprintf("LOSE %d (our tip lower)", i), false)
	}
	race("WIN (our tip higher)", true)

	// TAKEN: the rival took it before our tx arrived -> ours parks on a false predicate and expires unused
	if err := openRace(); err != nil {
		check("INVALID", "TAKEN before we arrive", err.Error())
	} else if _, err := normal(c, setGateCall(1), low); err != nil {
		check("INVALID", "TAKEN before we arrive", "setGate(1): "+err.Error())
	} else if r, err := normal(b, append([]byte{}, selTake...), high); err != nil || qty(r.Status) != 1 {
		check("INVALID", "TAKEN before we arrive", fmt.Sprintf("rival take(): %v", err))
	} else if pa, err := park(a, low, []validity.Predicate{pred(0, 1)}, blocks(10)); err != nil {
		check("INVALID", "TAKEN before we arrive", "park A: "+err.Error())
	} else if us, err := outcome(pa); err != nil {
		check("INVALID", "TAKEN before we arrive", err.Error())
	} else if us.included {
		check("FAIL", "TAKEN before we arrive", fmt.Sprintf("ours was included on a FALSE predicate: %+v", us))
	} else {
		check("PASS", "TAKEN before we arrive", "ours never included (nonce unchanged after its bound): $0  [OBSERVED]")
	}

	// NOW: everything true on arrival -> included at once; how many blocks after the send?
	if err := openRace(); err != nil {
		check("INVALID", "NOW (true on arrival)", err.Error())
	} else if _, err := normal(c, setGateCall(1), low); err != nil {
		check("INVALID", "NOW (true on arrival)", "setGate(1): "+err.Error())
	} else if h0, err := head(); err != nil {
		check("INVALID", "NOW (true on arrival)", err.Error())
	} else if pa, err := park(a, high, gated, blocks(10)); err != nil {
		check("INVALID", "NOW (true on arrival)", "park A: "+err.Error())
	} else if r := waitReceipt(pa.hash, 15*time.Second); r == nil {
		check("FAIL", "NOW (true on arrival)", "not included within 15 s although every predicate was true")
	} else {
		v := "PASS"
		if qty(r.Status) != 1 {
			v = "FAIL"
		}
		check(v, "NOW (true on arrival)", fmt.Sprintf("included in block %d (head was %d when sent: %d block(s), %.1f s), status %s  [OBSERVED]",
			qty(r.BlockNumber), h0.Number, qty(r.BlockNumber)-h0.Number, time.Since(pa.sentAt).Seconds(), r.Status))
	}
	if err := openRace(); err == nil { // leave it closed: gate 0
		fmt.Fprintln(w, "info    race contract reset (pos 1, gate 0)")
	}
	fmt.Fprintln(w, "\nverdict: \"now\" validity txs are loss-free only if EVERY LOSE trial and TAKEN pass (FAIL anywhere = keep the path OFF)")
	return finishE2E(w, &rep, *outDir, "race_"+stamp, pass, fail)
}
