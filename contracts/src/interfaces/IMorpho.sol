// SPDX-License-Identifier: UNLICENSED
pragma solidity 0.8.28;

// The part of Morpho Blue we use. Copied from morpho-org/morpho-blue
// src/interfaces/IMorpho.sol (IMorphoStaticTyping, main, read 2026-10-20):
// the getters return tuples, same ABI as the struct versions.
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
}

interface IOracle {
    function price() external view returns (uint256); // collateral price in loan token, scaled 1e36
}
