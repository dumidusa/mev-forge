// SPDX-License-Identifier: UNLICENSED
pragma solidity 0.8.28;

// The part of Morpho Blue we use. From morpho-org/morpho-blue (main, read
// 2026-10-20): src/interfaces/IMorpho.sol (IMorphoStaticTyping: getters
// return tuples, same ABI as the struct versions) and IMorphoCallbacks.sol.
type Id is bytes32;

struct MarketParams {
    address loanToken;
    address collateralToken;
    address oracle;
    address irm;
    uint256 lltv;
}

interface IMorpho {
    function position(Id id, address user)
        external
        view
        returns (uint256 supplyShares, uint128 borrowShares, uint128 collateral);

    function market(Id id)
        external
        view
        returns (
            uint128 totalSupplyAssets,
            uint128 totalSupplyShares,
            uint128 totalBorrowAssets,
            uint128 totalBorrowShares,
            uint128 lastUpdate,
            uint128 fee
        );

    function idToMarketParams(Id id)
        external
        view
        returns (address loanToken, address collateralToken, address oracle, address irm, uint256 lltv);

    /// Exactly one of seizedAssets / repaidShares is non-zero. Collateral is sent to msg.sender BEFORE
    /// onMorphoLiquidate; repaidAssets of the loan token are pulled (transferFrom) AFTER it.
    function liquidate(
        MarketParams memory marketParams,
        address borrower,
        uint256 seizedAssets,
        uint256 repaidShares,
        bytes memory data
    ) external returns (uint256, uint256);

    /// Fee 0. Tokens sent before onMorphoFlashLoan, pulled back (transferFrom) after it.
    function flashLoan(address token, uint256 assets, bytes calldata data) external;
}

interface IMorphoLiquidateCallback {
    function onMorphoLiquidate(uint256 repaidAssets, bytes calldata data) external;
}

interface IMorphoFlashLoanCallback {
    function onMorphoFlashLoan(uint256 assets, bytes calldata data) external;
}

interface IOracle {
    function price() external view returns (uint256); // collateral price in loan token, scaled 1e36
}
