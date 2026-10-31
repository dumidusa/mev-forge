package sender

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/dumidu/mev-sim/internal/keccak"
	"github.com/dumidu/mev-sim/internal/strategy"
)

type rcNode struct {
	rcs     map[string]string // hash -> receipt JSON ("" = not mined)
	fail    bool
	baseFee string // eth_getBlockByNumber answer ("" = error)
}

func (n *rcNode) Call(_ context.Context, method string, params []any, out any) error {
	if n.fail {
		return errors.New("429 too many requests")
	}
	if method == "eth_getBlockByNumber" {
		if n.baseFee == "" {
			return errors.New("block not found")
		}
		return json.Unmarshal([]byte(`{"baseFeePerGas":"`+n.baseFee+`"}`), out)
	}
	raw := n.rcs[params[0].(string)]
	if raw == "" {
		return errors.New("eth_getTransactionReceipt: null result")
	}
	return json.Unmarshal([]byte(raw), out)
}

var (
	liqAddr = [20]byte{0x11}
	owner   = [20]byte{0x22}
	usdcTok = [20]byte{0xc0}
)

func topicAddr(a [20]byte) string { return "0x" + strings.Repeat("00", 12) + hex.EncodeToString(a[:]) }

func transfer(tok, from, to [20]byte, amount uint64) string {
	return fmt.Sprintf(`{"address":"0x%x","topics":["%s","%s","%s"],"data":"0x%064x"}`, tok, TopicTransfer, topicAddr(from), topicAddr(to), amount)
}

// 500,000 gas x 0.01 gwei = 5e12 wei + L1 fee 1e12 = 6e12 wei = 0.000006 ETH x $4,000 = $0.024 -> 2 cents
func receipt(status string, logs ...string) string {
	return fmt.Sprintf(`{"status":"%s","gasUsed":"0x7a120","effectiveGasPrice":"0x989680","l1Fee":"0xe8d4a51000","logs":[%s]}`,
		status, strings.Join(logs, ","))
}

func hash(b byte) [32]byte { return [32]byte{b} }
func hx(h [32]byte) string { return "0x" + hex.EncodeToString(h[:]) }

func TestTransferTopic(t *testing.T) {
	h := keccak.Sum256([]byte("Transfer(address,address,uint256)"))
	if "0x"+hex.EncodeToString(h[:]) != TopicTransfer {
		t.Fatal("Transfer topic")
	}
}

func TestWatcherOutcomes(t *testing.T) {
	now := time.Unix(1_000, 0)
	n := &rcNode{rcs: map[string]string{
		// landed: 512.30 USDC to the owner; a repay to Morpho and someone else's transfer are NOT profit
		hx(hash(1)): receipt("0x1", transfer(usdcTok, liqAddr, owner, 512_300_000), transfer(usdcTok, liqAddr, [20]byte{0x33}, 9_000_000_000),
			transfer(usdcTok, [20]byte{0x44}, owner, 7)),
		hx(hash(2)): receipt("0x0"),
	}}
	got := map[string][]strategy.Outcome{}
	w := &Watcher{RPC: n, Liquidator: liqAddr, Owner: owner, Now: func() time.Time { return now },
		Token: func(a [20]byte) (float64, uint8, bool) {
			if a == usdcTok {
				return 1, 6, true
			}
			return 0, 0, false
		},
		NativeUSD: func() float64 { return 4000 },
		Record:    func(m string, o strategy.Outcome) error { got[m] = append(got[m], o); return nil },
		Timeout:   time.Minute}
	w.Add(Pending{Hash: hash(1), Module: "M1", SentAt: now}, Pending{Hash: hash(2), Module: "M1", SentAt: now},
		Pending{Hash: hash(3), Plan: strategy.Plan{Opp: strategy.Opportunity{Module: "M1"}}, SentAt: now})
	res, err := w.Poll(context.Background())
	if err != nil || len(res) != 2 {
		t.Fatalf("2 finished (1 still pending), got %d %v", len(res), err)
	}
	l, r := got["M1"][0], got["M1"][1]
	// NET = $512.30 - $0.024 = $512.276 -> 51,228 cents
	if !l.Landed || l.GasCostCents != 2 || l.NetCents != 51_228 {
		t.Fatalf("landed %+v", l)
	}
	if !r.Reverted || r.NetCents != -2 || r.GasCostCents != 2 {
		t.Fatalf("reverted %+v", r)
	}
	// hash 3 never mined: kept until the timeout, then "not included" at zero cost
	if res, _ := w.Poll(context.Background()); len(res) != 0 {
		t.Fatal("inside the timeout it stays pending")
	}
	now = now.Add(2 * time.Minute)
	res, _ = w.Poll(context.Background())
	ni := got["M1"][2]
	if len(res) != 1 || res[0].Status != "not-included" || ni.Landed || ni.Reverted || ni.NetCents != 0 || ni.GasCostCents != 0 {
		t.Fatalf("timeout: %+v", res)
	}
}

func TestWatcherRPCErrorKeepsPending(t *testing.T) {
	n := &rcNode{fail: true}
	calls := 0
	w := &Watcher{RPC: n, Now: time.Now, NativeUSD: func() float64 { return 1 },
		Token:  func([20]byte) (float64, uint8, bool) { return 0, 0, false },
		Record: func(string, strategy.Outcome) error { calls++; return nil }, Timeout: time.Nanosecond}
	w.Add(Pending{Hash: hash(9), Module: "M1", SentAt: time.Now().Add(-time.Hour)})
	if _, err := w.Poll(context.Background()); err == nil || calls != 0 {
		t.Fatal("an RPC error must not be booked as not-included")
	}
	n.fail, n.rcs = false, map[string]string{hx(hash(9)): receipt("0x0")}
	if res, _ := w.Poll(context.Background()); len(res) != 1 || calls != 1 {
		t.Fatal("checked again on the next poll")
	}
}

