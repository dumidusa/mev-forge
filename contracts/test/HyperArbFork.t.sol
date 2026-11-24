// SPDX-License-Identifier: UNLICENSED
pragma solidity 0.8.28;

import {Test, console} from "forge-std/Test.sol";
import {HyperArb} from "../src/HyperArb.sol";
import {IMorpho} from "../src/interfaces/IMorpho.sol";
import {IERC20, ICLPool, IUniV2Pair} from "../src/interfaces/IExternal.sol";

/// Swap-and-revert quoter (how Uniswap's QuoterV2 works): the pool runs the real swap, our callback reverts with
/// the two deltas, nothing changes. An answer from the pool's OWN code, independent of HyperArb's route code.
contract RevertQuoter {
    uint160 internal constant MIN_SQRT_PRICE_LIMIT = 4295128740;
    uint160 internal constant MAX_SQRT_PRICE_LIMIT = 1461446703485210103287273052203988822378723970341;

    function quote(address pool, bool zeroForOne, uint256 amountIn) external returns (uint256 out) {
        try ICLPool(pool).swap(
            address(this), zeroForOne, int256(amountIn), zeroForOne ? MIN_SQRT_PRICE_LIMIT : MAX_SQRT_PRICE_LIMIT, ""
        ) {
            revert("pool did not call back");
        } catch (bytes memory r) {
            require(r.length == 64, "unexpected revert");
            (int256 a0, int256 a1) = abi.decode(r, (int256, int256));
            (int256 paid, int256 got) = zeroForOne ? (a0, a1) : (a1, a0);
            require(paid == int256(amountIn) && got < 0, "partial fill");
            out = uint256(-got);
        }
    }

    function _bounce(int256 a0, int256 a1) internal pure {
        assembly {
            let p := mload(0x40)
            mstore(p, a0)
            mstore(add(p, 32), a1)
            revert(p, 64)
        }
    }

    function uniswapV3SwapCallback(int256 a0, int256 a1, bytes calldata) external pure {
        _bounce(a0, a1);
    }

    function hyperswapV3SwapCallback(int256 a0, int256 a1, bytes calldata) external pure {
        _bounce(a0, a1);
    }
}

interface IV2Factory {
    function getPair(address, address) external view returns (address);
}

