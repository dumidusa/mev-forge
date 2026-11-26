// SPDX-License-Identifier: UNLICENSED
pragma solidity 0.8.28;

import {Test} from "forge-std/Test.sol";
import {EthBackrun} from "../src/EthBackrun.sol";
import {IMorpho} from "../src/interfaces/IMorpho.sol";
import {IWETH9} from "../src/interfaces/IExternal.sol";
import {MockERC20, MockMorpho} from "./mocks/Mocks.sol";
import {MockCLPoolCb, MockV2Pair, MockWETH} from "./mocks/HyperMocks.sol";

// Offline unit tests (no RPC) for track #3 step 2. Numbers by hand (python, exact integer maths):
//   borrow 10 WETH (10e18) from Morpho (fee 0)
//   V3 pool A: 3,000 USDC per WETH (out = in · 3000e6 / 1e18)                 -> 30,000 USDC (30000e6)
//   V2 pair B: 3,000,000 USDC / 1,020 WETH (WETH cheap there), 997/1000:
//     out = 30000e6·997·1020e18 / (3,000,000e6·1000 + 30000e6·997) = 10,069,011,950,850,025,248 wei
//   profit = 69,011,950,850,025,248 wei (0.069011950850025248 WETH)
//   bid 0.05 WETH -> coinbase gets 0.05 ETH, owner 19,011,950,850,025,248 wei WETH
//   reverse route (B first, then a V3 pool paying 2,900 USDC per WETH... sells low) -> CannotRepay

/// A bot wallet that is a contract and tries to re-enter backrun() from a token transfer hook (must hit Busy).
contract ReenteringBotEth {
    EthBackrun public arb;
    bytes public route;
    address public token;
    bool public tried;
    bytes public reason;

    function set(EthBackrun a, address t, bytes calldata r) external {
        (arb, token, route) = (a, t, r);
    }

    function start(uint256 amountIn) external returns (uint256) {
        return arb.backrun(token, amountIn, 0, 0, block.number, route);
    }

    function onTransfer() external {
        if (tried) return;
        tried = true;
        try arb.backrun(token, 1e18, 0, 0, block.number, route) {}
        catch (bytes memory r) {
            reason = r;
        }
    }
}

contract RejectsEth {
    receive() external payable {
        revert("no");
    }
}

