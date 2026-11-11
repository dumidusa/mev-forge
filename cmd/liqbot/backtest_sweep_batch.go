package main

// B4 (docs/FABLE_WEEK.md): `backtest -bid-sweep-batch`. The same races and plans as -bid-sweep, but waiting plans
// of ONE market whose races landed in the SAME block share ONE liquidateMorphoBatch tx. Pure, offline, tested.
//
//	races of market M in block B        one batch tx                              per race
//	  plan 1 ─┐                         gas  = gas of plan 1 + extra x (n - 1)    judge() vs ITS winner's fee
//	  plan 2 ─┼──────────────────────►  NET before bid = sum(sale profit) - gas   won  -> its profit is in the batch
//	  plan 3 ─┘                         tip per gas = rule(NET before bid, gas)   lost -> the contract SKIPS that
//	                                                                                      borrower (try/catch)
//	  batch NET = profit of the WON borrowers - gas of the WHOLE batch - tip      (<= 0: minProfit reverts, no win)
//
// Why it can win: the tip is paid per gas, and a batch has more NET per gas (750k + 150k per extra, not 750k each).
// Labels: winners' fees OBSERVED · single plans EXACT at their block · gas per extra ASSUMED (no fork replay of a
// batch exists yet; winners 235k per liq at 11 in one tx, OBSERVED) · wins + NET ESTIMATED, UPPER bound.
// NOT on the tape: the sale of the SUMMED collateral in one swap (more price impact than each sale alone) and
// whether one feed round crosses every member's trigger price. A real `-m1-wait-batch` run answers both.

import (
	"encoding/csv"
	"fmt"
	"io"
	"math/big"
	"strings"

	"github.com/dumidu/mev-sim/internal/bid"
	"github.com/dumidu/mev-sim/internal/validity"
)

const maxBatchLiqs = 32 // Liquidator.sol MAX_BATCH

// batchRow is one rule's answer in batch mode, next to the single-tx answer of the same rule.
type batchRow struct {
	sweepRow             // Plans = winning txs (a batch counts once)
	Txs              int // txs that would be parked (batches + singles)
	SizeP50, SizeMax int // liquidations per tx
	Single           sweepRow
}

// btGroup is one tx to build: the distinct plans it carries and every race they cover.
type btGroup struct {
	plans []*btSend
	races [][]btResult // races[i] = the races of plans[i]
	liqs  int
}

func marketOf(r btRace) string {
	if i := strings.Index(r.Key, ":"); i > 0 {
		return r.Key[:i]
	}
	return r.Pair
}

// batchGroups: waiting plans of one market with a race in the same block -> one group (at most 32 liquidations);
// a normal plan (sent at once, not parked on the price) stays alone. Order = first appearance: deterministic.
func batchGroups(results []btResult) []*btGroup {
	var out []*btGroup
	open := map[string]*btGroup{} // group key -> the group still taking plans
	at := map[int]*btGroup{}      // plan seq -> its group
	idx := map[int]int{}
	for _, r := range results {
		p := r.Plan
		if p == nil || p.NativeUSD <= 0 || p.GasUnits == 0 {
			continue
		}
		if g := at[p.Seq]; g != nil {
			g.races[idx[p.Seq]] = append(g.races[idx[p.Seq]], r)
			continue
		}
		key := fmt.Sprintf("seq %d", p.Seq)
		if p.Waiting {
			key = fmt.Sprintf("%s@%d", marketOf(r.Race), r.Race.Block)
		}
		g := open[key]
		if g == nil || g.liqs+max(p.Liqs, 1) > maxBatchLiqs {
			g = &btGroup{}
			open[key] = g
			out = append(out, g)
		}
		at[p.Seq], idx[p.Seq] = g, len(g.plans)
		g.plans, g.races, g.liqs = append(g.plans, p), append(g.races, []btResult{r}), g.liqs+max(p.Liqs, 1)
	}
	return out
}

