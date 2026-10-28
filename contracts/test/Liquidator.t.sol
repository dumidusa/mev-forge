// SPDX-License-Identifier: UNLICENSED
pragma solidity 0.8.28;

import {Test} from "forge-std/Test.sol";
import {Liquidator} from "../src/Liquidator.sol";
import {IMorpho, MarketParams} from "../src/interfaces/IMorpho.sol";
import {IAavePool} from "../src/interfaces/IExternal.sol";
import {MockERC20, MockMorpho, MockCLPool, MockAeroPool, MockAave, Hook} from "./mocks/Mocks.sol";

// Offline unit tests (no RPC). Numbers by hand:
//   seize 1 COLL (1e18) · Morpho wants 2,700 USDC back (repay ratio 2700e6 / 1e18)
//   pool pays 3,000 USDC per COLL (3000e6 / 1e18)  ->  profit = 3,000 - 2,700 = 300 USDC = 300e6
contract LiquidatorTest is Test {
    address constant OWNER = address(0xA11CE);
    address constant BOT = address(0xB07);
    address constant BORROWER = address(0xBEEF);
    address constant ATTACKER = address(0xBAD);

    MockERC20 coll;
    MockERC20 usdc;
    MockERC20 weth;
    MockMorpho morpho;
    MockAave aave;
    MockCLPool clCollUsdc; // token0 = coll, token1 = usdc
    Liquidator liq;
    MarketParams mp;

    function setUp() public {
        coll = new MockERC20("COLL", 18);
        usdc = new MockERC20("USDC", 6);
        weth = new MockERC20("WETH", 18);
        morpho = new MockMorpho();
        aave = new MockAave();
        morpho.setRepay(2700e6, 1e18);
        clCollUsdc = new MockCLPool(address(coll), address(usdc), 3000e6, 1e18);
        coll.mint(address(morpho), 1_000e18);
        usdc.mint(address(clCollUsdc), 10_000_000e6);
        usdc.mint(address(morpho), 10_000_000e6); // flash-loan liquidity
        coll.mint(address(aave), 1_000e18);
        liq = new Liquidator(IMorpho(address(morpho)), IAavePool(address(aave)), OWNER, BOT);
        vm.startPrank(OWNER);
        liq.approveSpender(address(usdc), address(morpho), type(uint256).max);
        liq.approveSpender(address(usdc), address(aave), type(uint256).max);
        vm.stopPrank();
        mp = MarketParams(address(usdc), address(coll), address(0x0AC1E), address(0x1A1), 0.86e18);
    }

    // ---------------------------------------------------------------- helpers

    // flags: bit 1 = Aerodrome V2 (the swap direction is derived from the token order on-chain)
    function hop(address pool, bool aero, address tokenOut) internal pure returns (bytes memory) {
        return abi.encodePacked(pool, uint8(aero ? 2 : 0), tokenOut);
    }

    function direct() internal view returns (bytes memory) {
        return hop(address(clCollUsdc), false, address(usdc));
    }

    // the contract must end every call holding nothing it did not hold before (§1, review 2026-10-20)
    function assertEmpty() internal view {
        assertEq(usdc.balanceOf(address(liq)), 0, "USDC left");
        assertEq(coll.balanceOf(address(liq)), 0, "COLL left");
        assertEq(weth.balanceOf(address(liq)), 0, "WETH left");
    }

    function run(uint256 seized, uint256 minProfit, bytes memory route) internal returns (uint256) {
        vm.prank(BOT);
        return liq.liquidateMorpho(mp, BORROWER, seized, 0, minProfit, block.timestamp, route);
    }

    // ---------------------------------------------------------------- W4.2 money path

    function test_morpho_directCL() public {
        uint256 p = run(1e18, 300e6, direct());
        assertEq(p, 300e6, "profit 3000 - 2700");
        assertEq(usdc.balanceOf(OWNER), 300e6, "profit sent to the owner in the same tx");
        assertEq(usdc.balanceOf(address(morpho)), 10_000_000e6 + 2700e6, "Morpho repaid");
        assertEmpty();
    }

    // review finding 1: a oneForZero CL hop (tokenIn sorts ABOVE tokenOut) must use a limit INSIDE the
    // TickMath bounds; the mock enforces MIN < limit < MAX like Uniswap/Slipstream ("SPL"). The token is
    // placed at a low address with vm.etch so the direction is forced.
    function test_morpho_oneForZeroCL_forced() public {
        address low = address(0x1000); // below every deployed mock address
        vm.etch(low, address(usdc).code);
        MockERC20 out = MockERC20(low);
        assertTrue(low < address(coll), "COLL -> low token is oneForZero");
        MockCLPool p = new MockCLPool(address(coll), low, 3000e6, 1e18);
        out.mint(address(p), 1e30);
        out.mint(address(morpho), 1e30);
        MarketParams memory m2 = mp;
        m2.loanToken = low;
        vm.prank(OWNER);
        liq.approveSpender(low, address(morpho), type(uint256).max);
        vm.prank(BOT);
        assertEq(liq.liquidateMorpho(m2, BORROWER, 1e18, 0, 300e6, block.timestamp, hop(address(p), false, low)), 300e6);
    }

    // review finding 2: collateral that was already here is NOT sold, and cannot fake a profit
    function test_morpho_sellsOnlyNewCollateral() public {
        coll.mint(address(liq), 10e18); // e.g. sent by mistake
        assertEq(run(1e18, 300e6, direct()), 300e6);
        assertEq(coll.balanceOf(address(liq)), 10e18, "old collateral untouched");
        morpho.setRepay(3100e6, 1e18); // a LOSING liquidation must still revert (old coll cannot cover it)
        vm.expectRevert(bytes("balance"));
        run(1e18, 0, direct());
    }

    // review finding 5: a pool that fills only part of the input -> revert (no collateral stays here)
    function test_revert_partialFill() public {
        clCollUsdc.setMaxIn(0.5e18);
        vm.expectRevert(Liquidator.PartialFill.selector);
        run(1e18, 0, direct());
    }

    function test_morpho_sharesMode() public {
        vm.prank(BOT); // repaidShares instead of seizedAssets: mock maps 1 share = 1 collateral unit
        assertEq(liq.liquidateMorpho(mp, BORROWER, 0, 1e18, 300e6, block.timestamp, direct()), 300e6);
    }

    // COLL -> WETH on a CL pool (token0 = WETH, so zeroForOne = false), WETH -> USDC on Aerodrome V2
    // 1 COLL = 1.2 WETH; 1 WETH = 2,500 USDC -> 3,000 USDC -> profit 300 USDC
    function test_morpho_twoHops_CL_then_AeroV2() public {
        MockCLPool p1 = new MockCLPool(address(weth), address(coll), 12, 10); // coll -> weth: x 1.2
        MockAeroPool p2 = new MockAeroPool(address(weth), address(usdc), 2500e6, 1e18);
        weth.mint(address(p1), 100e18);
        usdc.mint(address(p2), 1_000_000e6);
        p2.sync();
        bytes memory route = bytes.concat(hop(address(p1), false, address(weth)), hop(address(p2), true, address(usdc)));
        assertEq(run(1e18, 300e6, route), 300e6);
        assertEq(weth.balanceOf(address(liq)), 0, "no WETH left");
    }

    function test_morpho_usdtStyleLoanToken() public {
        usdc.setNoReturn(true);
        vm.prank(OWNER); // approve from non-zero must go through 0 first
        liq.approveSpender(address(usdc), address(morpho), type(uint256).max);
        assertEq(run(1e18, 300e6, direct()), 300e6);
        assertEq(usdc.balanceOf(OWNER), 300e6); // profit transfer works without a return value too
    }

    // ---------------------------------------------------------------- W4.4 never lose money

    function test_revert_profitBelowMin() public {
        vm.expectRevert(abi.encodeWithSelector(Liquidator.LowProfit.selector, 300e6, 300e6 + 1));
        run(1e18, 300e6 + 1, direct());
    }

    function test_revert_sellBelowRepay_noBalance() public {
        morpho.setRepay(3100e6, 1e18); // repay 3,100 > 3,000 from the sale
        vm.expectRevert(bytes("balance"));
        run(1e18, 0, direct());
    }

    // The dangerous one: old profit sits in the contract, so Morpho COULD pull the shortfall from it.
    // The before/after check must refuse to spend saved profit on a bad liquidation.
    function test_revert_sellBelowRepay_wouldEatSavedProfit() public {
        usdc.mint(address(liq), 1_000e6);
        morpho.setRepay(3100e6, 1e18);
        vm.expectRevert(abi.encodeWithSelector(Liquidator.LowProfit.selector, 0, 0));
        run(1e18, 0, direct());
        assertEq(usdc.balanceOf(address(liq)), 1_000e6, "saved profit untouched");
    }

    function test_revert_expired() public {
        vm.prank(BOT);
        vm.expectRevert(Liquidator.Expired.selector);
        liq.liquidateMorpho(mp, BORROWER, 1e18, 0, 0, block.timestamp - 1, direct());
    }

    function test_revert_healthy() public {
        morpho.setHealthy(BORROWER, true);
        vm.expectRevert(bytes("position is healthy"));
        run(1e18, 0, direct());
    }

    function test_revert_badRoutes() public {
        vm.expectRevert(Liquidator.BadRoute.selector);
        run(1e18, 0, "");
        vm.expectRevert(Liquidator.BadRoute.selector); // ends in WETH, not the loan token
        run(1e18, 0, hop(address(clCollUsdc), false, address(weth)));
        vm.expectRevert(Liquidator.BadRoute.selector); // 1 stray byte: not a whole number of hops
        run(1e18, 0, bytes.concat(hex"00", direct()));
    }

    function test_revert_feeOnTransferCollateral() public {
        coll.setFee(100); // 1%: the CL pool receives less than it asked -> "IIA"
        vm.expectRevert(bytes("IIA"));
        run(1e18, 0, direct());
    }

    // ---------------------------------------------------------------- W4.3 attacks that must fail

    function test_attack_notBot() public {
        vm.prank(ATTACKER);
        vm.expectRevert(Liquidator.NotBot.selector);
        liq.liquidateMorpho(mp, BORROWER, 1e18, 0, 0, block.timestamp, direct());
        vm.prank(OWNER); // the owner is not the bot either
        vm.expectRevert(Liquidator.NotBot.selector);
        liq.liquidateAave(address(coll), address(usdc), BORROWER, 1, 0, block.timestamp, direct());
    }

    function test_attack_fakeMorphoCallbacks() public {
        bytes memory data = abi.encode(address(coll), direct());
        vm.prank(ATTACKER);
        vm.expectRevert(Liquidator.BadCaller.selector);
        liq.onMorphoLiquidate(1, data);
        // even the REAL Morpho address cannot call us when we did not start it
        vm.prank(address(morpho));
        vm.expectRevert(Liquidator.BadCaller.selector);
        liq.onMorphoLiquidate(1, data);
        vm.prank(address(morpho));
        vm.expectRevert(Liquidator.BadCaller.selector);
        liq.onMorphoFlashLoan(1, abi.encode(address(coll), address(usdc), BORROWER, direct()));
    }

    function test_attack_fakeSwapCallback() public {
        usdc.mint(address(liq), 1_000e6); // something to steal
        vm.prank(ATTACKER);
        vm.expectRevert(Liquidator.BadCaller.selector);
        liq.uniswapV3SwapCallback(1_000e6, 0, "");
        vm.prank(address(clCollUsdc)); // a real pool, but we are not swapping with it now
        vm.expectRevert(Liquidator.BadCaller.selector);
        liq.uniswapV3SwapCallback(1_000e6, 0, "");
        assertEq(usdc.balanceOf(address(liq)), 1_000e6);
    }

    function test_attack_poolCallsBackTwice() public {
        clCollUsdc.setMode(2);
        vm.expectRevert(Liquidator.BadCaller.selector);
        run(1e18, 0, direct());
    }

    // review finding 3: a pool (fake, or a bad route) can never be paid more than we offered
    function test_attack_poolAsksMoreThanItGot() public {
        clCollUsdc.setMode(1); // asks amountIn + 1
        vm.expectRevert(Liquidator.PartialFill.selector);
        run(1e18, 0, direct());
    }

    function test_revert_poolNeverAsksToBePaid() public {
        clCollUsdc.setMode(3);
        vm.expectRevert(Liquidator.BadCaller.selector);
        run(1e18, 0, direct());
    }

    function test_attack_reentry() public {
        ReenterBot rb = new ReenterBot();
        Liquidator l2 = new Liquidator(IMorpho(address(morpho)), IAavePool(address(aave)), OWNER, address(rb));
        vm.prank(OWNER);
        l2.approveSpender(address(usdc), address(morpho), type(uint256).max);
        rb.arm(l2, mp, direct());
        coll.setHook(address(rb)); // the collateral token calls the bot back mid-liquidation
        vm.expectRevert(Liquidator.Busy.selector);
        rb.go();
    }

    function test_attack_ownerFunctions() public {
        vm.startPrank(BOT);
        vm.expectRevert(Liquidator.NotOwner.selector);
        liq.sweep(address(usdc), BOT, 0);
        vm.expectRevert(Liquidator.NotOwner.selector);
        liq.approveSpender(address(usdc), address(morpho), 1);
        vm.stopPrank();
        vm.prank(OWNER); // owner can only approve the two protocol contracts
        vm.expectRevert(Liquidator.BadSpender.selector);
        liq.approveSpender(address(usdc), ATTACKER, 1);
    }

    // W5.1b lanes: the owner adds extra bot wallets; they can liquidate, and nothing else
    function test_extraBots() public {
        address lane2 = address(0xB08);
        vm.prank(lane2);
        vm.expectRevert(Liquidator.NotBot.selector);
        liq.liquidateMorpho(mp, BORROWER, 1e18, 0, 300e6, block.timestamp, direct());

        vm.prank(BOT); // a bot cannot add bots
        vm.expectRevert(Liquidator.NotOwner.selector);
        liq.setBot(lane2, true);
        vm.startPrank(OWNER);
        vm.expectRevert(Liquidator.BadBot.selector);
        liq.setBot(OWNER, true);
        vm.expectRevert(Liquidator.BadBot.selector);
        liq.setBot(address(0), true);
        vm.expectRevert(Liquidator.BadBot.selector);
        liq.setBot(BOT, false); // the main BOT is immutable
        liq.setBot(lane2, true);
        liq.setBot(lane2, true); // no-op, not counted twice
        vm.stopPrank();
        assertTrue(liq.isBot(lane2));
        assertEq(liq.extraBots(), 1);

        vm.prank(lane2);
        uint256 p = liq.liquidateMorpho(mp, BORROWER, 1e18, 0, 300e6, block.timestamp, direct());
        assertEq(p, 300e6, "an extra bot liquidates like BOT");
        assertEq(usdc.balanceOf(OWNER), 300e6, "profit still goes to the owner");
        assertEmpty();
        vm.prank(lane2); // an extra bot has no owner rights
        vm.expectRevert(Liquidator.NotOwner.selector);
        liq.sweep(address(usdc), lane2, 0);

        vm.prank(OWNER);
        liq.setBot(lane2, false);
        assertEq(liq.extraBots(), 0);
        vm.prank(lane2);
        vm.expectRevert(Liquidator.NotBot.selector);
        liq.liquidateMorpho(mp, BORROWER, 1e18, 0, 0, block.timestamp, direct());
    }

    function test_extraBotsCap() public {
        vm.startPrank(OWNER);
        for (uint160 i = 1; i <= 16; ++i) {
            liq.setBot(address(0x1000 + i), true);
        }
        vm.expectRevert(Liquidator.BadBot.selector);
        liq.setBot(address(0x2000), true);
        vm.stopPrank();
    }

    function test_constructor_ownerIsNotBot() public {
        vm.expectRevert(bytes("keys"));
        new Liquidator(IMorpho(address(morpho)), IAavePool(address(aave)), OWNER, OWNER);
    }

    function test_revert_edgeInputs() public {
        vm.expectRevert(Liquidator.BadRoute.selector); // shorter than one hop
        run(1e18, 0, abi.encodePacked(address(usdc)));
        vm.prank(BOT); // Aave route must end in the debt token
        vm.expectRevert(Liquidator.BadRoute.selector);
        liq.liquidateAave(address(coll), address(usdc), BORROWER, 1, 0, block.timestamp, hop(address(clCollUsdc), false, address(coll)));
        // "loan token" that is not a contract: balanceOf returns nothing -> TokenCall, not a silent 0
        address eoa = address(0xE0A);
        MarketParams memory bad = mp;
        bad.loanToken = eoa;
        vm.prank(BOT);
        vm.expectRevert(Liquidator.TokenCall.selector);
        liq.liquidateMorpho(bad, BORROWER, 1e18, 0, 0, block.timestamp, hop(address(clCollUsdc), false, eoa));
    }

    // a balance above int256 max cannot be passed to a CL pool as amountSpecified
    function test_revert_amountTooBigForCLPool() public {
        uint256 huge = uint256(type(int256).max) + 1;
        coll.mint(address(morpho), huge);
        morpho.setRepay(1, 2 ** 200);
        vm.expectRevert(Liquidator.BadRoute.selector);
        run(huge, 0, direct());
    }

    function test_revert_sweepEthToRejecter() public {
        vm.deal(address(liq), 1 ether);
        vm.prank(OWNER);
        vm.expectRevert(Liquidator.TokenCall.selector);
        liq.sweep(address(0), address(this), 0); // this test contract has no receive()
        vm.prank(OWNER);
        vm.expectRevert(Liquidator.TokenCall.selector); // never burn to address 0
        liq.sweep(address(usdc), address(0), 0);
        usdc.mint(address(liq), 1e6);
        usdc.setReturnFalse(true); // "false" without a revert must not count as paid
        vm.prank(OWNER);
        vm.expectRevert(Liquidator.TokenCall.selector);
        liq.sweep(address(usdc), OWNER, 0);
    }

    // ---------------------------------------------------------------- owner sweep

    function test_sweep() public {
        usdc.mint(address(liq), 77e6); // sent here by mistake
        vm.deal(address(liq), 1 ether);
        vm.startPrank(OWNER);
        liq.sweep(address(usdc), OWNER, 0); // 0 = all
        liq.sweep(address(0), OWNER, 0);
        vm.stopPrank();
        assertEq(usdc.balanceOf(OWNER), 77e6);
        assertEq(OWNER.balance, 1 ether);
        assertEmpty();
    }

    // ---------------------------------------------------------------- W4.5 Aave via Morpho flash loan

    // flash 2,700 USDC · Aave takes it all and gives 1 COLL (1e18 per 2700e6) · sell for 3,000 -> profit 300
    function test_aave_full() public {
        aave.set(type(uint256).max, 1e18, 2700e6);
        vm.prank(BOT);
        uint256 p = liq.liquidateAave(address(coll), address(usdc), BORROWER, 2700e6, 300e6, block.timestamp, direct());
        assertEq(p, 300e6);
        assertEq(usdc.balanceOf(address(morpho)), 10_000_000e6, "flash loan returned");
        assertEq(usdc.balanceOf(OWNER), 300e6);
        assertEmpty();
    }

    // close factor: Aave covers only 1,350 -> 0.5 COLL -> 1,500 USDC; unused 1,350 stays; profit 150
    function test_aave_closeFactorCapsCover() public {
        aave.set(1350e6, 1e18, 2700e6);
        vm.prank(BOT);
        assertEq(liq.liquidateAave(address(coll), address(usdc), BORROWER, 2700e6, 150e6, block.timestamp, direct()), 150e6);
    }

    function test_aave_revert_lowProfit() public {
        aave.set(type(uint256).max, 1e18, 2700e6);
        vm.prank(BOT);
        vm.expectRevert(abi.encodeWithSelector(Liquidator.LowProfit.selector, 300e6, 301e6));
        liq.liquidateAave(address(coll), address(usdc), BORROWER, 2700e6, 301e6, block.timestamp, direct());
    }

    // ---------------------------------------------------------------- fuzz (W4.4)

    // Any size and any sale price: profit is EXACTLY sale - repay when >= minProfit, else the call reverts
    // and nothing moves. Collateral never stays in the contract.
    function testFuzz_profitExact(uint96 seized, uint32 priceUsd, uint32 repayUsd, uint64 minProfit) public {
        seized = uint96(bound(seized, 1e9, 1_000e18));
        priceUsd = uint32(bound(priceUsd, 1, 100_000));
        repayUsd = uint32(bound(repayUsd, 1, 100_000));
        MockCLPool pool = new MockCLPool(address(coll), address(usdc), uint256(priceUsd) * 1e6, 1e18);
        usdc.mint(address(pool), 1e30);
        morpho.setRepay(uint256(repayUsd) * 1e6, 1e18);
        uint256 out = uint256(seized) * priceUsd * 1e6 / 1e18;
        uint256 repaid = (uint256(seized) * repayUsd * 1e6 + 1e18 - 1) / 1e18;
        bytes memory route = hop(address(pool), false, address(usdc));
        vm.prank(BOT);
        if (out >= repaid && out - repaid >= minProfit) {
            uint256 p = liq.liquidateMorpho(mp, BORROWER, seized, 0, minProfit, block.timestamp, route);
            assertEq(p, out - repaid);
            assertEq(usdc.balanceOf(OWNER), out - repaid);
        } else {
            vm.expectRevert();
            liq.liquidateMorpho(mp, BORROWER, seized, 0, minProfit, block.timestamp, route);
            assertEq(usdc.balanceOf(OWNER), 0);
        }
        assertEmpty();
    }
}

/// A bot wallet that is a contract, so the collateral token's transfer hook can re-enter as BOT.
contract ReenterBot is Hook {
    Liquidator l;
    MarketParams mp;
    bytes route;

    function arm(Liquidator l_, MarketParams memory mp_, bytes memory r) external {
        (l, mp, route) = (l_, mp_, r);
    }

    function go() external {
        l.liquidateMorpho(mp, address(0xBEEF), 1e18, 0, 0, block.timestamp, route);
    }

    function onTransfer() external {
        l.liquidateMorpho(mp, address(0xBEEF), 1e18, 0, 0, block.timestamp, route);
    }
}
