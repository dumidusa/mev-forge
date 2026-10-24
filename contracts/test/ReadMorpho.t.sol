// SPDX-License-Identifier: UNLICENSED
pragma solidity 0.8.28;

import {Test, console} from "forge-std/Test.sol";
import {IMorpho, IOracle, Id, MarketParams} from "../src/interfaces/IMorpho.sol";

// W4.1: fork Base at a fixed block and read one Morpho market two ways:
//   1. the normal getters (what a contract sees)
//   2. raw storage slots (what our validity-tx predicates watch, internal/validity)
// Both must agree, else our slot formulas are wrong.
// Slots: morpho-org/morpho-blue src/libraries/periphery/MorphoStorageLib.sol (MARKET_SLOT = 3,
// ID_TO_MARKET_PARAMS_SLOT = 8, POSITION_SLOT = 2), read 2026-10-20.
contract ReadMorphoTest is Test {
    IMorpho constant MORPHO = IMorpho(0xBBBBBbbBBb9cC5e90e3b3Af64bdAF62C37EEFFCb); // config/base.json
    address constant USDC = 0x833589fCD6eDb6E08f4c7C32D4f71b54bdA02913; // config/base.json
    // cbXRP/USDC: the biggest market of study 04 (R2 report, results/08-market-checks)
    Id constant CBXRP_USDC = Id.wrap(0xd4a903dc6d949519060c7707f9604fdc9772c046e05c2e3a8fce0bd7196e4109);
    uint256 constant FORK_BLOCK = 52_859_966; // the validity-check run of 2026-10-20

    function setUp() public {
        if (bytes(vm.envOr("ALCHEMY_KEY", string(""))).length == 0) {
            vm.skip(true); // fork tests need the key (env only); offline tests still run
            return;
        }
        vm.createSelectFork("base", FORK_BLOCK);
    }

    function test_marketParams() public view {
        (address loan, address coll, address oracle, address irm, uint256 lltv) = MORPHO.idToMarketParams(CBXRP_USDC);
        assertEq(loan, USDC, "loan token");
        assertEq(lltv, 0.625e18, "LLTV 62.5% (R2 report)");
        // a market id IS the hash of its params (Morpho MarketParamsLib.id)
        MarketParams memory p = MarketParams(loan, coll, oracle, irm, lltv);
        assertEq(Id.unwrap(CBXRP_USDC), keccak256(abi.encode(p)), "id = keccak(params)");
        console.log("collateral", coll);
        console.log("oracle    ", oracle);
        console.log("irm       ", irm);
        console.log("oracle price (1e36 scale)", IOracle(oracle).price());
    }

    function test_marketSlotsMatchGetters() public view {
        (uint128 supplyA, uint128 supplyS, uint128 borrowA, uint128 borrowS, uint128 lastUpdate, uint128 fee) =
            MORPHO.market(CBXRP_USDC);
        uint256 base = uint256(keccak256(abi.encode(CBXRP_USDC, uint256(3))));
        // two uint128 in one 32-byte slot: first field = low 128 bits, second = high 128 bits
        bytes32 s0 = vm.load(address(MORPHO), bytes32(base));
        bytes32 s1 = vm.load(address(MORPHO), bytes32(base + 1));
        bytes32 s2 = vm.load(address(MORPHO), bytes32(base + 2));
        assertEq(uint128(uint256(s0)), supplyA, "totalSupplyAssets");
        assertEq(uint128(uint256(s0) >> 128), supplyS, "totalSupplyShares");
        assertEq(uint128(uint256(s1)), borrowA, "totalBorrowAssets");
        assertEq(uint128(uint256(s1) >> 128), borrowS, "totalBorrowShares");
        assertEq(uint128(uint256(s2)), lastUpdate, "lastUpdate");
        assertEq(uint128(uint256(s2) >> 128), fee, "fee");
        assertGt(borrowA, 0, "market has debt");
        console.log("total borrow (USDC, 6 dec)", borrowA);
        console.log("utilization (bps)", uint256(borrowA) * 10_000 / supplyA);
    }

    function test_paramsSlotMatchesGetter() public view {
        (address loan,,,, uint256 lltv) = MORPHO.idToMarketParams(CBXRP_USDC);
        uint256 base = uint256(keccak256(abi.encode(CBXRP_USDC, uint256(8))));
        assertEq(address(uint160(uint256(vm.load(address(MORPHO), bytes32(base))))), loan, "loanToken slot");
        assertEq(uint256(vm.load(address(MORPHO), bytes32(base + 4))), lltv, "lltv slot");
    }

    // The validity-tx predicate slot (internal/validity MorphoPositionSlot): borrowShares low 128, collateral high 128.
    // Fuzzed users: for any address the slot must equal position() (0 for most; the formula is what is tested).
    function testFuzz_positionSlot(address user) public view {
        (, uint128 borrowShares, uint128 collateral) = MORPHO.position(CBXRP_USDC, user);
        bytes32 slot = bytes32(uint256(keccak256(abi.encode(user, keccak256(abi.encode(CBXRP_USDC, uint256(2)))))) + 1);
        uint256 w = uint256(vm.load(address(MORPHO), slot));
        assertEq(uint128(w), borrowShares, "borrowShares");
        assertEq(uint128(w >> 128), collateral, "collateral");
    }
}
