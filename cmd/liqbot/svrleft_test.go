package main

import (
	"fmt"
	"testing"

	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/chainconf"
	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/dumidu/mev-sim/internal/modules/liquidation"
	"github.com/dumidu/mev-sim/internal/oracle"
	"github.com/dumidu/mev-sim/internal/strategy"
	"github.com/holiman/uint256"
)

func svrAnswerLog(agg oracle.Addr, answer uint64, round uint32, ts uint64) eth.Log {
	a, r, t := uint256.NewInt(answer).Bytes32(), uint256.NewInt(uint64(round)).Bytes32(), uint256.NewInt(ts).Bytes32()
	return eth.Log{Address: agg.String(), Topics: []string{oracle.TopicAnswerUpdated, eth.Hex(a[:]), eth.Hex(r[:])}, Data: t[:]}
}

func secondaryLog(agg oracle.Addr, round uint32) eth.Log {
	r := uint256.NewInt(uint64(round)).Bytes32()
	return eth.Log{Address: agg.String(), Topics: []string{oracle.TopicSecondaryRoundIdUpdated, eth.Hex(r[:])}}
}

// The collector keeps the newest primary round per ALLOWLISTED aggregator, drops it once its secondary write is
// seen (we would be late), and records every secondary write's block (the backtest judge needs it).
func TestSVRCollect(t *testing.T) {
	agg, other := oracle.Addr{0xaa}, oracle.Addr{0xab}
	s := newSVRLeftState(map[oracle.Addr]bool{agg: true}, 10)
	s.collect([]eth.Log{svrAnswerLog(other, 190e9, 7, 1), svrAnswerLog(agg, 190e9, 2242, 1)}, chain.Header{Number: 100, Timestamp: 1_000})
	if p, ok := s.pending[agg]; len(s.pending) != 1 || !ok || p.round != 2242 || p.answer.Uint64() != 190e9 || p.block != 100 {
		t.Fatalf("pending %+v", s.pending)
	}
	s.collect([]eth.Log{svrAnswerLog(agg, 191e9, 2243, 2)}, chain.Header{Number: 101, Timestamp: 1_000})
	if s.pending[agg].round != 2243 {
		t.Fatal("a newer primary round replaces the older one")
	}
	s.collect([]eth.Log{secondaryLog(agg, 2243), secondaryLog(other, 9)}, chain.Header{Number: 104, Timestamp: 1_001})
	if len(s.pending) != 0 || s.skipped["auction already in (late)"] != 1 {
		t.Fatalf("the secondary write came first: %+v %v", s.pending, s.skipped)
	}
	if f, ok := s.fires[svrFireKey(agg.String(), 2243)]; !ok || f.Block != 104 || f.Ts != 1_001 || len(s.fires) != 1 {
		t.Fatalf("fires %+v", s.fires)
	}
}

