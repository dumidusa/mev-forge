// SPDX-License-Identifier: UNLICENSED
pragma solidity 0.8.28;

import {Test} from "forge-std/Test.sol";
import {HyperArb} from "../src/HyperArb.sol";
import {IMorpho} from "../src/interfaces/IMorpho.sol";
import {MockERC20, MockMorpho} from "./mocks/Mocks.sol";
import {MockCLPoolCb, MockV2Pair} from "./mocks/HyperMocks.sol";

// Offline unit tests (no RPC) for idea F step 2. Numbers by hand (python, exact integer maths):
//   borrow 1,000 USDC (1000e6) from Morpho (fee 0)
//   CL pool A: 0.02 WHYPE per USDC (out = in · 2e16 / 1e6)         -> 20 WHYPE (20e18)
//   V2 pair B: 10,000 WHYPE / 520,000 USDC, 30 bps:
//     out = 20e18·9970·520,000e6 / (10,000e18·10,000 + 20e18·9970) = 1,034,816,575 (1,034.816575 USDC)
//   profit = 1,034,816,575 − 1,000,000,000 = 34,816,575 (34.816575 USDC)
//   reverse route (V2 first, then a CL pool paying 50 USDC per WHYPE): 1,000 USDC -> 19.136386581880509868 WHYPE
//     -> 956,819,329 USDC < 1,000e6 owed -> CannotRepay
/// A bot wallet that is a contract and tries to re-enter arb() from a token transfer hook (must hit Busy).
contract ReenteringBot {
    HyperArb public arb;
    bytes public route;
    address public token;
    bool public tried;
    bytes public reason;

    function set(HyperArb a, address t, bytes calldata r) external {
        (arb, token, route) = (a, t, r);
    }

    function start(uint256 amountIn) external returns (uint256) {
        return arb.arb(token, amountIn, 0, block.timestamp, route);
    }

    function onTransfer() external {
        if (tried) return;
        tried = true;
        try arb.arb(token, 1e6, 0, block.timestamp, route) {}
        catch (bytes memory r) {
            reason = r;
        }
    }
}

contract RejectsNative {}

