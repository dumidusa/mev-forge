package main

// B1 backtest: the pure part. A real liquidation (a "race") + what our replayed bot had planned before it
// + what the winner paid -> would we have won, and at what NET? No I/O here: everything is tested offline.
//
//	race (real Liquidate in block B, class from the detector)
//	   │
//	   ├─ our newest would-send plan with  plan block + delay < B ?  ── no ──► late / dropped / no-plan   (lost)
//	   │
//	   ├─ normal plan (a tx sent at once)            ──► WIN first   (it lands before block B: nobody had taken it yet)
//	   ├─ waiting plan, winner NOT in the update's block (class SEEN)
//	   │                                             ──► WIN first   (ours is promoted right after the update)
//	   ├─ waiting plan, winner is an SVR auction tx  ──► svr         (the price is written inside the winner's tx: lost)
//	   ├─ waiting plan, same block as the update     ──► fee per gas decides: ours > winner's = WIN bid,
//	   │                                                 equal = tie (order unknown, not counted), lower = outbid
//	   └─ SVR leftover plan (W6.6): it fires only in block F of its round's secondary write (replayed logs)
//	        no write, write after the race or after our deadline  ──► svr no fire (lost)
//	        F <= our arrival (already written when parked)          ──► WIN first (it lands at once, like a normal tx)
//	        race in F: the auction winner itself = svr · another tx = fee per gas · race after F = WIN first
//
// Labels: winner's fee / gas / batch = OBSERVED (its receipt) · our plan, bid, NET = EXACT at the plan's block
// (the real M1 on the replayed state) · delay = ASSUMED · "would win" = ESTIMATED and an UPPER bound: a winner
// we out-bid by a little could have bid more, and two of our plans in one block share our lanes.

import (
	"fmt"
	"math"
	"sort"
	"strings"
)

// btSend is one plan the Runner would have sent (dry-run decision), as the tap on M1 saw it.
type btSend struct {
	Seq       int // unique per plan: a batch plan covers several positions but pays out once
	Block     uint64
	Key       string // the Runner's decision key
	Waiting   bool
	Liqs      int
	NetCents  int64
	SizeCents int64
	GasCents  int64
	TipCents  int64
	TipWei    uint64
	GasUnits  uint64
	SVRKey    string // W6.6: "aggregator:round" an SVR leftover plan waits for ("" = not one)
	Deadline  uint64 // the tx's contract deadline (unix s)
	Priority  int64  // validity.Cond.Priority: who gets the lanes (-lanes)
	PlanTs    uint64 // the plan block's timestamp (its life = Deadline - PlanTs)
	FirstPos  string // raceKey of its first position (a validity tx pins only that position's word)
	GoneBlock uint64 // first block where its FIRST position was liquidated by anyone (0 = never in the range)
}

// btRace is one real Morpho liquidation as the replayed detector classified it (a races.csv row).
type btRace struct {
	Block      uint64
	Tx         string
	Key        string // market id (10 chars) + ":" + borrower
	Pair       string
	Class      string // SEEN / SAME-BLOCK / ...
	Race       string // the detector's own verdict: in-time / in-time-waiting / late / dropped / no-plan
	LastAction string
}

// btWinner is the winning tx (OBSERVED from its receipt).
type btWinner struct {
	From    string
	PrioWei uint64
	PrioOK  bool
	Gas     uint64
	Liqs    int
	SVR     bool     // the tx carries the Chainlink SecondaryRoundIdUpdated of a feed of THIS market: an OEV auction win
	SVRAggs []string // every aggregator with a secondary update in the tx (lower-case)
	Known   bool
}

const (
	vWinFirst  = "WIN first"
	vWinBid    = "WIN bid"
	vTie       = "tie"
	vOutbid    = "outbid"
	vSVR       = "svr"
	vUnknown   = "fee unknown"
	vLate      = "late"
	vDropped   = "dropped"
	vNoPlan    = "no-plan"
	vSVRNoFire = "svr no fire" // W6.6: the awaited secondary write never came in time (fallback / later round)
	vNoLane    = "no lane"     // -lanes: a better plan held every lane at the fire block
)

// btResult is the answer for one race.
type btResult struct {
	Race    btRace
	Win     btWinner
	Plan    *btSend // the plan that would have been in place (nil = none in time)
	Verdict string
	Won     bool
}