// earlyDetector's position (10 WETH, 17,000 USDC debt, LLTV 86 %) on an SVR feed (polled secondary proxy, visible
// ETH $2,000): liquidatable iff the answer <= 197,674,418,609 (hand trigger, TestAnticipate). A primary round of
// an allowlisted aggregator hands M1 a leftover plan only when round r's answer crosses that line.
func TestAnticipateSVR(t *testing.T) {
	d, agg, o := earlyDetector(t)
	d.cfg = &chainconf.Config{Chain: "base"}
	d.morphoAddr = "0xbbbbbbbbbb9cc5e90e3b3af64bdaf62c37eeffcb"
	d.mod = &modRunner{ch: make(chan strategy.Event, 8)}
	d.osy.S.SetPolled(o.Feeds[0]) // SVR feeds are polled: the visible answer is the secondary proxy's
	d.svr = newSVRLeftState(map[oracle.Addr]bool{agg: true}, 10)
	d.svr.skipTop = 0 // one position here: the planner, not the auction ranking (TestSVRRankSkipsWhatTheAuctionTakes)
	round := func(r uint32, answer uint64, n uint64) (*liquidation.Anticipated, bool) {
		d.svr.collect([]eth.Log{svrAnswerLog(agg, answer, r, 1_700_000_000)}, chain.Header{Number: n, Timestamp: 1_700_000_000})
		d.anticipateSVR(chain.Header{Number: n, Timestamp: 1_700_000_000})
		if len(d.mod.ch) == 0 {
			return nil, false
		}
		return (<-d.mod.ch).Payload.(*liquidation.Anticipated), true
	}
	if _, ok := round(2242, 198_000_000_000, 100); ok || len(d.svr.skipped) != 0 {
		t.Fatalf("$1,980 > the trigger: the float pre-filter drops it, no plan (%v)", d.svr.skipped)
	}
	if _, ok := round(2244, 197_674_418_610, 101); ok || d.svr.skipped["healthy at round r"] != 1 {
		t.Fatalf("one unit above the trigger: passes the float pre-filter, healthy in the EXACT check (%v)", d.svr.skipped)
	}
	a, ok := round(2245, 197_674_418_609, 102)
	if !ok || len(a.Hits) != 1 || len(a.Watches) != 1 || a.Env == nil {
		t.Fatalf("exactly at the trigger: one plan, got %+v", a)
	}
	w := a.Watches[0]
	if w.SVRRound != 2245 || w.Aggregator != agg.String() || w.Morpho != d.morphoAddr || w.Trigger.Answer.Uint64() != 197_674_418_609 || !w.Trigger.Below {
		t.Fatalf("watch %+v", w)
	}
	if h := a.Hits[0]; h.Health.Healthy || h.Price.Dec() != "1976744186090000000000000000" {
		t.Fatalf("hit at round r's price: healthy %v price %s", h.Health.Healthy, h.Price.Dec())
	}
	if key := liquidation.WaitKey(a.Hits[0].Key, &w); key != fmt.Sprintf("v:%s:%s:s2245", a.Hits[0].Key.Market, a.Hits[0].Key.User) {
		t.Fatalf("key %s", key)
	}
	d.svr.pending[agg] = svrPrimary{agg: agg, round: 2245, answer: *uint256.NewInt(197_674_418_609), block: 102}
	d.anticipateSVR(chain.Header{Number: 103, Timestamp: 1_700_000_000})
	if len(d.mod.ch) != 0 {
		t.Fatal("the same round is handed once")
	}
	// a round of an aggregator that is NOT on the allowlist (unproven slot) never plans
	other := oracle.Addr{0xab}
	d.svr.collect([]eth.Log{svrAnswerLog(other, 150e9, 9, 1)}, chain.Header{Number: 104})
	d.anticipateSVR(chain.Header{Number: 104, Timestamp: 1_700_000_000})
	if len(d.mod.ch) != 0 || len(d.svr.pending) != 0 {
		t.Fatal("unproven aggregator: nothing")
	}
	// already liquidatable at the visible price: a normal hit, not an SVR plan
	d.osy.S.SetFeed(o.Feeds[0], *uint256.NewInt(190e9), 1, false)
	d.osy.S.EndBlock(105)
	if _, ok := round(2246, 180e9, 105); ok || d.svr.skipped["liquidatable now (normal hit)"] != 1 {
		t.Fatalf("visible $1,900: normal hit (%v)", d.svr.skipped)
	}
	// an EVENT feed on that aggregator (the primary is public at once) is not an SVR leftover
	d2, agg2, _ := earlyDetector(t)
	d2.cfg, d2.mod = &chainconf.Config{Chain: "base"}, &modRunner{ch: make(chan strategy.Event, 8)}
	d2.svr = newSVRLeftState(map[oracle.Addr]bool{agg2: true}, 10)
	d2.svr.skipTop = 0
	d2.svr.collect([]eth.Log{svrAnswerLog(agg2, 190e9, 2242, 1)}, chain.Header{Number: 100})
	d2.anticipateSVR(chain.Header{Number: 100, Timestamp: 1_700_000_000})
	if len(d2.mod.ch) != 0 {
		t.Fatal("event feed: no SVR plan")
	}
	if d.svr.handed != 1 || len(d.svr.unique) != 1 || d.svr.rounds < 4 {
		t.Fatalf("counters handed %d unique %d rounds %d", d.svr.handed, len(d.svr.unique), d.svr.rounds)
	}
}

// The allowlist file: results/60's 10 PASS aggregators, never the 2 unproven ones.
func TestSVRProvenAllowlist(t *testing.T) {
	allow, src, err := loadSVRProven("../../config/base_svr_slot_proven.json")
	if err != nil {
		t.Fatal(err)
	}
	if len(allow) != 10 || src == "" {
		t.Fatalf("%d aggregators (want the 10 PASS of results/60), source %q", len(allow), src)
	}
	for _, a := range []string{"0x440a3800e459e3bc77df690d17c718651718344e", "0xaa768940e12b59b37ec6a334d343bd0dc43aabd1"} {
		x, _ := oracle.ParseAddr(a)
		if allow[x] {
			t.Fatalf("%s has no slot proof yet: must not be allowlisted", a)
		}
	}
	for _, a := range []string{"0x05c84a58fe042275b37db038baacd15f410c7bb0", "0x137233996b6586a110bb7a753248e26cc0307b1b",
		"0xe5ec87a39445b8d5b751b116802a53c5ae7e9df1", "0xfa9ebd1fc381c5babb495bb53664ae9b6665e4e4"} {
		x, _ := oracle.ParseAddr(a)
		if !allow[x] {
			t.Fatalf("%s PASSED in results/60", a)
		}
	}
	if _, _, err := loadSVRProven("../../config/missing.json"); err == nil {
		t.Fatal("flag on + no allowlist file = an error, never 'all feeds'")
	}
}

