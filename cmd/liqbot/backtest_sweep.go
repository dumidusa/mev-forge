package main

// H3 (docs/FABLE_WEEK.md): `backtest -bid-sweep`. The replay already has, per real race, our in-time plan and
// the winner's fee. Here the SAME races are judged again under other bid rules. Pure, offline, tested.
//
//	in-time plan (EXACT at its block)          rule (share / floor / cap)
//	   NET before bid = NET + tip   ───────►   new tip per gas  ───────►  judge() again vs the winner's fee (OBSERVED)
//	                                           new NET = NET before bid - new tip cost
//
// Limits (say them with every number): the plan's SIZE and sale are not chosen again for the new tip (ESTIMATED);
// "wins" is an UPPER bound (a winner we beat by a little could have bid more); only same-block fee races move
// with the bid, the other verdicts stay as they are.

import (
	"encoding/csv"
	"fmt"
	"io"
	"math/big"

	"github.com/dumidu/mev-sim/internal/bid"
	"github.com/dumidu/mev-sim/internal/validity"
)

type sweepRule struct {
	Name string
	Rule bid.Rule
}

const gweiWei = 1_000_000_000

// sweepRules: the 8 rules of H3. base = the bid rule of this run (modules file + flags).
//
//	flat 15.5        floor = cap = 15.5 gwei (the W6 floor, whatever the NET)
//	cap N            base share and floor, cap N gwei
//	X % of NET       share X, base floor and cap
func sweepRules(base bid.Rule) []sweepRule {
	out := []sweepRule{{"flat 15.5 gwei", bid.Rule{FloorWei: 15_500_000_000, CapWei: 15_500_000_000}}}
	for _, c := range []uint64{17, 25, 40, 60} {
		r := base
		r.CapWei = c * gweiWei
		r.FloorWei = min(r.FloorWei, r.CapWei)
		out = append(out, sweepRule{fmt.Sprintf("cap %d gwei", c), r})
	}
	for _, s := range []uint64{3, 10, 20} {
		r := base
		r.ShareBps = s * 100
		out = append(out, sweepRule{fmt.Sprintf("%d %% of NET", s), r})
	}
	return out
}

// sweepRow is one rule's answer.
type sweepRow struct {
	Name                   string
	Rule                   bid.Rule
	InTime                 int   // races with an in-time plan that could be re-priced
	Skipped                int   // of those: the rule's tip eats the whole NET -> not sent
	Won, FeeRaces, FeeWon  int   // FeeRaces = same-block races the fee decides (WIN bid / tie / outbid)
	Plans                  int   // winning plans (a batch plan counts once)
	NetCents, TipCents     int64 // of the winning plans, after / for the new tip
	TipP50Wei              uint64
	LaneP50Wei, LaneMaxWei *big.Int // gas limit x maxFee the lane must hold for ONE parked tx
	WorstP50, WorstMax     int64    // cents: the tx lands and reverts at the END (all gas + tip)
	LostP50, LostMax       int64    // cents: a lost race reverts early (revert_gas); = Worst when revert_gas is 0
}

// bidSweepRun re-judges every in-time race under each rule.
func bidSweepRun(results []btResult, rules []sweepRule, delay, revertGas uint64) []sweepRow {
	out := make([]sweepRow, 0, len(rules))
	for _, sr := range rules {
		row := sweepRow{Name: sr.Name, Rule: sr.Rule, LaneP50Wei: new(big.Int), LaneMaxWei: new(big.Int)}
		won, priced := map[int]bool{}, map[int]bool{}
		var tips, lanes []uint64
		var worst, lost []int64
		for _, r := range results {
			p := r.Plan
			if p == nil || p.NativeUSD <= 0 || p.GasUnits == 0 {
				continue
			}
			row.InTime++
			before := p.NetCents + p.TipCents
			tip, cost, ok := sr.Rule.Tip(before, p.GasUnits, p.NativeUSD)
			if !ok {
				row.Skipped++
				continue
			}
			q := *p
			q.TipWei, q.TipCents, q.NetCents, q.GasCents = tip, cost, before-cost, p.GasCents-p.TipCents+cost
			if !priced[q.Seq] { // per-tx numbers: once per plan
				priced[q.Seq] = true
				tips = append(tips, tip)
				limit := q.GasUnits + q.GasUnits/2 // M1.GasLimit: gas used x 1.5
				need := new(big.Int).Mul(new(big.Int).SetUint64(limit), validity.MaxFeeWei(q.BaseFee, 0, tip))
				lanes = append(lanes, need.Div(need, big.NewInt(gweiWei)).Uint64()) // in gwei: fits uint64
				worst = append(worst, q.GasCents)
				l := q.GasCents
				if revertGas > 0 && revertGas < q.GasUnits {
					l = int64((uint64(q.GasCents)*revertGas + q.GasUnits - 1) / q.GasUnits)
				}
				lost = append(lost, l)
			}
			j := judge(r.Race, []btSend{q}, r.Win, delay)
			switch j.Verdict {
			case vWinBid, vTie, vOutbid:
				row.FeeRaces++
				if j.Won {
					row.FeeWon++
				}
			}
			if !j.Won {
				continue
			}
			row.Won++
			if !won[q.Seq] {
				won[q.Seq] = true
				row.Plans++
				row.NetCents += q.NetCents
				row.TipCents += q.TipCents
			}
		}
		row.TipP50Wei = quantU(tips, 0.5)
		row.LaneP50Wei.Mul(new(big.Int).SetUint64(quantU(lanes, 0.5)), big.NewInt(gweiWei))
		row.LaneMaxWei.Mul(new(big.Int).SetUint64(quantU(lanes, 1)), big.NewInt(gweiWei))
		row.WorstP50, row.WorstMax = quantI(worst, 0.5), quantI(worst, 1)
		row.LostP50, row.LostMax = quantI(lost, 0.5), quantI(lost, 1)
		out = append(out, row)
	}
	return out
}