// pickPlan: the newest plan of this position that was out early enough: plan block + delay < race block.
func pickPlan(sends []btSend, raceBlock, delay uint64) *btSend {
	var best *btSend
	for i := range sends {
		s := &sends[i]
		if s.Block+delay < raceBlock && (best == nil || s.Block >= best.Block) {
			best = s
		}
	}
	return best
}

// judge is the decision tree in the header comment. fires: the replay's secondary writes ("agg:round" -> block),
// only SVR leftover plans read it. Pure.
func judge(r btRace, sends []btSend, w btWinner, delay uint64, fires map[string]svrFire) btResult {
	out := btResult{Race: r, Win: w}
	p := pickPlan(sends, r.Block, delay)
	if p == nil {
		switch {
		case len(sends) > 0:
			out.Verdict = vLate
		case r.Race == "dropped":
			out.Verdict = vDropped
		default:
			out.Verdict = vNoPlan
		}
		return out
	}
	out.Plan = p
	if p.SVRKey != "" {
		f, ok := fires[p.SVRKey]
		switch {
		case !ok || f.Block > r.Block || (p.Deadline > 0 && f.Ts > p.Deadline):
			out.Verdict = vSVRNoFire
			return out
		case f.Block <= p.Block+delay || f.Block < r.Block: // promoted at F (or at once when parked), before the race
			out.Verdict, out.Won = vWinFirst, true
			return out
		}
		// race in block F: our tx sits right behind the auction tx; a public price before F (class SEEN) does
		// not put it earlier, so the fee decides even then
	}
	svrInF := p.SVRKey != ""
	switch {
	case !p.Waiting:
		out.Verdict, out.Won = vWinFirst, true
	case w.Known && w.SVR:
		out.Verdict = vSVR
	case r.Class == ClsSeen && !svrInF:
		out.Verdict, out.Won = vWinFirst, true
	case !w.Known || !w.PrioOK:
		out.Verdict = vUnknown
	case p.TipWei > w.PrioWei:
		out.Verdict, out.Won = vWinBid, true
	case p.TipWei == w.PrioWei:
		out.Verdict = vTie
	default:
		out.Verdict = vOutbid
	}
	return out
}

// applyLanes (W6.6 step 3, -lanes N; 0 = not modelled): a waiting plan's win counts only if it held one of the N
// lanes at its fire block F (SVR: its round's secondary write, or its arrival if written earlier; else the race
// block). Holders at F = the N highest-priority waiting plans (newest per key, ties: newer block, then key - the
// Sender's Refill order) that are in the sequencer (block + delay < F), inside their life (deadline - plan time,
// in blocks of blockMs) and whose positions nobody liquidated before F (re-park drops those). Pure: tested.
func applyLanes(rs []btResult, all []btSend, lanes int, delay, blockMs uint64, fires map[string]svrFire) []btResult {
	if lanes <= 0 || blockMs == 0 {
		return rs
	}
	cache := map[uint64]map[string]bool{}
	out := append([]btResult(nil), rs...)
	for i := range out {
		r := &out[i]
		if !r.Won || r.Plan == nil || !r.Plan.Waiting {
			continue
		}
		f := laneBlock(r, delay, fires)
		h, ok := cache[f]
		if !ok {
			h = map[string]bool{}
			for _, x := range laneHolders(all, lanes, delay, blockMs, f) {
				h[x.Key] = true
			}
			cache[f] = h
		}
		if !h[r.Plan.Key] {
			r.Verdict, r.Won = vNoLane, false
		}
	}
	return out
}

// laneBlock: the block where a waiting plan needs its lane (SVR: its round's write, or its arrival if earlier).
func laneBlock(r *btResult, delay uint64, fires map[string]svrFire) uint64 {
	f := r.Race.Block
	if r.Plan.SVRKey != "" {
		if fr, ok := fires[r.Plan.SVRKey]; ok {
			f = max(fr.Block, r.Plan.Block+delay+1)
		}
	}
	return f
}