// Backtest judge for an SVR leftover plan (parked at block 100, delay 2 -> in the sequencer before block 103).
// It fires only in the block F where its round's secondary write lands (fires map), and only before its deadline.
func TestJudgeSVR(t *testing.T) {
	agg := "0x57b823541ab83ecdcd0b25a23d8fd572764d4ad9"
	key := svrFireKey(agg, 2242)
	plan := btSend{Seq: 1, Block: 100, Waiting: true, TipWei: 15*g + g/2, NetCents: 4900, Liqs: 1, SVRKey: key, Deadline: 1_060}
	rival := btWinner{Known: true, PrioOK: true, PrioWei: 15 * g, Liqs: 1}
	auction := btWinner{Known: true, PrioOK: true, PrioWei: 1, Liqs: 3, SVR: true}
	at := func(b, ts uint64) map[string]svrFire { return map[string]svrFire{key: {Block: b, Ts: ts}} }
	cases := []struct {
		name    string
		race    btRace
		win     btWinner
		fires   map[string]svrFire
		verdict string
		won     bool
	}{
		{"another tx in the auction block, we bid more", btRace{Block: 105, Class: ClsSameBlock}, rival, at(105, 1_010), vWinBid, true},
		{"another tx in the auction block bids more", btRace{Block: 105, Class: ClsSameBlock},
			btWinner{Known: true, PrioOK: true, PrioWei: 97 * g, Liqs: 1}, at(105, 1_010), vOutbid, false},
		{"the auction winner itself took it", btRace{Block: 105, Class: ClsSameBlock}, auction, at(105, 1_010), vSVR, false},
		{"liquidated blocks after the auction write: ours went first", btRace{Block: 110, Class: ClsSeen}, rival, at(105, 1_010), vWinFirst, true},
		{"written before we arrived: ours lands as soon as it is parked", btRace{Block: 110, Class: ClsSeen}, rival, at(101, 1_000), vWinFirst, true},
		{"no secondary write in the replay (fallback): never fires", btRace{Block: 110, Class: ClsSameBlock}, rival, nil, vSVRNoFire, false},
		{"liquidated BEFORE the write", btRace{Block: 104, Class: ClsSameBlock}, rival, at(105, 1_010), vSVRNoFire, false},
		{"write after our deadline", btRace{Block: 400, Class: ClsSameBlock}, rival, at(400, 1_061), vSVRNoFire, false},
	}
	for _, c := range cases {
		got := judge(c.race, []btSend{plan}, c.win, 2, c.fires)
		if got.Verdict != c.verdict || got.Won != c.won {
			t.Errorf("%s: got %q won=%v, want %q won=%v", c.name, got.Verdict, got.Won, c.verdict, c.won)
		}
	}
}

// W6.6 step 3: the auction tx takes the BIGGEST positions of a market (results/61: batches of 1-30, always the
// top by size, OBSERVED). Per market: drop the top K by GROSS, keep the rest biggest first (the batch's first
// borrower must pay its gas + tip alone), at most max. Hand: GROSS 50 10 40 20 30, K 2 -> drop 50, 40 -> 30 20 10.
func TestSVRRankSkipsWhatTheAuctionTakes(t *testing.T) {
	mk := func(gs ...float64) []svrCand {
		var out []svrCand
		for _, g := range gs {
			out = append(out, svrCand{gross: g})
		}
		return out
	}
	grosses := func(cs []svrCand) []float64 {
		var out []float64
		for _, c := range cs {
			out = append(out, c.gross)
		}
		return out
	}
	keep, took := svrRank(mk(50, 10, 40, 20, 30), 2, 10)
	if fmt.Sprint(grosses(keep)) != "[30 20 10]" || took != 2 {
		t.Fatalf("keep %v took %d", grosses(keep), took)
	}
	if keep, _ := svrRank(mk(50, 10, 40, 20, 30), 2, 2); fmt.Sprint(grosses(keep)) != "[30 20]" {
		t.Fatalf("max 2: %v", grosses(keep))
	}
	if keep, took := svrRank(mk(5, 4), 30, 10); len(keep) != 0 || took != 2 {
		t.Fatal("a market with <= K positions: the auction takes them all, nothing left for us")
	}
	if keep, _ := svrRank(mk(5, 4), 0, 10); fmt.Sprint(grosses(keep)) != "[5 4]" {
		t.Fatal("K 0 = the old ranking (biggest first)")
	}
}