contract HyperArbTest is Test {
    address constant OWNER = address(0xA11CE);
    address constant BOT = address(0xB07);
    address constant ATTACKER = address(0xBAD);

    MockERC20 usdc;
    MockERC20 whype;
    MockMorpho morpho;
    MockCLPoolCb clA; // USDC -> WHYPE at 0.02 (uniswapV3SwapCallback)
    MockCLPoolCb clHS; // the same price, HyperSwap V3 callback name
    MockCLPoolCb clBack; // WHYPE -> USDC at 50 (for the losing reverse route)
    MockV2Pair pairB;
    HyperArb arb;

    uint256 constant IN = 1000e6;
    uint256 constant PROFIT = 34_816_575;

    function setUp() public {
        usdc = new MockERC20("USDC", 6);
        whype = new MockERC20("WHYPE", 18);
        morpho = new MockMorpho();
        usdc.mint(address(morpho), 10_000_000e6); // flash-loan liquidity
        clA = new MockCLPoolCb(address(usdc), address(whype), 2e16, 1e6, false);
        clHS = new MockCLPoolCb(address(usdc), address(whype), 2e16, 1e6, true);
        clBack = new MockCLPoolCb(address(usdc), address(whype), 50e6, 1e18, false);
        whype.mint(address(clA), 1_000_000e18);
        whype.mint(address(clHS), 1_000_000e18);
        usdc.mint(address(clBack), 10_000_000e6);
        pairB = new MockV2Pair(address(usdc), address(whype));
        whype.mint(address(pairB), 10_000e18);
        usdc.mint(address(pairB), 520_000e6);
        pairB.sync();
        arb = new HyperArb(IMorpho(address(morpho)), OWNER, BOT);
    }

    // ---------------------------------------------------------------- helpers

    function hop(address pool, bool v2, address tokenOut) internal pure returns (bytes memory) {
        return abi.encodePacked(pool, uint8(v2 ? 1 : 0), tokenOut);
    }

    function clThenV2(address cl) internal view returns (bytes memory) {
        return abi.encodePacked(hop(cl, false, address(whype)), hop(address(pairB), true, address(usdc)));
    }

    function run(uint256 amountIn, uint256 minProfit, bytes memory route) internal returns (uint256) {
        vm.prank(BOT);
        return arb.arb(address(usdc), amountIn, minProfit, block.timestamp, route);
    }

    function assertEmpty() internal view {
        assertEq(usdc.balanceOf(address(arb)), 0, "USDC left");
        assertEq(whype.balanceOf(address(arb)), 0, "WHYPE left");
        assertEq(usdc.allowance(address(arb), address(morpho)), 0, "allowance left");
    }

    // ---------------------------------------------------------------- money path

    function test_arb_clThenV2_exactProfit() public {
        uint256 p = run(IN, PROFIT, clThenV2(address(clA)));
        assertEq(p, PROFIT, "hand-computed 34.816575 USDC");
        assertEq(usdc.balanceOf(OWNER), PROFIT, "profit sent to the owner in the same tx");
        assertEq(usdc.balanceOf(address(morpho)), 10_000_000e6, "Morpho got exactly its loan back (fee 0)");
        (uint112 r0, uint112 r1,) = pairB.getReserves();
        (uint256 rw, uint256 ru) = address(whype) < address(usdc) ? (uint256(r0), uint256(r1)) : (uint256(r1), uint256(r0));
        assertEq(rw, 10_020e18, "pair got the 20 WHYPE");
        assertEq(ru, 520_000e6 - 1_034_816_575, "pair paid the hand-computed output");
        assertEmpty();
    }

    function test_arb_hyperswapCallbackName() public {
        assertEq(arb.hyperswapV3SwapCallback.selector, bytes4(0xfa85398b), "selector seen in the HyperSwap V3 pool bytecode");
        assertEq(run(IN, PROFIT, clThenV2(address(clHS))), PROFIT);
        assertEmpty();
    }

    function test_arb_minProfitZero_stillPaysOwner() public {
        assertEq(run(IN, 0, clThenV2(address(clA))), PROFIT);
        assertEq(usdc.balanceOf(OWNER), PROFIT);
    }

    function test_arb_noReturnToken() public {
        usdc.setNoReturn(true); // USDT style: transfer / approve return nothing, approve needs 0 first
        assertEq(run(IN, PROFIT, clThenV2(address(clA))), PROFIT);
        assertEmpty(); // the exact approve was fully pulled: allowance back at 0, so the next approve works
        assertEq(run(IN, 0, clThenV2(address(clA))) > 0, true, "a second arb right after: approve from 0 again");
    }

    function test_arb_savedTokensAreNotProfit() public {
        usdc.mint(address(arb), 500e6); // someone sent tokens here: not profit, and still sweepable
        assertEq(run(IN, PROFIT, clThenV2(address(clA))), PROFIT, "only the difference counts");
        assertEq(usdc.balanceOf(address(arb)), 500e6);
        vm.prank(OWNER);
        arb.sweep(address(usdc), OWNER, 0);
        assertEq(usdc.balanceOf(OWNER), PROFIT + 500e6);
    }

    // ---------------------------------------------------------------- never lose money

    function test_revert_lowProfit() public {
        vm.expectRevert(abi.encodeWithSelector(HyperArb.LowProfit.selector, PROFIT, PROFIT + 1));
        run(IN, PROFIT + 1, clThenV2(address(clA)));
    }

    function test_revert_cannotRepay() public {
        bytes memory rev = abi.encodePacked(hop(address(pairB), true, address(whype)), hop(address(clBack), false, address(usdc)));
        vm.expectRevert(abi.encodeWithSelector(HyperArb.CannotRepay.selector, 956_819_329, IN));
        run(IN, 0, rev);
    }

    function test_revert_expired() public {
        vm.warp(1000);
        vm.prank(BOT);
        vm.expectRevert(HyperArb.Expired.selector);
        arb.arb(address(usdc), IN, 0, 999, clThenV2(address(clA)));
    }

    function test_revert_badRoutes() public {
        bytes memory one = hop(address(clA), false, address(whype));
        bytes memory wrongEnd = abi.encodePacked(hop(address(clA), false, address(whype)), hop(address(pairB), true, address(whype)));
        bytes memory five = abi.encodePacked(clThenV2(address(clA)), clThenV2(address(clA)), hop(address(clA), false, address(usdc)));
        bytes memory ragged = abi.encodePacked(clThenV2(address(clA)), uint8(7));
        bytes[4] memory routes = [one, wrongEnd, five, ragged];
        for (uint256 i; i < routes.length; ++i) {
            vm.prank(BOT);
            vm.expectRevert(HyperArb.BadRoute.selector);
            arb.arb(address(usdc), IN, 0, block.timestamp, routes[i]);
        }
        vm.prank(BOT);
        vm.expectRevert(HyperArb.BadRoute.selector);
        arb.arb(address(usdc), 0, 0, block.timestamp, clThenV2(address(clA)));
        // a hop into the token we already hold
        bytes memory self = abi.encodePacked(hop(address(clA), false, address(usdc)), hop(address(pairB), true, address(usdc)));
        vm.prank(BOT);
        vm.expectRevert(HyperArb.BadRoute.selector);
        arb.arb(address(usdc), IN, 0, block.timestamp, self);
    }

    // ---------------------------------------------------------------- attacks that must fail

    function test_attack_notBot() public {
        vm.prank(ATTACKER);
        vm.expectRevert(HyperArb.NotBot.selector);
        arb.arb(address(usdc), IN, 0, block.timestamp, clThenV2(address(clA)));
        vm.prank(OWNER); // the owner is not the bot either
        vm.expectRevert(HyperArb.NotBot.selector);
        arb.arb(address(usdc), IN, 0, block.timestamp, clThenV2(address(clA)));
    }

    function test_attack_fakeFlashCallback() public {
        vm.prank(ATTACKER); // not Morpho
        vm.expectRevert(HyperArb.BadCaller.selector);
        arb.onMorphoFlashLoan(IN, clThenV2(address(clA)));
        vm.prank(address(morpho)); // Morpho, but we did not start it (someone else's flash loan naming us)
        vm.expectRevert(HyperArb.BadCaller.selector);
        arb.onMorphoFlashLoan(IN, clThenV2(address(clA)));
    }

    function test_attack_fakeSwapCallbacks() public {
        usdc.mint(address(arb), 100e6); // something to steal
        vm.prank(ATTACKER);
        vm.expectRevert(HyperArb.BadCaller.selector);
        arb.uniswapV3SwapCallback(100e6, 0, "");
        vm.prank(ATTACKER);
        vm.expectRevert(HyperArb.BadCaller.selector);
        arb.hyperswapV3SwapCallback(0, 100e6, "");
        assertEq(usdc.balanceOf(address(arb)), 100e6);
    }

    function test_attack_poolAsksMore() public {
        clA.setMode(1);
        vm.expectRevert(HyperArb.PartialFill.selector);
        run(IN, 0, clThenV2(address(clA)));
    }

    function test_attack_poolCallsBackTwice() public {
        clA.setMode(2);
        vm.expectRevert(HyperArb.BadCaller.selector);
        run(IN, 0, clThenV2(address(clA)));
    }

    function test_attack_poolNeverAsks() public {
        clA.setMode(3); // gives output without asking to be paid: not a real pool
        vm.expectRevert(HyperArb.BadCaller.selector);
        run(IN, 0, clThenV2(address(clA)));
    }

    function test_revert_partialFill() public {
        clA.setMaxIn(IN / 2);
        vm.expectRevert(HyperArb.PartialFill.selector);
        run(IN, 0, clThenV2(address(clA)));
    }

    function test_owner_only() public {
        vm.prank(BOT);
        vm.expectRevert(HyperArb.NotOwner.selector);
        arb.sweep(address(usdc), BOT, 0);
    }

    function test_constructor_badSetup() public {
        vm.expectRevert(HyperArb.BadSetup.selector);
        new HyperArb(IMorpho(address(morpho)), OWNER, OWNER); // owner == bot
        vm.expectRevert(HyperArb.BadSetup.selector);
        new HyperArb(IMorpho(address(0)), OWNER, BOT);
    }

    function test_sweepNative() public {
        vm.deal(address(arb), 1 ether);
        vm.prank(OWNER);
        arb.sweep(address(0), OWNER, 0);
        assertEq(OWNER.balance, 1 ether);
    }

    // ---------------------------------------------------------------- the remaining error paths (coverage)

    function test_attack_reentryIsBusy() public {
        ReenteringBot rb = new ReenteringBot();
        HyperArb a2 = new HyperArb(IMorpho(address(morpho)), OWNER, address(rb));
        rb.set(a2, address(usdc), clThenV2(address(clA)));
        usdc.setHook(address(rb)); // every USDC transfer calls rb.onTransfer -> arb() again while the first runs
        uint256 p = rb.start(IN);
        assertEq(p, PROFIT, "the outer arb still completes");
        assertEq(rb.reason(), abi.encodeWithSelector(HyperArb.Busy.selector), "the inner call was refused: Busy");
    }

    function test_revert_amountTooBigForCL() public {
        uint256 huge = uint256(type(int256).max) + 1;
        usdc.mint(address(morpho), huge);
        vm.expectRevert(HyperArb.BadRoute.selector);
        run(huge, 0, clThenV2(address(clA)));
    }

    function test_revert_v2OutputZero() public {
        whype.mint(address(morpho), 1e18);
        // 1 wei WHYPE into the pair: 1·9970·520,000e6 / (10,000e18·10,000 + 9970) = 0 USDC -> BadRoute
        bytes memory r = abi.encodePacked(hop(address(pairB), true, address(usdc)), hop(address(clA), false, address(whype)));
        vm.prank(BOT);
        vm.expectRevert(HyperArb.BadRoute.selector);
        arb.arb(address(whype), 1, 0, block.timestamp, r);
    }

    function test_revert_notAToken() public {
        address eoa = address(0xE0A);
        bytes memory r = abi.encodePacked(hop(address(clA), false, address(whype)), hop(address(pairB), true, eoa));
        vm.prank(BOT);
        vm.expectRevert(HyperArb.TokenCall.selector); // balanceOf on an address with no code
        arb.arb(eoa, IN, 0, block.timestamp, r);
        vm.prank(OWNER);
        vm.expectRevert(HyperArb.TokenCall.selector); // transfer to/of a non-contract "token"
        arb.sweep(eoa, OWNER, 1);
    }

    function test_revert_tokenReturnsFalse() public {
        usdc.mint(address(arb), 1e6);
        usdc.setReturnFalse(true); // a token that answers false instead of reverting: our transfer must revert
        vm.prank(OWNER);
        vm.expectRevert(HyperArb.TokenCall.selector);
        arb.sweep(address(usdc), OWNER, 1e6);
    }

    function test_sweep_badTargets() public {
        vm.startPrank(OWNER);
        vm.expectRevert(HyperArb.TokenCall.selector);
        arb.sweep(address(usdc), address(0), 1);
        vm.deal(address(arb), 1 ether);
        address rej = address(new RejectsNative());
        vm.expectRevert(HyperArb.TokenCall.selector);
        arb.sweep(address(0), rej, 0);
        vm.stopPrank();
    }

    // ---------------------------------------------------------------- fuzz: profit = the V2 formula, exactly

    function testFuzz_profitMatchesFormula(uint256 amountIn) public {
        amountIn = bound(amountIn, 1e6, 200_000e6);
        uint256 mid = amountIn * 2e16 / 1e6;
        uint256 out = mid * 9970 * 520_000e6 / (10_000e18 * 10_000 + mid * 9970);
        if (out <= amountIn) {
            vm.expectRevert(abi.encodeWithSelector(HyperArb.CannotRepay.selector, out, amountIn));
            run(amountIn, 0, clThenV2(address(clA)));
            return;
        }
        assertEq(run(amountIn, 0, clThenV2(address(clA))), out - amountIn);
        assertEq(usdc.balanceOf(OWNER), out - amountIn);
        assertEmpty();
    }
}