// bidSweepBatchRun re-judges every in-time race under each rule with the batch plans above.
func bidSweepBatchRun(results []btResult, rules []sweepRule, delay, revertGas, gasPerExtra uint64) []batchRow {
	groups := batchGroups(results)
	single := bidSweepRun(results, rules, delay, revertGas)
	out := make([]batchRow, 0, len(rules))
	for ri, sr := range rules {
		row := batchRow{sweepRow: sweepRow{Name: sr.Name, Rule: sr.Rule, LaneP50Wei: new(big.Int), LaneMaxWei: new(big.Int)}, Single: single[ri]}
		var tips, lanes []uint64
		var worst, lost, sizes []int64
		for _, g := range groups {
			nRaces := 0
			for _, rs := range g.races {
				nRaces += len(rs)
			}
			row.InTime += nRaces
			first := g.plans[0]
			gasUnits := first.GasUnits + gasPerExtra*uint64(g.liqs-max(first.Liqs, 1))
			// gas without the tip (L2 + L1 fee), scaled from the first plan's own price per gas, rounded up
			gasCents := int64((uint64(first.GasCents-first.TipCents)*gasUnits + first.GasUnits - 1) / first.GasUnits)
			var gross int64 // profit after the sale, before any gas
			for _, p := range g.plans {
				gross += p.NetCents + p.GasCents
			}
			tip, cost, ok := sr.Rule.Tip(gross-gasCents, gasUnits, first.NativeUSD)
			if !ok {
				row.Skipped += nRaces
				continue
			}
			row.Txs++
			sizes = append(sizes, int64(g.liqs))
			tips = append(tips, tip)
			need := new(big.Int).Mul(new(big.Int).SetUint64(gasUnits+gasUnits/2), validity.MaxFeeWei(first.BaseFee, 0, tip))
			lanes = append(lanes, need.Div(need, big.NewInt(gweiWei)).Uint64())
			w := gasCents + cost
			worst = append(worst, w)
			if revertGas > 0 && revertGas < gasUnits {
				w = int64((uint64(w)*revertGas + gasUnits - 1) / gasUnits)
			}
			lost = append(lost, w)

			var wonGross int64
			wonRaces, feeRaces, feeWon := 0, 0, 0
			for i, p := range g.plans {
				q := *p
				q.TipWei = tip
				planWon := false
				for _, r := range g.races[i] {
					j := judge(r.Race, []btSend{q}, r.Win, delay)
					switch j.Verdict {
					case vWinBid, vTie, vOutbid:
						feeRaces++
						if j.Won {
							feeWon++
						}
					}
					if j.Won {
						wonRaces, planWon = wonRaces+1, true
					}
				}
				if planWon {
					wonGross += p.NetCents + p.GasCents
				}
			}
			row.FeeRaces += feeRaces
			net := wonGross - gasCents - cost // the whole batch's gas: a skipped borrower costs less, not booked
			if wonRaces == 0 || net <= 0 {
				continue // nothing liquidated, or what is left is below minProfit: the tx reverts
			}
			row.FeeWon += feeWon
			row.Won += wonRaces
			row.Plans++
			row.NetCents += net
			row.TipCents += cost
		}
		row.TipP50Wei = quantU(tips, 0.5)
		row.LaneP50Wei.Mul(new(big.Int).SetUint64(quantU(lanes, 0.5)), big.NewInt(gweiWei))
		row.LaneMaxWei.Mul(new(big.Int).SetUint64(quantU(lanes, 1)), big.NewInt(gweiWei))
		row.WorstP50, row.WorstMax = quantI(worst, 0.5), quantI(worst, 1)
		row.LostP50, row.LostMax = quantI(lost, 0.5), quantI(lost, 1)
		row.SizeP50, row.SizeMax = int(quantI(sizes, 0.5)), int(quantI(sizes, 1))
		out = append(out, row)
	}
	return out
}

