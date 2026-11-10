package main

// W5.1b(c) `liqbot validity-e2e`: proves Base validity txs on the REAL (Sepolia) sequencer, with free
// test ETH and a test-only Flag contract (contracts/src/e2e/Flag.sol). docs/BASE_ORDERING.md risk #1.
//
//	1 PARK     wallet A: Flag.hit() IF storage[Flag][slot 0] == 1, bound head+20   (validity tx)
//	2 WAIT     3 blocks: A's nonce must not move                          -> parked, costs nothing
//	3 TRIGGER  wallet B: Flag.set(1)                                      (normal tx)
//	4 PROMOTE  A's hit() must land right after set(1)                     -> promoted after the trigger
//	5 EXPIRE   park hit() IF flag == 2 (never), bound head+5; wait it out -> expired unused, nonce reused
//	6 RESET    wallet B: Flag.set(0)
//
// Two wallets because a parked tx blocks its own wallet's nonce (A waits, B triggers).

import (
	"context"
	"encoding/hex"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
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

// selectors (keccak checked 2026-10-29: set(uint256) 60fe47b1, hit() 2ae3594a)
var (
	selSet = []byte{0x60, 0xfe, 0x47, 0xb1}
	selHit = []byte{0x2a, 0xe3, 0x59, 0x4a}
)

func setCall(v uint64) []byte {
	w := uint256.NewInt(v).Bytes32()
	return append(append([]byte{}, selSet...), w[:]...)
}

type receipt struct {
	BlockNumber string `json:"blockNumber"`
	Index       string `json:"transactionIndex"`
	Status      string `json:"status"`
}

func qty(s string) uint64 { v, _ := strconv.ParseUint(strings.TrimPrefix(s, "0x"), 16, 64); return v }

func getReceipt(ctx context.Context, rpc *eth.Client, hash string) (*receipt, error) {
	var r receipt
	err := rpc.Call(ctx, "eth_getTransactionReceipt", []any{hash}, &r)
	if err != nil && strings.Contains(err.Error(), "null result") {
		return nil, nil // not mined (yet)
	}
	return &r, err
}

func cmdValidityE2E(args []string) int {
	fs := flag.NewFlagSet("validity-e2e", flag.ExitOnError)
	rpcURL := fs.String("rpc", "https://sepolia.base.org", "Base Sepolia RPC (reads + the trigger tx)")
	seqURL := fs.String("sequencer", "https://sepolia-sequencer.base.org", "Base Sepolia sequencer (validity txs)")
	chainID := fs.Uint64("chain-id", 84532, "Base Sepolia")
	mainnet := fs.String("mainnet", "", "option C: run the same test on Base MAINNET with real ETH (~cents of gas): type 'i-pay-real-gas' (sets the mainnet RPC, sequencer and chain id 8453)")
	flagAddr := fs.String("flag", "", "deployed Flag contract (contracts/src/e2e/Flag.sol), 0x..")
	keyA := fs.String("key-a", "", "wallet A key file (parks): keystore JSON or 0600 raw hex, OUTSIDE the repo")
	keyB := fs.String("key-b", "", "wallet B key file (triggers)")
	pwA := fs.String("password-env-a", "E2E_PW_A", "env with wallet A's keystore password")
	pwB := fs.String("password-env-b", "E2E_PW_B", "env with wallet B's keystore password")
	tipGwei := fs.Float64("tip-gwei", 0.001, "priority fee per gas for both txs")
	outDir := fs.String("out-dir", "results/34-validity-e2e", "report folder")
	fs.Parse(args)
	switch {
	case *mainnet == "i-pay-real-gas":
		// option C (no test ETH): the Flag contract on Base mainnet guards nothing; the test costs ~cents of gas
		*chainID, *rpcURL, *seqURL = 8453, "https://mainnet.base.org", "https://mainnet-sequencer.base.org"
		fmt.Println("⚠ MAINNET: real ETH pays the gas of ~5 txs (ESTIMATED a few cents); use small TEST wallets, never the bot or owner key")
	case *mainnet != "":
		fmt.Fprintln(os.Stderr, "error: -mainnet must be exactly 'i-pay-real-gas'")
		return 2
	case *chainID != 84532:
		fmt.Fprintln(os.Stderr, "error: validity-e2e is a TEST: Base Sepolia (84532) only, or -mainnet i-pay-real-gas")
		return 2
	}
	if !strings.HasPrefix(*flagAddr, "0x") || len(*flagAddr) != 42 || *keyA == "" || *keyB == "" {
		fmt.Fprintln(os.Stderr, "error: --flag 0x.. --key-a FILE --key-b FILE are required (docs/VALIDITY_E2E.md)")
		return 2
	}
	repo, _ := os.Getwd()
	a, err := signer.Load(*keyA, *pwA, repo, *chainID)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error: key A:", err)
		return 1
	}
	b, err := signer.Load(*keyB, *pwB, repo, *chainID)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error: key B:", err)
		return 1
	}
	if a.Address() == b.Address() {
		fmt.Fprintln(os.Stderr, "error: A and B must be two different wallets (a parked tx blocks its own nonce)")
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	rpc, seq := eth.NewClient(*rpcURL), eth.NewClient(*seqURL)
	rpc.MaxRetries, seq.MaxRetries = 2, 0 // a sequencer refusal is an answer: never retry it blindly
	stamp := time.Now().UTC().Format("20060102-1504")
	var rep strings.Builder
	w := io.MultiWriter(os.Stdout, &rep)
	pass, fail := 0, 0
	check := func(ok bool, what, detail string) {
		mark := "PASS"
		if ok {
			pass++
		} else {
			mark = "FAIL"
			fail++
		}
		fmt.Fprintf(w, "%s  %-42s %s\n", mark, what, detail)
	}
	net := "Base Sepolia"
	if *chainID == 8453 {
		net = "Base MAINNET"
	}
	fmt.Fprintf(w, "validity-e2e  %s  %s UTC · A %s (parks) · B %s (triggers) · Flag %s\n\n", net, stamp, a, b, *flagAddr)

	if id, err := rpc.ChainID(ctx); err != nil || id != *chainID {
		fmt.Fprintf(w, "FAIL  rpc chain id %d (%v), want %d\n", id, err, *chainID)
		return 1
	}
	flagWord := func() (uint64, error) {
		var h string
		if err := rpc.Call(ctx, "eth_getStorageAt", []any{*flagAddr, "0x0", "latest"}, &h); err != nil {
			return 0, err
		}
		return qty(h), nil
	}
	nonceOf := func(s *signer.Signer) uint64 {
		var h string
		ad := s.Address()
		_ = rpc.Call(ctx, "eth_getTransactionCount", []any{"0x" + hex.EncodeToString(ad[:]), "latest"}, &h)
		return qty(h)
	}
	head := func() (chain.Header, error) { return chain.HeaderBy(ctx, rpc, "eth_getBlockByNumber", "latest") }
	waitBlocks := func(n uint64) uint64 {
		h0, _ := head()
		for {
			h, err := head()
			if err == nil && h.Number >= h0.Number+n {
				return h.Number
			}
			select {
			case <-ctx.Done():
				return h0.Number
			case <-time.After(500 * time.Millisecond):
			}
		}
	}
	to, _ := hex.DecodeString(strings.TrimPrefix(strings.ToLower(*flagAddr), "0x"))
	var flagTo [20]byte
	copy(flagTo[:], to)
	tip := uint64(*tipGwei * 1e9)
	// the trigger goes to the sequencer too (docs.base.org Connect to Base: "Transaction submission" endpoint), like
	// the live sender: run 1 (2026-11-06) sent it via the public RPC only and it landed 21 blocks later, after
	// the parked tx had expired (park block + 20) -> step 4 could not pass
	trigger, err := sender.New(b, []sender.RPC{rpc, seq})
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	setFlag := func(v uint64) (string, error) {
		if err := trigger.Send(ctx, "e2e", strategy.Tx{To: flagTo, Data: setCall(v), GasLimit: 60_000, MaxPriorityWei: tip, Deadline: 1}); err != nil {
			return "", err
		}
		ps := trigger.TakePending()
		return "0x" + hex.EncodeToString(ps[len(ps)-1].Hash[:]), nil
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

	// 0. flag must start at 0
	if v, err := flagWord(); err != nil {
		check(false, "read Flag slot 0", err.Error())
		return 1
	} else if v != 0 {
		h, err := setFlag(0)
		if err != nil || waitReceipt(h, 30*time.Second) == nil {
			check(false, "reset flag to 0 first", fmt.Sprint(err))
			return 1
		}
	}
	// AUDIT A4-5: bounds and waits in SECONDS of blocks. Base makes a block every 200 ms: the old fixed counts
	// (29 / 5 / 3 / 7 blocks, sized for 2 s blocks) gave the trigger 5.8 s and expired the "never" tx in 1 s,
	// often before the sequencer had it ("bound already passed").
	ms := uint64(2000)
	if hN, err := head(); err == nil && hN.Number > 600 {
		if hO, err := chain.HeaderBy(ctx, rpc, "eth_getBlockByNumber", fmt.Sprintf("0x%x", hN.Number-500)); err == nil && blockMs(hN, hO) > 0 {
			ms = blockMs(hN, hO)
		}
	}
	blocks := func(sec uint64) uint64 { return max(sec*1000/ms, 1) }
	fmt.Fprintf(w, "info  block time %d ms (OBSERVED, 500 blocks)\n", ms)
	slot0 := uint256.NewInt(0)
	park := func(want uint64, expiry uint64, key string) (*validity.Sender, [32]byte, chain.Header, error) {
		vs, err := validity.NewSender(seq, rpc, []*signer.Signer{a})
		if err != nil {
			return nil, [32]byte{}, chain.Header{}, err
		}
		vs.ExpiryBlocks, vs.BlockMs = expiry, ms
		h, err := head()
		if err != nil {
			return nil, [32]byte{}, h, err
		}
		pred := validity.Storage(strings.ToLower(*flagAddr), slot0, nil, "=", uint256.NewInt(want))
		err = vs.Send(ctx, "e2e", strategy.Tx{To: flagTo, Data: append([]byte{}, selHit...), GasLimit: 80_000, MaxPriorityWei: tip, Deadline: 1,
			Cond: &validity.Cond{Key: key, Head: h, Preds: []validity.Predicate{pred}}})
		var hash [32]byte
		if ws := vs.Waiting(); len(ws) == 1 {
			hash = ws[0].Hash
		}
		return vs, hash, h, err
	}

	// 1-2. park, then nothing may happen while the flag is 0
	nA := nonceOf(a)
	promoteExpiry := blocks(58) // the longest bound Base allows (60 s): room for a slow trigger
	vs, hashA, h1, err := park(1, promoteExpiry, "e2e-promote")
	check(err == nil, "1 sequencer accepts the validity tx", fmt.Sprintf("block %d, tx 0x%x… %v", h1.Number, hashA[:6], errOr(err)))
	if err != nil {
		return finishE2E(w, &rep, *outDir, stamp, pass, fail)
	}
	waitBlocks(blocks(6))
	check(nonceOf(a) == nA, "2 parked: not included while flag = 0", fmt.Sprintf("A nonce still %d after 6 s (no gas paid)", nA))

	// 3-4. trigger, then A must land right after
	sentB := time.Now()
	hashB, err := setFlag(1)
	check(err == nil, "3 trigger tx set(1) sent", fmt.Sprintf("%s %v", hashB, errOr(err)))
	if err == nil {
		rB := waitReceipt(hashB, 60*time.Second)
		if rB != nil {
			fmt.Fprintf(w, "info  trigger mined in block %d, %.1f s after sending · parked tx valid up to block %d\n",
				qty(rB.BlockNumber), time.Since(sentB).Seconds(), h1.Number+promoteExpiry)
		}
		rA := waitReceipt("0x"+hex.EncodeToString(hashA[:]), 30*time.Second)
		switch {
		case rB != nil && rA == nil && qty(rB.BlockNumber) > h1.Number+promoteExpiry:
			check(false, "4 promoted after the trigger", fmt.Sprintf("NOT A VERDICT: the trigger landed in block %d, after the parked tx expired (block %d) -> rerun",
				qty(rB.BlockNumber), h1.Number+promoteExpiry))
		case rB == nil || rA == nil:
			check(false, "4 promoted after the trigger", fmt.Sprintf("receipts: trigger %v, parked %v (not mined in 30 s)", rB != nil, rA != nil))
		default:
			bB, iB, bA, iA := qty(rB.BlockNumber), qty(rB.Index), qty(rA.BlockNumber), qty(rA.Index)
			gap := "same block, right after"
			if bA != bB {
				gap = fmt.Sprintf("%d block(s) later", bA-bB)
			} else if iA != iB+1 {
				gap = fmt.Sprintf("same block, %d tx(s) between", iA-iB-1)
			}
			after := bA > bB || (bA == bB && iA > iB)
			check(after && qty(rA.Status) == 1, "4 promoted after the trigger", fmt.Sprintf("trigger block %d idx %d · parked block %d idx %d status %s · %s  [OBSERVED]",
				bB, iB, bA, iA, rA.Status, gap))
		}
	}
	if _, err := vs.Settle(ctx, h1.Number+promoteExpiry+1); err != nil {
		fmt.Fprintf(w, "note  settle: %v\n", err)
	}

	// 5. a tx whose predicate never comes true expires unused; its nonce is reused
	nA = nonceOf(a)
	expire := blocks(10)
	vs2, hashX, h5, err := park(2, expire, "e2e-expire")
	check(err == nil, "5a never-true validity tx accepted", fmt.Sprintf("block %d, tx 0x%x… %v", h5.Number, hashX[:6], errOr(err)))
	if err == nil {
		waitBlocks(expire + blocks(4))
		res, err := vs2.Settle(ctx, h5.Number+expire+1)
		ok := err == nil && len(res) == 1 && !res[0].Included && nonceOf(a) == nA
		check(ok, "5b expired unused, nonce free again", fmt.Sprintf("A nonce %d (unchanged), settle %+v %v", nonceOf(a), len(res), errOr(err)))
	}

	// 6. reset
	if h, err := setFlag(0); err == nil {
		waitReceipt(h, 30*time.Second)
	}
	return finishE2E(w, &rep, *outDir, stamp, pass, fail)
}

func errOr(err error) string {
	if err == nil {
		return ""
	}
	return "· " + err.Error()
}

func finishE2E(w io.Writer, rep *strings.Builder, dir, stamp string, pass, fail int) int {
	fmt.Fprintf(w, "\nresult  %d PASS, %d FAIL\n", pass, fail)
	if err := os.MkdirAll(dir, 0o755); err == nil {
		p := filepath.Join(dir, "validity_e2e_"+stamp+".txt")
		if os.WriteFile(p, []byte(rep.String()), 0o644) == nil {
			fmt.Printf("saved   %s\n", p)
		}
	}
	if fail > 0 {
		return 1
	}
	return 0
}
