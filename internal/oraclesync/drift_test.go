package oraclesync

import (
	"context"
	"testing"

	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/dumidu/mev-sim/internal/oracle"
)

// whileCalling runs `do` when the drift job's RPC is in flight (= what the main loop does meanwhile).
type whileCalling struct {
	*fakeRPC
	do func()
}

func (w *whileCalling) Call(ctx context.Context, method string, params []any, out any) error {
	if w.do != nil {
		w.do()
		w.do = nil
	}
	return w.fakeRPC.Call(ctx, method, params, out)
}

// AUDIT A6-1: DriftJob.Run works in its own goroutine (detect: every 3rd drift tick, up to 30 s of RPC) and
// read Syncer.AaveAssets there, while the main loop appends to it when Aave lists a new reserve
// (detect.applyBlock -> TrackAaveAsset). The job compared its 2 copied prices with a 3-asset list:
// index out of range = the whole bot stops (and a data race on the slice). It must use ITS OWN copy.
func TestDriftJobKeepsItsOwnAaveAssets(t *testing.T) {
	ctx := context.Background()
	f := &fakeRPC{state: map[string]map[string][]byte{}}
	loadBlock(f, "0xa")
	rpc := &whileCalling{fakeRPC: f}
	y := &Syncer{S: oracle.NewState(), RPC: rpc, Hot: f, Multicall: "0x000000000000000000000000000000000000ca11",
		Batch: 50, Parallel: 2, AaveOracle: AaveO.String(), AaveAssets: []oracle.Addr{X, Y},
		Logs: func(context.Context, string) ([]eth.Log, error) { return nil, nil }}
	if _, err := y.Load(ctx, []MarketRef{{[32]byte{1}, O1}, {[32]byte{2}, O2}}, "0xa"); err != nil {
		t.Fatal(err)
	}
	job := y.PrepareDrift("0xa")
	newReserve := oracle.Addr{0x33}
	rpc.do = func() { y.TrackAaveAsset(newReserve) } // the main loop: a new reserve, while the job waits for its answer
	res, err := job.Run(ctx)                         // before the fix: panic, index out of range [2] with length 2
	if err != nil {
		t.Fatalf("drift job: %v", err)
	}
	if len(res.Bad)+len(res.AaveBad) != 0 || job.Aave() != 2 {
		t.Fatalf("the job compares the 2 assets it copied: bad %v aave bad %v, %d assets", res.Bad, res.AaveBad, job.Aave())
	}
	if len(y.AaveAssets) != 3 {
		t.Fatalf("the new reserve is tracked: %d assets", len(y.AaveAssets))
	}
}