// laneHolders: the `lanes` plans holding a lane at block f (applyLanes). Pure.
func laneHolders(all []btSend, lanes int, delay, blockMs, f uint64) []*btSend {
	newest := map[string]*btSend{}
	for i := range all {
		x := &all[i]
		if !x.Waiting || x.Block+delay >= f {
			continue
		}
		if o := newest[x.Key]; o == nil || x.Block > o.Block {
			newest[x.Key] = x
		}
	}
	var live []*btSend
	for _, x := range newest {
		life := uint64(0)
		if x.Deadline > x.PlanTs {
			life = (x.Deadline - x.PlanTs) * 1000 / blockMs
		}
		if f > x.Block+life || (x.GoneBlock > 0 && x.GoneBlock < f) {
			continue
		}
		live = append(live, x)
	}
	sort.Slice(live, func(i, j int) bool {
		a, b := live[i], live[j]
		if a.Priority != b.Priority {
			return a.Priority > b.Priority
		}
		if a.Block != b.Block {
			return a.Block > b.Block
		}
		return a.Key < b.Key
	})
	return live[:min(lanes, len(live))]
}

// btSummary is the run's money answer.
type btSummary struct {
	Races, Won     int
	ByVerdict      map[string]int
	NetCents       int64   // each winning PLAN once (a batch plan wins several races)
	Plans          int     // winning plans
	P10, P50, P90  int64   // NET per winning plan (cents)
	TopMarket      string  // pair with the biggest share of the NET
	TopMarketShare float64 // 0..1
	TopPlanShare   float64 // the biggest single plan's share of the NET
	OurTipP50      uint64  // of plans in a fee race (WIN bid / tie / outbid)
	WinPrioP50     uint64  // winners' priority fee per gas in those races
	WinPrioP90     uint64
	GasWinP50      uint64 // winners' gas per liquidation (all races with a known winner)
	FeeRaces, Beat int
}