func writeBidSweep(w io.Writer, rows []sweepRow, base bid.Rule, revertGas uint64) {
	fmt.Fprintf(w, "\n== bid sweep (H3) · same races, same plans, only the tip rule changes · base rule: %.2f %% of NET, floor %s, cap %s gwei\n",
		float64(base.ShareBps)/100, gwei(base.FloorWei), gwei(base.CapWei))
	fmt.Fprintf(w, "%-15s %7s %5s %9s %11s %10s %9s %19s %19s %17s\n", "rule", "in-time", "skip", "wins", "fee races", "NET", "tip p50", "lane ETH p50/max", "worst $/tx p50/max", "lost race p50/max")
	for _, r := range rows {
		fmt.Fprintf(w, "%-15s %7d %5d %9d %5d of %-3d %10s %9s %9.5f/%9.5f %9s/%9s %8s/%8s\n", r.Name, r.InTime, r.Skipped, r.Won, r.FeeWon, r.FeeRaces,
			usdCents(r.NetCents), gwei(r.TipP50Wei), weiETH(r.LaneP50Wei), weiETH(r.LaneMaxWei), usdCents(r.WorstP50), usdCents(r.WorstMax), usdCents(r.LostP50), usdCents(r.LostMax))
	}
	fmt.Fprintf(w, "labels: winners' fees OBSERVED · plans EXACT at their block · wins + NET ESTIMATED, UPPER bound (size not re-chosen, a winner could bid more)\n")
	fmt.Fprintf(w, "        NET = winning plans after gas and the new tip · lane ETH = gas limit (gas x 1.5) x maxFee (4 x base fee + tip) for ONE parked tx\n")
	fmt.Fprintf(w, "        worst = lands and reverts at the END (all gas + tip) · lost race = reverts early at revert_gas %d (0 = same as worst)\n", revertGas)
}

func writeBidSweepCSV(w io.Writer, rows []sweepRow) {
	cw := csv.NewWriter(w)
	cw.Write([]string{"rule", "share_bps", "floor_wei", "cap_wei", "in_time", "skipped", "wins", "fee_races", "fee_wins", "plans", "net_cents", "tip_cents",
		"tip_p50_wei", "lane_p50_wei", "lane_max_wei", "worst_p50_cents", "worst_max_cents", "lost_p50_cents", "lost_max_cents"})
	for _, r := range rows {
		cw.Write([]string{r.Name, fmt.Sprint(r.Rule.ShareBps), fmt.Sprint(r.Rule.FloorWei), fmt.Sprint(r.Rule.CapWei), fmt.Sprint(r.InTime), fmt.Sprint(r.Skipped),
			fmt.Sprint(r.Won), fmt.Sprint(r.FeeRaces), fmt.Sprint(r.FeeWon), fmt.Sprint(r.Plans), fmt.Sprint(r.NetCents), fmt.Sprint(r.TipCents), fmt.Sprint(r.TipP50Wei),
			r.LaneP50Wei.String(), r.LaneMaxWei.String(), fmt.Sprint(r.WorstP50), fmt.Sprint(r.WorstMax), fmt.Sprint(r.LostP50), fmt.Sprint(r.LostMax)})
	}
	cw.Flush()
}