/// Fork tests on REAL HyperEVM state: real Morpho Blue (flash, fee 0), real pools (PRJX V3 = uniswapV3SwapCallback,
/// HyperSwap V3 = hyperswapV3SwapCallback, HyperSwap V2 pair). A whale swap opens a real gap; HyperArb must take it
/// with EXACTLY the profit the pools' own code quotes (swap-and-revert, leg by leg), and send it to OWNER.
///
///   HYPEREVM_FORK_RPC=https://rpc.hyperliquid.xyz/evm tools/forge_cloud.sh --match-contract HyperArbFork \
///       --fork-retries 12 --fork-retry-backoff 5000
///
/// Skipped when HYPEREVM_FORK_RPC is not set. Public node caveat (OBSERVED 2026-11-23): it answers every state read at
/// "latest", whatever block the fork pins -> slots fetched seconds apart can mix blocks; every number in a test
/// comes from the SAME cached slots, so the equality checks stay exact (an archive RPC pins one block properly).
contract HyperArbForkTest is Test {
    // addresses: config/hyperevm.json (Morpho, WHYPE, USDC) and config/hyperevm_arb.json (pools, verified on-chain)
    address constant MORPHO = 0x68e37dE8d93d3496ae143F2E900490f6280C57cD;
    address constant WHYPE = 0x5555555555555555555555555555555555555555;
    address constant USDC = 0xb88339CB7199b77E23DB6E890353E22632Ba630f;
    address constant PRJX_500 = 0x6c9A33E3b592C0d65B3Ba59355d5Be0d38259285; // PRJX V3 WHYPE/USDC fee 500
    address constant HS_V3_3000 = 0xe712D505572b3f84C1B4deB99E1BeAb9dd0E23c9; // HyperSwap V3 WHYPE/USDC fee 3000
    address constant HS_V2_FACTORY = 0x724412C00059bf7d6ee7d4a1d0D5cd4de3ea1C48;
    address constant USDT0 = 0xB8CE59FC3717ada4C02eaDF9682A9e934F625ebb;
    address constant PRJX_T_500 = 0xBd19E19E4b70eB7F248695a42208bc1EdBBFb57D; // PRJX V3 WHYPE/USDT0 fee 500
    address constant HS_V2_WHYPE_USDT0 = 0x313cED5dA609d678D945C19091BAaf3A022537A1; // = factory.getPair(WHYPE, USDT0), checked in the test
    address constant OWNER = address(0xA11CE);
    address constant BOT = address(0xB07);

    HyperArb arb;
    RevertQuoter q;
    bool ok;

    function setUp() public {
        string memory rpc = vm.envOr("HYPEREVM_FORK_RPC", string(""));
        if (bytes(rpc).length == 0) return;
        vm.createSelectFork(rpc);
        ok = true;
        arb = new HyperArb(IMorpho(MORPHO), OWNER, BOT);
        q = new RevertQuoter();
    }

    function hop(address pool, bool v2, address tokenOut) internal pure returns (bytes memory) {
        return abi.encodePacked(pool, uint8(v2 ? 1 : 0), tokenOut);
    }

    /// the whale buys WHYPE with USDC on `pool` (WHYPE becomes dearer there: a gap vs every other pool)
    function whaleBuysWhype(address pool, uint256 usdcIn) internal {
        deal(USDC, address(this), usdcIn);
        bool zf = USDC < WHYPE; // pools sort their tokens
        ICLPool(pool).swap(address(this), zf, int256(usdcIn), zf ? 4295128740 : 1461446703485210103287273052203988822378723970341, "");
    }

    function uniswapV3SwapCallback(int256 a0, int256 a1, bytes calldata) external {
        IERC20(USDC).transfer(msg.sender, uint256(a0 > 0 ? a0 : a1));
    }

    /// USDC -> WHYPE on `buy` (CL), WHYPE -> USDC on `sell` (CL): the pools' own quotes for one size
    function expectedCL(address buy, address sell, uint256 usdcIn) internal returns (uint256 mid, uint256 out) {
        mid = q.quote(buy, USDC < WHYPE, usdcIn);
        out = q.quote(sell, WHYPE < USDC, mid);
    }

    function bestSize(address buy, address sell) internal returns (uint256 best, uint256 bestProfit) {
        uint256[7] memory sizes = [uint256(500e6), 1_000e6, 2_000e6, 5_000e6, 10_000e6, 20_000e6, 50_000e6];
        for (uint256 i; i < sizes.length; ++i) {
            (, uint256 out) = expectedCL(buy, sell, sizes[i]);
            if (out > sizes[i] && out - sizes[i] > bestProfit) (best, bestProfit) = (sizes[i], out - sizes[i]);
        }
    }

    // ---------------------------------------------------------------- tests

    /// PRJX (uniswapV3SwapCallback) <-> HyperSwap V3 (hyperswapV3SwapCallback): both callback names on real pools
    function test_fork_clGap_exactProfit() public {
        if (!ok) return vm.skip(true);
        whaleBuysWhype(PRJX_500, 300_000e6); // WHYPE now dear on PRJX: buy it on HyperSwap V3, sell on PRJX
        (uint256 size, uint256 want) = bestSize(HS_V3_3000, PRJX_500);
        require(size > 0, "the whale swap opened no gap (pool too deep?)");
        (uint256 mid, uint256 out) = expectedCL(HS_V3_3000, PRJX_500, size);
        console.log("size USDC (raw)", size);
        console.log("leg 1 WHYPE out (HyperSwap V3 quote)", mid);
        console.log("leg 2 USDC out (PRJX quote)", out);
        console.log("expected profit USDC (raw)", want);
        bytes memory route = abi.encodePacked(hop(HS_V3_3000, false, WHYPE), hop(PRJX_500, false, USDC));
        uint256 morphoBefore = IERC20(USDC).balanceOf(MORPHO);
        vm.prank(BOT);
        uint256 g = gasleft();
        uint256 got = arb.arb(USDC, size, want, block.timestamp, route);
        g -= gasleft();
        console.log("gas used by arb() (call only, no 21k base / calldata)", g);
        assertEq(got, want, "profit == the pools' own quotes, to the wei");
        assertEq(IERC20(USDC).balanceOf(OWNER), want, "profit sent to the owner");
        assertEq(IERC20(USDC).balanceOf(MORPHO), morphoBefore, "Morpho repaid exactly (fee 0)");
        assertEq(IERC20(USDC).balanceOf(address(arb)), 0);
        assertEq(IERC20(WHYPE).balanceOf(address(arb)), 0);
    }

    /// the V2 pair's reserves as (USDT0, WHYPE)
    function v2Reserves() internal view returns (uint256 rT, uint256 rW) {
        (uint112 r0, uint112 r1,) = IUniV2Pair(HS_V2_WHYPE_USDT0).getReserves();
        (rT, rW) = USDT0 < WHYPE ? (uint256(r0), uint256(r1)) : (uint256(r1), uint256(r0));
    }

    /// the whale sells 10 % of the pair's WHYPE into it (WHYPE becomes cheap there); V2 rules: input first, then swap
    function whaleSellsWhypeOnV2() internal {
        (uint256 rT, uint256 rW) = v2Reserves();
        uint256 whaleIn = rW / 10;
        uint256 whaleOut = whaleIn * 9970 * rT / (rW * 10_000 + whaleIn * 9970);
        deal(WHYPE, address(this), whaleIn);
        IERC20(WHYPE).transfer(HS_V2_WHYPE_USDT0, whaleIn);
        IUniV2Pair(HS_V2_WHYPE_USDT0).swap(WHYPE < USDT0 ? 0 : whaleOut, WHYPE < USDT0 ? whaleOut : 0, address(this), "");
    }

    /// best size: WHYPE -> USDT0 on PRJX (the pool's own quote) -> WHYPE on the V2 pair (30 bps formula, hand-check)
    function searchV2() internal returns (uint256 best, uint256 bestProfit) {
        (uint256 rT, uint256 rW) = v2Reserves();
        for (uint256 s = 1e16; s <= rW / 4; s *= 2) {
            uint256 mid = q.quote(PRJX_T_500, WHYPE < USDT0, s);
            uint256 out = mid * 9970 * rW / (rT * 10_000 + mid * 9970);
            if (out > s && out - s > bestProfit) (best, bestProfit) = (s, out - s);
        }
    }

    /// HyperSwap V2 pair as a real leg (WHYPE/USDT0, the deepest V2 pair in config/hyperevm_arb.json; the WHYPE/USDC
    /// pair holds ~$1, OBSERVED). Borrow WHYPE from Morpho; profit must equal PRJX's quote + the V2 formula, to the wei.
    function test_fork_v2Leg_exactProfit() public {
        if (!ok) return vm.skip(true);
        assertEq(IV2Factory(HS_V2_FACTORY).getPair(WHYPE, USDT0), HS_V2_WHYPE_USDT0, "the factory's own pair");
        (uint256 rT, uint256 rW) = v2Reserves();
        console.log("V2 reserves USDT0 / WHYPE (raw)", rT, rW);
        whaleSellsWhypeOnV2();
        (uint256 best, uint256 want) = searchV2();
        require(best > 0, "the whale swap opened no gap on the pair");
        console.log("size WHYPE (raw)", best);
        console.log("expected profit WHYPE (raw)", want);
        bytes memory route = abi.encodePacked(hop(PRJX_T_500, false, USDT0), hop(HS_V2_WHYPE_USDT0, true, WHYPE));
        uint256 morphoBefore = IERC20(WHYPE).balanceOf(MORPHO);
        vm.prank(BOT);
        uint256 g = gasleft();
        uint256 got = arb.arb(WHYPE, best, want, block.timestamp, route);
        g -= gasleft();
        console.log("gas used by arb() with a V2 leg (call only)", g);
        assertEq(got, want, "CL quote + V2 hand formula, to the wei");
        assertEq(IERC20(WHYPE).balanceOf(OWNER), want);
        assertEq(IERC20(WHYPE).balanceOf(MORPHO), morphoBefore, "Morpho repaid exactly (fee 0)");
        assertEq(IERC20(USDT0).balanceOf(address(arb)), 0);
    }

    /// no whale, no gap: an arb on real pools at real prices must revert (we lose only gas)
    function test_fork_noGap_reverts() public {
        if (!ok) return vm.skip(true);
        bytes memory route = abi.encodePacked(hop(HS_V3_3000, false, WHYPE), hop(PRJX_500, false, USDC));
        (, uint256 out) = expectedCL(HS_V3_3000, PRJX_500, 1_000e6);
        vm.prank(BOT);
        if (out < 1_000e6) {
            vm.expectRevert(abi.encodeWithSelector(HyperArb.CannotRepay.selector, out, 1_000e6));
        } else {
            vm.expectRevert(abi.encodeWithSelector(HyperArb.LowProfit.selector, out - 1_000e6, type(uint256).max));
        }
        arb.arb(USDC, 1_000e6, out < 1_000e6 ? 0 : type(uint256).max, block.timestamp, route);
    }

    /// the real Morpho calls back only into the contract that asked; a stranger cannot use our callback
    function test_fork_strangerCannotStart() public {
        if (!ok) return vm.skip(true);
        vm.expectRevert(HyperArb.NotBot.selector);
        arb.arb(USDC, 1_000e6, 0, block.timestamp, abi.encodePacked(hop(HS_V3_3000, false, WHYPE), hop(PRJX_500, false, USDC)));
    }
}
