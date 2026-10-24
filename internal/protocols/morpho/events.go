// Package morpho holds the Morpho Blue ABI pieces the liquidation bot needs.
//
// Event signatures copied from morpho-org/morpho-blue src/libraries/EventsLib.sol
// (main branch, read 2026-10-17). `Id` is a bytes32 and `MarketParams` is the
// tuple (loanToken, collateralToken, oracle, irm, lltv).
package morpho

import (
	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/dumidu/mev-sim/internal/keccak"
)

// Events that change a borrower's position or a market's totals.
const (
	SigCreateMarket       = "CreateMarket(bytes32,(address,address,address,address,uint256))"
	SigSupply             = "Supply(bytes32,address,address,uint256,uint256)"
	SigWithdraw           = "Withdraw(bytes32,address,address,address,uint256,uint256)"
	SigBorrow             = "Borrow(bytes32,address,address,address,uint256,uint256)"
	SigRepay              = "Repay(bytes32,address,address,uint256,uint256)"
	SigSupplyCollateral   = "SupplyCollateral(bytes32,address,address,uint256)"
	SigWithdrawCollateral = "WithdrawCollateral(bytes32,address,address,address,uint256)"
	SigLiquidate          = "Liquidate(bytes32,address,address,uint256,uint256,uint256,uint256,uint256)"
	SigAccrueInterest     = "AccrueInterest(bytes32,uint256,uint256,uint256)"
)

// Topic0 of each event. Checked against fixed hex in events_test.go.
var (
	TopicCreateMarket       = topic(SigCreateMarket)
	TopicSupply             = topic(SigSupply)
	TopicWithdraw           = topic(SigWithdraw)
	TopicBorrow             = topic(SigBorrow)
	TopicRepay              = topic(SigRepay)
	TopicSupplyCollateral   = topic(SigSupplyCollateral)
	TopicWithdrawCollateral = topic(SigWithdrawCollateral)
	TopicLiquidate          = topic(SigLiquidate)
	TopicAccrueInterest     = topic(SigAccrueInterest)
)

// Events lists every tracked event: name -> topic0.
var Events = map[string]string{
	"CreateMarket":       TopicCreateMarket,
	"Supply":             TopicSupply,
	"Withdraw":           TopicWithdraw,
	"Borrow":             TopicBorrow,
	"Repay":              TopicRepay,
	"SupplyCollateral":   TopicSupplyCollateral,
	"WithdrawCollateral": TopicWithdrawCollateral,
	"Liquidate":          TopicLiquidate,
	"AccrueInterest":     TopicAccrueInterest,
}

func topic(sig string) string {
	h := keccak.Sum256([]byte(sig))
	return eth.Hex(h[:])
}

// Owner events (not in Events: rare, only for W2.7 alerts). EnableLltv =
// a new LLTV level anyone can now create markets with.
const (
	SigEnableLltv = "EnableLltv(uint256)"
	SigEnableIrm  = "EnableIrm(address)"
)

var (
	TopicEnableLltv = topic(SigEnableLltv)
	TopicEnableIrm  = topic(SigEnableIrm)
)