contract EthBackrunTest is Test {
    address constant OWNER = address(0xA11CE);
    address constant BOT = address(0xB07);
    address constant ATTACKER = address(0xBAD);
    address constant BUILDER = address(0xB111D);

    MockWETH weth;
    MockERC20 usdc;
    MockMorpho morpho;
    MockCLPoolCb poolA; // WETH -> USDC at 3,000
    MockCLPoolCb poolLow; // WETH -> USDC at 2,900 (reverse route)
    MockV2Pair pairB;
    EthBackrun arb;

    uint256 constant IN = 10e18;
    uint256 constant PROFIT = 69_011_950_850_025_248;
    uint256 constant BID = 0.05e18;

    function setUp() public {
        weth = new MockWETH();
        usdc = new MockERC20("USDC", 6);
        morpho = new MockMorpho();
        weth.mint(address(morpho), 100_000e18);
        vm.deal(address(weth), 100_000e18); // backs every minted WETH so withdraw() can pay
        // MockCLPoolCb: out = in * num / den in BOTH directions; we only use WETH -> USDC on them
        poolA = _cl(3000e6, 1e18);
        poolLow = _cl(2900e6, 1e18);
        pairB = new MockV2Pair(address(usdc), address(weth));
        usdc.mint(address(pairB), 3_000_000e6);
        weth.mint(address(pairB), 1_020e18);
        pairB.sync();
        arb = new EthBackrun(IMorpho(address(morpho)), IWETH9(address(weth)), OWNER, BOT);
        vm.coinbase(BUILDER);
        vm.roll(1000);
    }

    function _cl(uint256 n, uint256 d) internal returns (MockCLPoolCb p) {
        p = new MockCLPoolCb(address(weth), address(usdc), n, d, false);
        usdc.mint(address(p), 100_000_000e6);
        weth.mint(address(p), 100_000e18);
    }

    function _hop(address pool, bool v2, address out) internal pure returns (bytes memory) {
        return abi.encodePacked(pool, uint8(v2 ? 1 : 0), out);
    }

    function _route() internal view returns (bytes memory) {
        return bytes.concat(_hop(address(poolA), false, address(usdc)), _hop(address(pairB), true, address(weth)));
    }

    function _run(uint256 minProfit, uint256 bid) internal returns (uint256) {
        vm.prank(BOT);
        return arb.backrun(address(weth), IN, minProfit, bid, block.number, _route());
    }

    // ---- happy paths (hand-computed numbers above)

    function test_backrun_paysBidToCoinbase_restToOwner() public {
        uint256 kept = _run(0.01e18, BID);
        assertEq(kept, PROFIT - BID, "kept");
        assertEq(weth.balanceOf(OWNER), 19_011_950_850_025_248, "owner WETH");
        assertEq(BUILDER.balance, BID, "builder got the bid in ETH");
        assertEq(weth.balanceOf(address(arb)), 0, "contract keeps no WETH");
        assertEq(usdc.balanceOf(address(arb)), 0, "contract keeps no USDC");
        assertEq(address(arb).balance, 0, "contract keeps no ETH");
        assertEq(weth.allowance(address(arb), address(morpho)), 0, "allowance back to 0");
    }

    function test_backrun_noBid_allToOwner() public {
        assertEq(_run(PROFIT, 0), PROFIT);
        assertEq(weth.balanceOf(OWNER), PROFIT);
        assertEq(BUILDER.balance, 0);
    }

    function test_noBid_nonWethToken_ok() public {
        // a USDC cycle (bid paid by the tx's priority fee instead): USDC -> WETH on B, WETH -> USDC on A
        usdc.mint(address(morpho), 1_000_000e6);
        bytes memory r = bytes.concat(_hop(address(pairB), true, address(weth)), _hop(address(poolA), false, address(usdc)));
        vm.prank(BOT);
        uint256 kept = arb.backrun(address(usdc), 1000e6, 0, 0, block.number, r);
        // 1000e6·997·1020e18/(3e12·1000 + 1000e6·997) = 338,867,383,073,025,397 wei -> ·3000e6/1e18 = 1,016,602,149 USDC (python)
        assertEq(kept, 16_602_149);
        assertEq(usdc.balanceOf(OWNER), 16_602_149);
    }

    // ---- money checks

    function test_revert_profitBelowBidPlusMin() public {
        vm.prank(BOT);
        vm.expectRevert(abi.encodeWithSelector(EthBackrun.LowProfit.selector, PROFIT, PROFIT + 1));
        arb.backrun(address(weth), IN, 1, PROFIT, block.number, _route());
    }

    function test_revert_cannotRepay_reverseRoute() public {
        bytes memory r = bytes.concat(_hop(address(poolLow), false, address(usdc)), _hop(address(pairB), true, address(weth)));
        vm.prank(BOT);
        vm.expectRevert(); // CannotRepay(got, 10e18): 29,000 USDC buys < 10 WETH on B
        arb.backrun(address(weth), IN, 0, 0, block.number, r);
    }

    function test_revert_bidNeedsWeth() public {
        vm.prank(BOT);
        vm.expectRevert(EthBackrun.BidNeedsWeth.selector);
        arb.backrun(address(usdc), 1000e6, 0, 1, block.number, _route());
    }

    function test_revert_coinbaseRejectsEth() public {
        vm.coinbase(address(new RejectsEth()));
        vm.prank(BOT);
        vm.expectRevert(EthBackrun.PayFailed.selector);
        arb.backrun(address(weth), IN, 0, BID, block.number, _route());
    }

    // ---- access + callbacks (DEFI_CONTRACT_GUIDELINES §2)

    function test_revert_notBot() public {
        vm.prank(ATTACKER);
        vm.expectRevert(EthBackrun.NotBot.selector);
        arb.backrun(address(weth), IN, 0, 0, block.number, _route());
    }

    function test_revert_expired() public {
        vm.prank(BOT);
        vm.expectRevert(EthBackrun.Expired.selector);
        arb.backrun(address(weth), IN, 0, 0, block.number - 1, _route());
    }

    function test_revert_fakeFlashCallback() public {
        vm.prank(ATTACKER);
        vm.expectRevert(EthBackrun.BadCaller.selector);
        arb.onMorphoFlashLoan(IN, _route());
        vm.prank(address(morpho)); // the real Morpho but we did not start it
        vm.expectRevert(EthBackrun.BadCaller.selector);
        arb.onMorphoFlashLoan(IN, _route());
    }

    function test_revert_fakeSwapCallback() public {
        weth.mint(address(arb), 1e18); // even with a balance to steal
        vm.prank(ATTACKER);
        vm.expectRevert(EthBackrun.BadCaller.selector);
        arb.uniswapV3SwapCallback(1e18, 0, "");
    }

    function test_revert_poolAsksMore_partialFill_noCallback() public {
        poolA.setMode(1); // asks 1 wei more than offered
        vm.prank(BOT);
        vm.expectRevert(EthBackrun.PartialFill.selector);
        arb.backrun(address(weth), IN, 0, 0, block.number, _route());
        poolA.setMode(3); // never calls back
        vm.prank(BOT);
        vm.expectRevert(EthBackrun.BadCaller.selector);
        arb.backrun(address(weth), IN, 0, 0, block.number, _route());
        poolA.setMode(2); // calls back twice
        vm.prank(BOT);
        vm.expectRevert(EthBackrun.BadCaller.selector);
        arb.backrun(address(weth), IN, 0, 0, block.number, _route());
        poolA.setMode(0);
        poolA.setMaxIn(1e18); // fills only 1 of 10 WETH
        vm.prank(BOT);
        vm.expectRevert(EthBackrun.PartialFill.selector);
        arb.backrun(address(weth), IN, 0, 0, block.number, _route());
    }

    function test_revert_badRoutes() public {
        bytes memory one = _hop(address(poolA), false, address(weth));
        bytes memory endsElsewhere = bytes.concat(_hop(address(poolA), false, address(usdc)), _hop(address(pairB), true, address(usdc)));
        bytes memory five = bytes.concat(_route(), _route(), _hop(address(poolA), false, address(weth)));
        bytes memory ragged = bytes.concat(_route(), hex"00");
        bytes[4] memory bad = [one, endsElsewhere, five, ragged];
        for (uint256 i; i < bad.length; ++i) {
            vm.prank(BOT);
            vm.expectRevert(EthBackrun.BadRoute.selector);
            arb.backrun(address(weth), IN, 0, 0, block.number, bad[i]);
        }
        vm.prank(BOT);
        vm.expectRevert(EthBackrun.BadRoute.selector);
        arb.backrun(address(weth), 0, 0, 0, block.number, _route());
    }

    function test_revert_reentry() public {
        ReenteringBotEth bot = new ReenteringBotEth();
        EthBackrun a2 = new EthBackrun(IMorpho(address(morpho)), IWETH9(address(weth)), OWNER, address(bot));
        bot.set(a2, address(weth), _route());
        usdc.setHook(address(bot));
        bot.start(IN);
        assertTrue(bot.tried());
        assertEq(bytes4(bot.reason()), EthBackrun.Busy.selector);
        usdc.setHook(address(0));
    }

    function test_revert_feeOnTransferToken_isDropped() public {
        usdc.setFee(10); // 0.1 % burned on every transfer: the V2 pair's K check fails
        vm.prank(BOT);
        vm.expectRevert();
        arb.backrun(address(weth), IN, 0, 0, block.number, _route());
    }

    function test_usdtStyleNoReturnToken_works() public {
        usdc.setNoReturn(true); // USDT: transfer/approve return nothing
        assertEq(_run(0, BID), PROFIT - BID);
    }

    function test_revert_tokenReturnsFalse() public {
        usdc.mint(address(arb), 1);
        usdc.setReturnFalse(true); // a token that answers false instead of reverting
        vm.prank(OWNER);
        vm.expectRevert(EthBackrun.TokenCall.selector);
        arb.sweep(address(usdc), OWNER, 0);
    }

    function test_revert_sameTokenHop_and_hugeAmount() public {
        bytes memory same = bytes.concat(_hop(address(poolA), false, address(weth)), _hop(address(pairB), true, address(weth)));
        vm.prank(BOT);
        vm.expectRevert(EthBackrun.BadRoute.selector);
        arb.backrun(address(weth), IN, 0, 0, block.number, same);
        weth.mint(address(morpho), type(uint256).max - weth.balanceOf(address(morpho)));
        vm.prank(BOT);
        vm.expectRevert(EthBackrun.BadRoute.selector); // > int256 max cannot be an exact-input V3 amount
        arb.backrun(address(weth), uint256(type(int256).max) + 1, 0, 0, block.number, _route());
    }

    // ---- setup + rescue

    function test_constructor_badSetup() public {
        vm.expectRevert(EthBackrun.BadSetup.selector);
        new EthBackrun(IMorpho(address(0)), IWETH9(address(weth)), OWNER, BOT);
        vm.expectRevert(EthBackrun.BadSetup.selector);
        new EthBackrun(IMorpho(address(morpho)), IWETH9(address(0)), OWNER, BOT);
        vm.expectRevert(EthBackrun.BadSetup.selector);
        new EthBackrun(IMorpho(address(morpho)), IWETH9(address(weth)), OWNER, OWNER);
    }

    function test_sweep() public {
        weth.mint(address(arb), 5);
        vm.deal(address(arb), 7);
        vm.prank(ATTACKER);
        vm.expectRevert(EthBackrun.NotOwner.selector);
        arb.sweep(address(weth), ATTACKER, 0);
        address rejects = address(new RejectsEth());
        vm.startPrank(OWNER);
        vm.expectRevert(EthBackrun.TokenCall.selector);
        arb.sweep(address(weth), address(0), 0);
        vm.expectRevert(EthBackrun.TokenCall.selector); // ETH to a contract that rejects it
        arb.sweep(address(0), rejects, 0);
        arb.sweep(address(weth), OWNER, 0);
        arb.sweep(address(0), OWNER, 0);
        vm.stopPrank();
        assertEq(weth.balanceOf(OWNER), 5);
        assertEq(OWNER.balance, 7);
    }

    // ---- fuzz: every split of the profit between builder and owner adds up, nothing stays behind

    function testFuzz_bidSplit(uint256 bid) public {
        bid = bound(bid, 0, PROFIT);
        uint256 kept = _run(0, bid);
        assertEq(kept + BUILDER.balance, PROFIT);
        assertEq(weth.balanceOf(OWNER), kept);
        assertEq(weth.balanceOf(address(arb)) + address(arb).balance + usdc.balanceOf(address(arb)), 0);
    }

    function test_gas_logged() public {
        uint256 g = gasleft();
        _run(0, BID);
        emit log_named_uint("gas, mocks (V3 + V2 + bid)", g - gasleft());
    }
}