func writeBidSweepBatch(w io.Writer, rows []batchRow, base bid.Rule, revertGas, gasPerExtra uint64) {
	fmt.Fprintf(w, "\n== bid sweep, BATCH mode (B4) · waiting plans of one market with races in the same block = ONE liquidateMorphoBatch tx · base rule: %.2f %% of NET, floor %s, cap %s gwei\n",
		float64(base.ShareBps)/100, gwei(base.FloorWei), gwei(base.CapWei))
	fmt.Fprintf(w, "%-15s %7s %5s %4s %9s %11s %10s %9s %9s %19s %19s %17s   %s\n", "rule", "in-time", "skip", "txs", "wins", "fee races", "NET", "size p50/max", "tip p50", "lane ETH p50/max", "worst $/tx p50/max", "lost race p50/max", "vs single: wins, NET")
	for _, r := range rows {
		fmt.Fprintf(w, "%-15s %7d %5d %4d %9d %5d of %-3d %10s %8d/%-3d %9s %9.5f/%9.5f %9s/%9s %8s/%8s   %+d wins, %s (single %d wins, %s)\n", r.Name, r.InTime, r.Skipped, r.Txs, r.Won, r.FeeWon, r.FeeRaces,
			usdCents(r.NetCents), r.SizeP50, r.SizeMax, gwei(r.TipP50Wei), weiETH(r.LaneP50Wei), weiETH(r.LaneMaxWei), usdCents(r.WorstP50), usdCents(r.WorstMax), usdCents(r.LostP50), usdCents(r.LostMax),
			r.Won-r.Single.Won, signedUSD(r.NetCents-r.Single.NetCents), r.Single.Won, usdCents(r.Single.NetCents))
	}
	fmt.Fprintf(w, "labels: winners' fees OBSERVED · single plans EXACT at their block · batch gas = first plan + %d per extra liq (ASSUMED: no fork replay of a batch yet) · wins + NET ESTIMATED, UPPER bound\n", gasPerExtra)
	fmt.Fprintf(w, "        batch NET = profit of the borrowers we would win - gas of the WHOLE batch - tip (a lost borrower is skipped by the contract) · worst = lands and reverts at the END · lost race = early revert at revert_gas %d\n", revertGas)
	fmt.Fprintf(w, "        NOT on the tape: the sale of the SUMMED collateral in one swap (each sale was quoted alone: batch NET is too high on thin pools) and whether ONE feed round crosses every member's trigger.\n")
	fmt.Fprintf(w, "        Exact answer: record once with -m1-wait-batch (new reads, no -offline), then run it -offline.\n")
}

func signedUSD(c int64) string {
	if c < 0 {
		return "-" + usdCents(-c)
	}
	return "+" + usdCents(c)
}

func writeBidSweepBatchCSV(w io.Writer, rows []batchRow) {
	cw := csv.NewWriter(w)
	cw.Write([]string{"rule", "share_bps", "floor_wei", "cap_wei", "in_time", "skipped", "txs", "wins", "fee_races", "fee_wins", "winning_txs", "net_cents", "tip_cents",
		"size_p50", "size_max", "tip_p50_wei", "lane_p50_wei", "lane_max_wei", "worst_p50_cents", "worst_max_cents", "lost_p50_cents", "lost_max_cents", "single_wins", "single_net_cents"})
	for _, r := range rows {
		cw.Write([]string{r.Name, fmt.Sprint(r.Rule.ShareBps), fmt.Sprint(r.Rule.FloorWei), fmt.Sprint(r.Rule.CapWei), fmt.Sprint(r.InTime), fmt.Sprint(r.Skipped), fmt.Sprint(r.Txs),
			fmt.Sprint(r.Won), fmt.Sprint(r.FeeRaces), fmt.Sprint(r.FeeWon), fmt.Sprint(r.Plans), fmt.Sprint(r.NetCents), fmt.Sprint(r.TipCents), fmt.Sprint(r.SizeP50), fmt.Sprint(r.SizeMax),
			fmt.Sprint(r.TipP50Wei), r.LaneP50Wei.String(), r.LaneMaxWei.String(), fmt.Sprint(r.WorstP50), fmt.Sprint(r.WorstMax), fmt.Sprint(r.LostP50), fmt.Sprint(r.LostMax),
			fmt.Sprint(r.Single.Won), fmt.Sprint(r.Single.NetCents)})
	}
	cw.Flush()
}
