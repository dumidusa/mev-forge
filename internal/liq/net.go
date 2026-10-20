package liq

import (
	"math"

	"github.com/holiman/uint256"
)

// Float converts for display / USD estimates only (never for decisions).
func Float(x *uint256.Int) float64 { return toFloat(x) }

// NetSize is one liquidation size and the DEX sale of its collateral.
type NetSize struct {
	Bps    uint64       // share of MaxLiq, 10000 = 100%
	Seized uint256.Int  // collateral taken (collateral units)
	Repaid uint256.Int  // loan tokens paid (loan units)
	Out    *uint256.Int // loan tokens the DEX gives for Seized (nil = no quote)
	NetUSD float64      // set by PickNet
}

// PickNet is R1's net_usd + best_size (tools/liq_net_stage2.py):
// net = (out - repaid) / 10^loanDec * loanUSD - gasUSD, best = highest net.
// Returns -1 if no size has a quote.
func PickNet(sizes []NetSize, loanDec uint8, loanUSD, gasUSD float64) int {
	best := -1
	for i := range sizes {
		s := &sizes[i]
		if s.Out == nil {
			s.NetUSD = math.NaN()
			continue
		}
		s.NetUSD = (toFloat(s.Out)-toFloat(&s.Repaid))/math.Pow10(int(loanDec))*loanUSD - gasUSD
		if best < 0 || s.NetUSD > sizes[best].NetUSD {
			best = i
		}
	}
	return best
}
