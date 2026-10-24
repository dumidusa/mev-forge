package aave

// Governance / risk events that change liquidation rules (W2.7 alerts).
// Signatures copied from aave-dao/aave-v3-origin src/contracts/interfaces/
// IPoolConfigurator.sol and IAaveOracle.sol (main, read 2026-10-20);
// topics pinned in rules_test.go (pycryptodome).
const (
	SigAssetSourceUpdated             = "AssetSourceUpdated(address,address)" // AaveOracle: new price source for an asset
	SigCollateralConfigurationChanged = "CollateralConfigurationChanged(address,uint256,uint256,uint256)"
	SigLiquidationProtocolFeeChanged  = "LiquidationProtocolFeeChanged(address,uint256,uint256)"
	SigReserveFrozen                  = "ReserveFrozen(address,bool)"
	SigReservePaused                  = "ReservePaused(address,bool)"
	SigLiquidationGracePeriodChanged  = "LiquidationGracePeriodChanged(address,uint40)"
	SigAssetCollateralInEModeChanged  = "AssetCollateralInEModeChanged(address,uint8,bool)"
	SigEModeCategoryAdded             = "EModeCategoryAdded(uint8,uint256,uint256,uint256,address,string)"
)

// RuleEvents: topic0 -> name, for the configurator and the oracle.
var RuleEvents = map[string]string{}

var (
	TopicAssetSourceUpdated    = topic(SigAssetSourceUpdated)
	TopicCollateralConfigChg   = topic(SigCollateralConfigurationChanged)
	TopicLiqProtocolFeeChanged = topic(SigLiquidationProtocolFeeChanged)
	TopicEModeCollateralChg    = topic(SigAssetCollateralInEModeChanged)
	TopicEModeCategoryAdded    = topic(SigEModeCategoryAdded)
)

func init() {
	for name, sig := range map[string]string{
		"AssetSourceUpdated": SigAssetSourceUpdated, "CollateralConfigurationChanged": SigCollateralConfigurationChanged,
		"LiquidationProtocolFeeChanged": SigLiquidationProtocolFeeChanged, "ReserveFrozen": SigReserveFrozen,
		"ReservePaused": SigReservePaused, "LiquidationGracePeriodChanged": SigLiquidationGracePeriodChanged,
		"AssetCollateralInEModeChanged": SigAssetCollateralInEModeChanged, "EModeCategoryAdded": SigEModeCategoryAdded,
	} {
		RuleEvents[topic(sig)] = name
	}
}