// 1-lane model: a waiting plan wins only while it holds a lane at its fire block. Holder = the highest priority
// plan that is in the sequencer (block + delay < F), not past its deadline (life = deadline - plan time, in
// blocks of 200 ms) and whose position nobody took before F. Hand: A (prio 500, normal, block 100, life 360 s =
// 1,800 blocks) races at 103; B (prio 900, SVR, block 100, life 60 s = 300 blocks) fires at 105.
func TestLanes(t *testing.T) {
	A := btSend{Seq: 1, Key: "v:a", Block: 100, Waiting: true, Priority: 500, PlanTs: 1_000, Deadline: 1_360, NetCents: 100}
	B := btSend{Seq: 2, Key: "v:b:s7", Block: 100, Waiting: true, Priority: 900, PlanTs: 1_000, Deadline: 1_060, NetCents: 200, SVRKey: "agg:7"}
	fires := map[string]svrFire{"agg:7": {Block: 105, Ts: 1_001}}
	res := func(raceA uint64) []btResult {
		a, b := A, B
		return []btResult{{Race: btRace{Block: raceA}, Plan: &a, Verdict: vWinBid, Won: true},
			{Race: btRace{Block: 110}, Plan: &b, Verdict: vWinFirst, Won: true}}
	}
	verdicts := func(rs []btResult) string { return rs[0].Verdict + "|" + rs[1].Verdict }
	if v := verdicts(applyLanes(res(103), []btSend{A, B}, 0, 2, 200, fires)); v != "WIN bid|WIN first" {
		t.Fatalf("lanes 0 = not modelled: %s", v)
	}
	if v := verdicts(applyLanes(res(103), []btSend{A, B}, 1, 2, 200, fires)); v != "no lane|WIN first" {
		t.Fatalf("1 lane: B holds it at 103 and 105: %s", v)
	}
	if v := verdicts(applyLanes(res(103), []btSend{A, B}, 2, 2, 200, fires)); v != "WIN bid|WIN first" {
		t.Fatalf("2 lanes: both: %s", v)
	}
	gone := B
	gone.GoneBlock = 102 // B's position was taken at 102: re-park drops it, A gets the lane (and B cannot fire)
	if v := verdicts(applyLanes(res(103), []btSend{A, gone}, 1, 2, 200, fires)); v != "WIN bid|no lane" {
		t.Fatalf("B gone before 103: %s", v)
	}
	if v := verdicts(applyLanes(res(500), []btSend{A, B}, 1, 2, 200, fires)); v != "WIN bid|WIN first" {
		t.Fatalf("B dead after 300 blocks, A holds at 500: %s", v)
	}
	if rs := applyLanes(res(103), []btSend{A, B}, 1, 2, 200, fires); rs[0].Won || !rs[1].Won {
		t.Fatal("Won follows the verdict")
	}
}

// The default K is the observed max auction batch (30): a lone near position is the auction's, not ours.
func TestSVRDefaultSkipsTheAuctionTake(t *testing.T) {
	d, agg, o := earlyDetector(t)
	d.cfg, d.mod = &chainconf.Config{Chain: "base"}, &modRunner{ch: make(chan strategy.Event, 8)}
	d.osy.S.SetPolled(o.Feeds[0])
	d.svr = newSVRLeftState(map[oracle.Addr]bool{agg: true}, 10)
	if d.svr.skipTop != 30 {
		t.Fatalf("default K %d", d.svr.skipTop)
	}
	d.svr.collect([]eth.Log{svrAnswerLog(agg, 190e9, 2242, 1)}, chain.Header{Number: 100})
	d.anticipateSVR(chain.Header{Number: 100, Timestamp: 1_700_000_000})
	if len(d.mod.ch) != 0 || d.svr.skipped["auction takes (top by GROSS)"] != 1 {
		t.Fatalf("one position, K 30: the auction takes it (%v)", d.svr.skipped)
	}
}
