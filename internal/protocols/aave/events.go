// Package aave holds the Aave V3 ABI pieces the liquidation bot needs.
//
// Event signatures copied from aave-dao/aave-v3-origin
// src/contracts/interfaces/IPool.sol (main branch, read 2026-10-17).
// DataTypes.InterestRateMode is an enum, so it is uint8 in the ABI.
package aave

import (
	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/dumidu/mev-sim/internal/keccak"
)

// Pool events that change a user's position or a reserve's indexes.
const (
	SigSupply                          = "Supply(address,address,address,uint256,uint16)"
	SigWithdraw                        = "Withdraw(address,address,address,uint256)"
	SigBorrow                          = "Borrow(address,address,address,uint256,uint8,uint256,uint16)"
	SigRepay                           = "Repay(address,address,address,uint256,bool)"
	SigLiquidationCall                 = "LiquidationCall(address,address,address,uint256,uint256,address,bool)"
	SigReserveDataUpdated              = "ReserveDataUpdated(address,uint256,uint256,uint256,uint256,uint256)"
	SigReserveUsedAsCollateralEnabled  = "ReserveUsedAsCollateralEnabled(address,address)"
	SigReserveUsedAsCollateralDisabled = "ReserveUsedAsCollateralDisabled(address,address)"
	SigUserEModeSet                    = "UserEModeSet(address,uint8)"
)

// Other logs the position tracker reads (not in Events, so `doctor` does
// not expect them every day). DeficitCreated is from aave-v3-origin v3.3+
// IPool.sol; Transfer is emitted by aTokens / variable debt tokens on every
// mint, burn and transfer (ScaledBalanceTokenBase.sol, AToken.sol);
// Upgraded is the proxy event (OpenZeppelin BaseUpgradeabilityProxy).
const (
	SigDeficitCreated = "DeficitCreated(address,address,uint256)"
	SigTransfer       = "Transfer(address,address,uint256)"
	SigUpgraded       = "Upgraded(address)"
)

// View functions used to cross-check config addresses on chain.
const (
	SigGetPool        = "getPool()"        // PoolAddressesProvider
	SigGetPriceOracle = "getPriceOracle()" // PoolAddressesProvider
)

var (
	TopicSupply                          = topic(SigSupply)
	TopicWithdraw                        = topic(SigWithdraw)
	TopicBorrow                          = topic(SigBorrow)
	TopicRepay                           = topic(SigRepay)
	TopicLiquidationCall                 = topic(SigLiquidationCall)
	TopicReserveDataUpdated              = topic(SigReserveDataUpdated)
	TopicReserveUsedAsCollateralEnabled  = topic(SigReserveUsedAsCollateralEnabled)
	TopicReserveUsedAsCollateralDisabled = topic(SigReserveUsedAsCollateralDisabled)
	TopicUserEModeSet                    = topic(SigUserEModeSet)
	TopicDeficitCreated                  = topic(SigDeficitCreated)
	TopicTransfer                        = topic(SigTransfer)
	TopicUpgraded                        = topic(SigUpgraded)

	SelectorGetPool        = selector(SigGetPool)
	SelectorGetPriceOracle = selector(SigGetPriceOracle)
)

// Events lists every tracked Pool event: name -> topic0.
var Events = map[string]string{
	"Supply":                          TopicSupply,
	"Withdraw":                        TopicWithdraw,
	"Borrow":                          TopicBorrow,
	"Repay":                           TopicRepay,
	"LiquidationCall":                 TopicLiquidationCall,
	"ReserveDataUpdated":              TopicReserveDataUpdated,
	"ReserveUsedAsCollateralEnabled":  TopicReserveUsedAsCollateralEnabled,
	"ReserveUsedAsCollateralDisabled": TopicReserveUsedAsCollateralDisabled,
	"UserEModeSet":                    TopicUserEModeSet,
}

func topic(sig string) string {
	h := keccak.Sum256([]byte(sig))
	return eth.Hex(h[:])
}

func selector(sig string) []byte {
	h := keccak.Sum256([]byte(sig))
	return h[:4]
}