// End to end with the Runner: MORE than max_reverts_in_row (3) reverts in a row trip the kill switch, from REAL receipts.
func TestWatcherTripsKillSwitch(t *testing.T) {
	r := strategy.NewRunner(nil, nil, nil)
	_ = r.Add(mod{}, strategy.Limits{Enabled: true, MinNetCents: 1, MaxSizeCents: 1e9, MaxGasDayCents: 1e6, MaxLossDayCents: 1e6, MaxRevertsInRow: 3})
	n := &rcNode{rcs: map[string]string{}}
	w := &Watcher{RPC: n, NativeUSD: func() float64 { return 4000 }, Token: func([20]byte) (float64, uint8, bool) { return 0, 0, false },
		Record: r.Record}
	for i := byte(1); i <= 4; i++ {
		n.rcs[hx(hash(i))] = receipt("0x0")
		w.Add(Pending{Hash: hash(i), Module: "m", SentAt: time.Now()})
	}
	_, _ = w.Poll(context.Background())
	if st := r.Stats()["m"]; !st.Killed || st.Reverted != 4 {
		t.Fatalf("kill switch from receipts: %+v", st)
	}
}

// O5 end to end: a reverted receipt cools the plan's positions in the Runner (the Key when it has no Groups).
func TestWatcherCoolsRevertedPositions(t *testing.T) {
	r := strategy.NewRunner(nil, nil, nil)
	_ = r.Add(mod{}, strategy.Limits{Enabled: true, MinNetCents: 1, MaxSizeCents: 1e9, MaxGasDayCents: 1e6, MaxLossDayCents: 1e6,
		MaxRevertsInRow: 9, CooldownAfterRevert: time.Minute})
	n := &rcNode{rcs: map[string]string{hx(hash(1)): receipt("0x0"), hx(hash(2)): receipt("0x0"), hx(hash(3)): receipt("0x1")}}
	w := &Watcher{RPC: n, NativeUSD: func() float64 { return 4000 }, Token: func([20]byte) (float64, uint8, bool) { return 0, 0, false },
		Record: r.Record}
	w.Add(Pending{Hash: hash(1), Module: "m", SentAt: time.Now(),
		Plan: strategy.Plan{Opp: strategy.Opportunity{Key: "mkt:batch2", Groups: []string{"mkt:u1", "mkt:u2"}}}},
		Pending{Hash: hash(2), Module: "m", SentAt: time.Now(), Plan: strategy.Plan{Opp: strategy.Opportunity{Key: "solo"}}},
		Pending{Hash: hash(3), Module: "m", SentAt: time.Now(), Plan: strategy.Plan{Opp: strategy.Opportunity{Key: "won", Groups: []string{"mkt:u3"}}}})
	if _, err := w.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	for g, want := range map[string]bool{"mkt:u1": true, "mkt:u2": true, "solo": true, "mkt:u3": false, "mkt:batch2": false} {
		if _, ok := r.Cooling("m", g); ok != want {
			t.Errorf("%s cooling = %v, want %v", g, ok, want)
		}
	}
}

// W6.3 money split: 500,000 gas x 0.01 gwei = 5e12 wei, base fee 0.004 gwei -> tip 0.006 gwei x 500k = 3e12 wei,
// L1 fee 1e12 wei; at ETH $400,000 (round cents): gas $2.40, tip $1.20, L1 $0.40; profit 512.30 USDC.
func TestWatcherMoneySplit(t *testing.T) {
	rcJSON := strings.Replace(receipt("0x1", transfer(usdcTok, liqAddr, owner, 512_300_000)), `"status"`, `"blockNumber":"0x10","status"`, 1)
	n := &rcNode{rcs: map[string]string{hx(hash(1)): rcJSON}, baseFee: "0x3d0900"} // 4,000,000 wei
	w := &Watcher{RPC: n, Liquidator: liqAddr, Owner: owner, NativeUSD: func() float64 { return 400_000 },
		Token: func(a [20]byte) (float64, uint8, bool) { return 1, 6, a == usdcTok }}
	w.Add(Pending{Hash: hash(1), Module: "M1", SentAt: time.Now()})
	res, err := w.Poll(context.Background())
	if err != nil || len(res) != 1 {
		t.Fatal(len(res), err)
	}
	r := res[0]
	if r.Block != 16 || r.GasUsed != 500_000 || r.Outcome.GasCostCents != 240 || r.TipCents != 120 || r.L1Cents != 40 ||
		r.ProfitCents != 51_230 || r.Outcome.NetCents != 50_990 {
		t.Fatalf("split: %+v", r)
	}
	n.baseFee = "" // base fee unknown: the tip is marked, not guessed
	n.rcs[hx(hash(2))] = rcJSON
	w.Add(Pending{Hash: hash(2), Module: "M1", SentAt: time.Now()})
	if res, _ := w.Poll(context.Background()); len(res) != 1 || res[0].TipCents != -1 || res[0].Outcome.NetCents != 50_990 {
		t.Fatalf("unknown tip: %+v", res)
	}
}