func quantI(xs []int64, q float64) int64 {
	if len(xs) == 0 {
		return 0
	}
	s := append([]int64(nil), xs...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	return s[int(math.Round(q*float64(len(s)-1)))]
}

func quantU(xs []uint64, q float64) uint64 {
	if len(xs) == 0 {
		return 0
	}
	s := append([]uint64(nil), xs...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	return s[int(math.Round(q*float64(len(s)-1)))]
}

// summarize adds the races up. A plan's NET counts once even when it wins several races (batch).
func summarize(rs []btResult) btSummary {
	s := btSummary{ByVerdict: map[string]int{}}
	seen := map[int]bool{}
	byPair := map[string]int64{}
	var nets []int64
	var ours, wins, gas []uint64
	for _, r := range rs {
		s.Races++
		s.ByVerdict[r.Verdict]++
		if r.Win.Known && r.Win.Liqs > 0 {
			gas = append(gas, r.Win.Gas/uint64(r.Win.Liqs))
		}
		if r.Verdict == vWinBid || r.Verdict == vTie || r.Verdict == vOutbid {
			s.FeeRaces++
			ours, wins = append(ours, r.Plan.TipWei), append(wins, r.Win.PrioWei)
			if r.Verdict == vWinBid {
				s.Beat++
			}
		}
		if !r.Won {
			continue
		}
		s.Won++
		if seen[r.Plan.Seq] {
			continue
		}
		seen[r.Plan.Seq] = true
		s.Plans++
		s.NetCents += r.Plan.NetCents
		nets = append(nets, r.Plan.NetCents)
		byPair[r.Race.Pair] += r.Plan.NetCents
	}
	s.P10, s.P50, s.P90 = quantI(nets, 0.1), quantI(nets, 0.5), quantI(nets, 0.9)
	s.OurTipP50, s.WinPrioP50, s.WinPrioP90, s.GasWinP50 = quantU(ours, 0.5), quantU(wins, 0.5), quantU(wins, 0.9), quantU(gas, 0.5)
	if s.NetCents > 0 {
		pairs := make([]string, 0, len(byPair))
		for p := range byPair {
			pairs = append(pairs, p)
		}
		sort.Slice(pairs, func(i, j int) bool {
			if byPair[pairs[i]] != byPair[pairs[j]] {
				return byPair[pairs[i]] > byPair[pairs[j]]
			}
			return pairs[i] < pairs[j]
		})
		s.TopMarket, s.TopMarketShare = pairs[0], float64(byPair[pairs[0]])/float64(s.NetCents)
		s.TopPlanShare = float64(quantI(nets, 1)) / float64(s.NetCents)
	}
	return s
}

// line prints one race: our plan, our bid, the winner's bid, would-win, NET.
func (r btResult) line() string {
	plan, bid, net := "none", "-", "-"
	if p := r.Plan; p != nil {
		kind := "normal"
		if p.Waiting {
			kind = "waiting"
		}
		plan = fmt.Sprintf("%s @%d", kind, p.Block)
		if p.Liqs > 1 {
			plan += fmt.Sprintf(" batch %d", p.Liqs)
		}
		bid = gwei(p.TipWei) + " gwei"
		net = centsUSD(p.NetCents)
		if p.NetCents == 0 {
			net = "$0.00"
		}
	} else if r.Race.LastAction != "" && r.Verdict == vDropped {
		plan = "dropped: " + r.Race.LastAction
		if len(plan) > 60 {
			plan = plan[:60]
		}
	}
	win := "?"
	if r.Win.Known {
		win = "? gwei"
		if r.Win.PrioOK {
			win = gwei(r.Win.PrioWei) + " gwei"
		}
		win += fmt.Sprintf(" by %s", shortHex(r.Win.From))
		if r.Win.Liqs > 1 {
			win += fmt.Sprintf(" batch %d", r.Win.Liqs)
		}
		if r.Win.SVR {
			win += " SVR"
		}
	}
	mark := "lost"
	if r.Won {
		mark = "WOULD WIN"
	}
	return fmt.Sprintf("RACE   block %d %-16s %s %-10s · plan %s · our bid %s · winner %s · %s (%s) · NET %s",
		r.Race.Block, r.Race.Pair, shortHex(userOf(r.Race.Key)), r.Race.Class, plan, bid, win, mark, r.Verdict, net)
}

func userOf(key string) string {
	if i := strings.LastIndex(key, ":"); i >= 0 {
		return key[i+1:]
	}
	return key
}

func shortHex(a string) string {
	if len(a) < 12 {
		return a
	}
	return a[:6] + "…" + a[len(a)-4:]
}

// ---- compare with a live dry run (the "matches the DECIDE lines" check) ----

// btDecision is one row of a decisions.csv (live dry run or backtest: same columns).
type btDecision struct {
	Block    uint64
	Key      string
	Action   string
	NetCents int64
}

type btCompare struct {
	Live, Matched          int // live decisions inside the replayed range / with a backtest decision of the same key near that block
	SameAction             int
	NetDiffP50, NetDiffP90 int64 // |NET live - NET backtest| over matched would-send pairs (cents)
	NetPairs               int
	Examples               []string // first mismatches
}

func wouldSend(a string) bool { return a == "dry-run" || a == "sent" }

// compareDecisions: for every live decision, the backtest decision of the SAME key whose block is closest
// (within tol blocks: the live bot decides on its own poll boundaries, a replay on -step boundaries).
// "Same action" = both would send, or both dropped for the same kind of reason (shortAction). Pure.
func compareDecisions(live, bt []btDecision, from, to, tol uint64) btCompare {
	by := map[string][]btDecision{}
	for _, d := range bt {
		by[d.Key] = append(by[d.Key], d)
	}
	var c btCompare
	var diffs []int64
	for _, l := range live {
		if l.Block < from || l.Block > to {
			continue
		}
		c.Live++
		var best *btDecision
		var bestGap uint64
		for i := range by[l.Key] {
			b := &by[l.Key][i]
			gap := l.Block - b.Block
			if b.Block > l.Block {
				gap = b.Block - l.Block
			}
			if gap <= tol && (best == nil || gap < bestGap) {
				best, bestGap = b, gap
			}
		}
		if best == nil {
			if len(c.Examples) < 10 {
				c.Examples = append(c.Examples, fmt.Sprintf("block %d %s: live %q, backtest has no decision for it within %d blocks", l.Block, shortKey(l.Key), shortAction(l.Action), tol))
			}
			continue
		}
		c.Matched++
		ls, bs := wouldSend(l.Action), wouldSend(best.Action)
		if ls == bs && (ls || shortAction(l.Action) == shortAction(best.Action)) {
			c.SameAction++
		} else if len(c.Examples) < 10 {
			c.Examples = append(c.Examples, fmt.Sprintf("block %d %s: live %q (NET %s), backtest %q at block %d (NET %s)", l.Block, shortKey(l.Key),
				shortAction(l.Action), centsUSD(l.NetCents), shortAction(best.Action), best.Block, centsUSD(best.NetCents)))
		}
		if ls && bs {
			d := l.NetCents - best.NetCents
			if d < 0 {
				d = -d
			}
			diffs = append(diffs, d)
		}
	}
	c.NetPairs, c.NetDiffP50, c.NetDiffP90 = len(diffs), quantI(diffs, 0.5), quantI(diffs, 0.9)
	return c
}
