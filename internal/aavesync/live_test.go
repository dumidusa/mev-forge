package aavesync

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/chainconf"
	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/dumidu/mev-sim/internal/protocols/aave"
	"github.com/dumidu/mev-sim/internal/snapcache"
)

// Live smoke test of the position cache against Base (no key needed):
//
//	LIVE_RPC_URL=https://base-rpc.publicnode.com go test -run TestLiveResume -v ./internal/aavesync/
//
// candidates = every account in a Pool user event in the 100 min before S · snapshot at S · resume to T = S + 1,500 blocks
// (5 min) from the checkpoint with eth_getLogs · the result must equal a full snapshot at T, account by account.
func TestLiveResumeEqualsFullSnapshot(t *testing.T) {
	url := os.Getenv("LIVE_RPC_URL")
	if url == "" {
		t.Skip("LIVE_RPC_URL not set")
	}
	cfg, err := chainconf.Load("../../config/base.json")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	rpc := eth.NewClient(url)
	rpc.MaxRetries, rpc.MaxThrottleRetries = 3, 3 // a public endpoint that says 429 fails the test fast (mainnet.base.org does)
	rpc.SetRPS(3)
	head, err := rpc.BlockNumber(ctx)
	if err != nil {
		t.Fatal(err)
	}
	hdr := func(n uint64) chain.Header {
		h, err := chain.HeaderBy(ctx, rpc, "eth_getBlockByNumber", eth.Qty(n))
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	hT := hdr(head - 20)
	hS := hdr(hT.Number - 1500)
	pool := cfg.Addr("aave_v3_pool")
	logsOf := func(from, to uint64, addrs, topics []string, each func(eth.Log)) error {
		const step, perCall = 500, 8 // publicnode: at most 10 addresses per eth_getLogs (OBSERVED 2026-11-07)
		for lo := from; lo <= to; lo += step {
			for i := 0; i < len(addrs); i += perCall {
				ls, err := rpc.GetLogs(ctx, eth.LogFilter{FromBlock: lo, ToBlock: min(lo+step-1, to),
					Addresses: addrs[i:min(i+perCall, len(addrs))], Topics: [][]string{topics}})
				if err != nil {
					return err
				}
				for _, l := range ls {
					each(l)
				}
			}
		}
		return nil
	}
	// candidates: every account a Pool user event names in the window (suppliers too: more accounts to compare
	// than the ~10 borrowers an hour Base has on a quiet day), in first-seen order like the discovery list
	var cands []aave.Addr
	seen := map[aave.Addr]bool{}
	add := func(l eth.Log) {
		for _, a := range aave.PoolLogUsers(l) {
			if !seen[a] {
				seen[a] = true
				cands = append(cands, a)
			}
		}
	}
	userTopics := aave.UserLogTopics()
	if err := logsOf(hS.Number-30_000, hS.Number, []string{pool}, userTopics, add); err != nil {
		t.Fatal(err)
	}
	candS := append([]aave.Addr(nil), cands...)
	if err := logsOf(hS.Number+1, hT.Number, []string{pool}, userTopics, add); err != nil {
		t.Fatal(err)
	}
	candT := cands
	if len(candS) < 20 {
		t.Skipf("only %d accounts in the window", len(candS))
	}
	mk := func() *Syncer {
		return &Syncer{S: aave.NewState(), RPC: rpc, Hot: rpc, Pool: pool, Provider: cfg.Addr("aave_v3_pool_addresses_provider"),
			Multicall: cfg.Addr("multicall3"), Batch: 300, Parallel: 2}
	}
	// the sums cannot match here (the window holds a small part of all borrowers): Snapshot's sum list is ignored
	// and Resume is run in its parts below; what is compared is every account, field by field
	y1 := mk()
	t0 := time.Now()
	if _, err := y1.Snapshot(ctx, candS, hS.Hash, nil); err != nil {
		t.Fatal(err)
	}
	t.Logf("snapshot at S=%d: %d candidates -> %d accounts in %s", hS.Number, len(candS), len(y1.S.Users), time.Since(t0).Round(time.Millisecond))
	c := y1.Checkpoint(cfg.ChainID, hS, candS)

	y2 := mk()
	t0 = time.Now()
	info, err := y2.Resume(ctx, c, ResumeOpts{ChainID: cfg.ChainID, Candidates: candT, At: hT, Sample: 50,
		Src: snapcache.Source{
			Canonical: func(ctx context.Context, n uint64) (string, error) { return hdr(n).Hash, nil },
			Logs: func(_ context.Context, from, to uint64, addrs, topics []string, each func(eth.Log)) error {
				return logsOf(from, to, addrs, topics, each)
			}}}, nil)
	resumeTook := time.Since(t0)
	// expected: ErrMismatch from the DEBT SUMS (the window holds a small part of all borrowers, so no sum can
	// match); by then the cached accounts are loaded and the touched ones re-read, which is what is compared below
	t.Logf("resume S->T=%d: %+v in %s (err: %v)", hT.Number, info, resumeTook.Round(time.Millisecond), err)
	if err != nil && (!errors.Is(err, snapcache.ErrMismatch) || !strings.Contains(err.Error(), "debt sums")) {
		t.Fatal(err)
	}

	y3 := mk()
	t0 = time.Now()
	if _, err := y3.Snapshot(ctx, candT, hT.Hash, nil); err != nil {
		t.Fatal(err)
	}
	t.Logf("full snapshot at T: %d candidates -> %d accounts in %s", len(candT), len(y3.S.Users), time.Since(t0).Round(time.Millisecond))
	diff := 0
	for a, u := range y3.S.Users {
		if g := y2.S.Users[a]; g == nil || !g.Equal(u) {
			diff++
			t.Errorf("account %s: resumed %v, full snapshot %v", a, g, u)
		}
	}
	// accounts only the resume has: touched by a log but never a borrower in the window -> check them on chain
	var extra []aave.Addr
	for a := range y2.S.Users {
		if y3.S.Users[a] == nil {
			extra = append(extra, a)
		}
	}
	res, err := y2.PrepareDrift(extra, hT.Hash).Run(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Bad) > 0 {
		t.Errorf("%d of %d extra accounts differ from the chain: %+v", len(res.Bad), len(extra), res.Bad[0])
	}
	t.Logf("compared %d accounts with the full snapshot: %d differ · %d extra (touched, not in the candidate list) == chain",
		len(y3.S.Users), diff, len(extra))
}
