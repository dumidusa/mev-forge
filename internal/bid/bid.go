// Package bid is the priority-fee rule (W5.2). On Base, every validity tx waiting on the same price
// slot is promoted at the same moment, then ordered by priority fee PER GAS (docs/BASE_ORDERING.md §5).
// So the bid is a share of what the plan earns, spread over the gas it uses:
//
//	tip per gas = ShareBps x NET-before-bid / gas used        (in wei of the gas token)
//	clamped to  [Floor, Cap]                                  (never below the floor, never above the cap)
//	paid        = tip x gas used                              (only the gas USED pays the tip)
//
// From R6 (results/35-bids, 2026-10-29, OBSERVED sweep): share 3 %, floor 0.02 gwei, cap 6 gwei out-bid 84 % of
// PUBLIC winners after Cobalt (UPPER bound) at 3 % of NET; cap 1 gwei only 57 %. Was ASSUMED: share 10 %, floor 0.002 gwei (the one
// public winner paid 0.0018 gwei, R22 OBSERVED), cap 1 gwei. All three come from the modules config.
package bid

import "math"

type Rule struct {
	ShareBps uint64 // share of NET-before-bid offered as the tip
	FloorWei uint64 // per gas
	CapWei   uint64 // per gas (0 = no cap: refused by the config check)
}

// Tip returns the priority fee per gas and its total cost in cents. ok=false: the plan cannot pay even
// the floor (NET after the bid would be <= 0), so it must be skipped.
func (r Rule) Tip(netCents int64, gasUsed uint64, nativeUSD float64) (tipWei uint64, costCents int64, ok bool) {
	if gasUsed == 0 || nativeUSD <= 0 || math.IsNaN(nativeUSD) || math.IsInf(nativeUSD, 0) || netCents <= 0 {
		return 0, 0, false
	}
	weiPerCent := 1e18 / (nativeUSD * 100) // wei of the gas token that 1 cent buys
	share := float64(netCents) * float64(r.ShareBps) / 10_000
	tip := math.Floor(share * weiPerCent / float64(gasUsed))
	if tip < float64(r.FloorWei) {
		tip = float64(r.FloorWei)
	}
	if r.CapWei > 0 && tip > float64(r.CapWei) {
		tip = float64(r.CapWei)
	}
	tipWei = uint64(tip)
	costCents = int64(math.Ceil(float64(tipWei) * float64(gasUsed) / weiPerCent)) // rounded up: never under-count
	if costCents >= netCents {
		return 0, 0, false
	}
	return tipWei, costCents, true
}
