// SPDX-License-Identifier: UNLICENSED
pragma solidity 0.8.28;

import {Test} from "forge-std/Test.sol";
import {Liquidator} from "../src/Liquidator.sol";
import {IMorpho, MarketParams} from "../src/interfaces/IMorpho.sol";
import {IAavePool} from "../src/interfaces/IExternal.sol";
import {MockERC20, MockMorpho, MockCLPool, MockAave} from "./mocks/Mocks.sol";

// W5.1e batch liquidation, offline (no RPC). Same hand numbers as Liquidator.t.sol, per borrower:
//   seize 1 COLL · Morpho wants 2,700 USDC back · the pool pays 3,000 USDC per COLL -> +300 USDC
//   3 borrowers: flash 8,101 USDC (8,100 + 1 buffer) · sell 3 COLL once = 9,000 · profit 900 USDC
contract LiquidatorBatchTest is Test {
    address constant OWNER = address(0xA11CE);
    address constant BOT = address(0xB07);
    address constant ATTACKER = address(0xBAD);

    MockERC20 coll;
    MockERC20 usdc;
    MockMorpho morpho;
    MockCLPool pool;
    Liquidator liq;
    MarketParams mp;

    function setUp() public {
        coll = new MockERC20("COLL", 18);
        usdc = new MockERC20("USDC", 6);
        morpho = new MockMorpho();
        morpho.setRepay(2700e6, 1e18);
        pool = new MockCLPool(address(coll), address(usdc), 3000e6, 1e18);
        coll.mint(address(morpho), 1_000e18);
        usdc.mint(address(pool), 10_000_000e6);
        usdc.mint(address(morpho), 10_000_000e6); // flash-loan liquidity
        liq = new Liquidator(IMorpho(address(morpho)), IAavePool(address(new MockAave())), OWNER, BOT);
        vm.prank(OWNER);
        liq.approveSpender(address(usdc), address(morpho), type(uint256).max);
        mp = MarketParams(address(usdc), address(coll), address(0x0AC1E), address(0x1A1), 0.86e18);
    }

    function route() internal view returns (bytes memory) {
        return abi.encodePacked(address(pool), uint8(0), address(usdc));
    }

    function borrowers(uint256 n) internal pure returns (Liquidator.MorphoLiq[] memory l) {
        l = new Liquidator.MorphoLiq[](n);
        for (uint256 i; i < n; ++i) {
            l[i] = Liquidator.MorphoLiq(address(uint160(0xB000 + i)), 1e18, 0);
        }
    }

    function run(Liquidator.MorphoLiq[] memory l, uint256 flash, uint256 minProfit) internal returns (uint256, uint256) {
        vm.prank(BOT);
        return liq.liquidateMorphoBatch(mp, l, flash, minProfit, block.timestamp, route());
    }

    function assertEmpty() internal view {
        assertEq(usdc.balanceOf(address(liq)), 0, "USDC left");
        assertEq(coll.balanceOf(address(liq)), 0, "COLL left");
    }

    function test_batch_three() public {
        (uint256 p, uint256 done) = run(borrowers(3), 8101e6, 900e6);
        assertEq(done, 3);
        assertEq(p, 900e6, "9,000 sold - 8,100 repaid; the 1 USDC buffer goes back to Morpho");
        assertEq(usdc.balanceOf(OWNER), 900e6, "profit to the owner in the same tx");
        assertEq(usdc.balanceOf(address(morpho)), 10_000_000e6 + 8100e6, "Morpho: flash back + 3 repays");
        assertEmpty();
    }

    // a rival took borrower #2 first (here: healthy -> Morpho reverts): skipped, the other two still go through
    function test_batch_skipsOneTaken() public {
        Liquidator.MorphoLiq[] memory l = borrowers(3);
        morpho.setHealthy(l[1].borrower, true);
        (uint256 p, uint256 done) = run(l, 8101e6, 600e6);
        assertEq(done, 2);
        assertEq(p, 600e6);
        assertEmpty();
    }

    function test_batch_sharesMode() public {
        Liquidator.MorphoLiq[] memory l = borrowers(2);
        (l[0].seizedAssets, l[0].repaidShares) = (0, 1e18); // full repay-all style for one of them
        (uint256 p, uint256 done) = run(l, 5401e6, 600e6);
        assertEq(done, 2);
        assertEq(p, 600e6);
    }

    // flash covers only 2 repays: the 3rd liquidation cannot pay -> skipped (never a partial mess)
    function test_batch_flashTooSmall() public {
        (uint256 p, uint256 done) = run(borrowers(3), 5400e6, 0);
        assertEq(done, 2);
        assertEq(p, 600e6);
        assertEmpty();
    }

    function test_revert_batch_nothingLiquidated() public {
        Liquidator.MorphoLiq[] memory l = borrowers(2);
        morpho.setHealthy(l[0].borrower, true);
        morpho.setHealthy(l[1].borrower, true);
        vm.expectRevert(Liquidator.NothingLiquidated.selector);
        run(l, 5401e6, 0);
    }

    function test_revert_batch_lowProfit() public {
        vm.expectRevert(abi.encodeWithSelector(Liquidator.LowProfit.selector, 900e6, 900e6 + 1));
        run(borrowers(3), 8101e6, 900e6 + 1);
    }

    function test_revert_batch_bounds() public {
        vm.expectRevert(Liquidator.BadBatch.selector);
        run(borrowers(0), 1e6, 0);
        vm.expectRevert(Liquidator.BadBatch.selector);
        run(borrowers(33), 1e6, 0); // MAX_BATCH = 32
        vm.expectRevert(Liquidator.BadBatch.selector);
        run(borrowers(1), 0, 0); // Morpho refuses a 0 flash loan anyway: fail early and clearly
    }

    function test_revert_batch_onlyBot_deadline_route() public {
        vm.prank(ATTACKER);
        vm.expectRevert(Liquidator.NotBot.selector);
        liq.liquidateMorphoBatch(mp, borrowers(1), 2701e6, 0, block.timestamp, route());
        vm.prank(BOT);
        vm.expectRevert(Liquidator.Expired.selector);
        liq.liquidateMorphoBatch(mp, borrowers(1), 2701e6, 0, block.timestamp - 1, route());
        vm.prank(BOT); // a route that does not end in the loan token
        vm.expectRevert(Liquidator.BadRoute.selector);
        liq.liquidateMorphoBatch(mp, borrowers(1), 2701e6, 0, block.timestamp,
            abi.encodePacked(address(pool), uint8(0), address(coll)));
    }

    // the flash callback is an entry point: only Morpho, only while OUR batch / Aave call runs
    function test_revert_flashCallback_guard() public {
        vm.prank(ATTACKER);
        vm.expectRevert(Liquidator.BadCaller.selector);
        liq.onMorphoFlashLoan(1, "");
        vm.prank(address(morpho)); // Morpho itself, but no call of ours is running
        vm.expectRevert(Liquidator.BadCaller.selector);
        liq.onMorphoFlashLoan(1, "");
    }

    // gas: one batch of 10 vs the same work as 10 single liquidations (mock gas, the RATIO is the point;
    // real Morpho + pools: results/31-teardown winners 278-474k / liq batched vs ~600k+ single)
    function test_batch_gas_vs_single() public {
        uint256 g0 = gasleft();
        run(borrowers(10), 27_001e6, 3000e6);
        uint256 batchGas = g0 - gasleft();
        uint256 singleGas;
        for (uint256 i; i < 10; ++i) {
            vm.prank(BOT);
            g0 = gasleft();
            liq.liquidateMorpho(mp, address(uint160(0xC000 + i)), 1e18, 0, 300e6, block.timestamp, route());
            singleGas += g0 - gasleft();
        }
        emit log_named_uint("batch of 10, gas", batchGas);
        emit log_named_uint("10 singles, gas", singleGas);
        assertLt(batchGas, singleGas, "a batch must use less gas than the same liquidations one by one");
    }
}
