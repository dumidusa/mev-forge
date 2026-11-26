// SPDX-License-Identifier: UNLICENSED
pragma solidity 0.8.28;

import {Test, console} from "forge-std/Test.sol";
import {EthBackrun} from "../src/EthBackrun.sol";
import {IMorpho} from "../src/interfaces/IMorpho.sol";
import {IERC20, ICLPool, IUniV2Pair, IWETH9} from "../src/interfaces/IExternal.sol";
import {RevertQuoter} from "./HyperArbFork.t.sol";

interface IV3Factory {
    function getPool(address, address, uint24) external view returns (address);
}

interface IV2Factory {
    function getPair(address, address) external view returns (address);
}

/// Fork tests on REAL Ethereum state: real Morpho Blue (flash, fee 0), real WETH9 (withdraw -> coinbase), real
/// Uniswap V3 and Uniswap V2 / SushiSwap pools. A whale swap plays the MEV-Share user's tx; EthBackrun must take the
/// gap with EXACTLY the profit the pools' own code gives (V3: swap-and-revert quote; V2: getReserves formula), pay
/// the bid to block.coinbase in ETH and send the rest to OWNER.
///
///   ETH_FORK_RPC=https://ethereum-rpc.publicnode.com tools/forge_cloud.sh --match-contract EthBackrunFork -vv
///
/// Skipped when ETH_FORK_RPC is not set. Addresses: config/ethereum_dex.json (each checked on-chain); every pool is
/// re-derived here from its factory, so a wrong constant fails the test instead of testing the wrong pool.
contract EthBackrunForkTest is Test {
    address constant MORPHO = 0xBBBBBbbBBb9cC5e90e3b3Af64bdAF62C37EEFFCb;
    address constant WETH = 0xC02aaA39b223FE8D0A0e5C4F27eAD9083C756Cc2;
    address constant USDC = 0xA0b86991c6218b36c1d19D4a2e9Eb0cE3606eB48;
    address constant V3_FACTORY = 0x1F98431c8aD98523631AE4a59f267346ea31F984;
    address constant UNI_V2_FACTORY = 0x5C69bEe701ef814a2B6a3EDD4B1652CB9cc5aA6f;
    address constant SUSHI_FACTORY = 0xC0AEe478e3658e2610c5F7A4A2E1777cE9e4f2Ac;
    address constant OWNER = address(0xA11CE);
    address constant BOT = address(0xB07);
    address constant BUILDER = address(0xB111D);

    EthBackrun arb;
    RevertQuoter q;
    address v3_500;
    address v3_3000;
    address uniV2;
    address sushi;
    bool ok;

    function setUp() public {
        string memory rpc = vm.envOr("ETH_FORK_RPC", string(""));
        if (bytes(rpc).length == 0) return;
        vm.createSelectFork(rpc);
        ok = true;
        arb = new EthBackrun(IMorpho(MORPHO), IWETH9(WETH), OWNER, BOT);
        q = new RevertQuoter();
        v3_500 = IV3Factory(V3_FACTORY).getPool(USDC, WETH, 500);
        v3_3000 = IV3Factory(V3_FACTORY).getPool(USDC, WETH, 3000);
        uniV2 = IV2Factory(UNI_V2_FACTORY).getPair(USDC, WETH);
        sushi = IV2Factory(SUSHI_FACTORY).getPair(USDC, WETH);
        assertEq(uniV2, 0xB4e16d0168e52d35CaCD2c6185b44281Ec28C9Dc, "config/ethereum_dex.json Uniswap V2 USDC/WETH");
        assertEq(sushi, 0x397FF1542f962076d0BFE58eA045FfA2d347ACa0, "config/ethereum_dex.json Sushi USDC/WETH");
        vm.coinbase(BUILDER);
    }

    function hop(address pool, bool v2, address tokenOut) internal pure returns (bytes memory) {
        return abi.encodePacked(pool, uint8(v2 ? 1 : 0), tokenOut);
    }

    function v2Out(address pair, address tokenIn, uint256 amountIn) internal view returns (uint256) {
        (uint112 r0, uint112 r1,) = IUniV2Pair(pair).getReserves();
        (uint256 rIn, uint256 rOut) = tokenIn < (tokenIn == WETH ? USDC : WETH) ? (uint256(r0), uint256(r1)) : (uint256(r1), uint256(r0));
        return amountIn * 997 * rOut / (rIn * 1000 + amountIn * 997); // UniswapV2Library.getAmountOut
    }

    /// the "user" sells WETH for USDC on a V2 pair (WETH becomes cheap there)
    function userSellsWethOnV2(address pair, uint256 wethIn) internal {
        deal(WETH, address(this), wethIn);
        uint256 out = v2Out(pair, WETH, wethIn);
        IERC20(WETH).transfer(pair, wethIn);
        bool wethIs0 = WETH < USDC;
        IUniV2Pair(pair).swap(wethIs0 ? 0 : out, wethIs0 ? out : 0, address(this), "");
    }

    /// WETH -> USDC on the V3 pool (pool's own quote), USDC -> WETH on the V2 pair (getReserves formula)
    function expected(address v3, address pair, uint256 wethIn) internal returns (uint256 out) {
        uint256 mid = q.quote(v3, WETH < USDC, wethIn);
        out = v2Out(pair, USDC, mid);
    }

    function bestSize(address v3, address pair) internal returns (uint256 best, uint256 bestProfit) {
        uint256[8] memory sizes = [uint256(0.5e18), 1e18, 2e18, 5e18, 10e18, 20e18, 50e18, 100e18];
        for (uint256 i; i < sizes.length; ++i) {
            uint256 out = expected(v3, pair, sizes[i]);
            if (out > sizes[i] && out - sizes[i] > bestProfit) (best, bestProfit) = (sizes[i], out - sizes[i]);
        }
    }

    function run(address v3, address pair, uint256 userWeth) internal {
        userSellsWethOnV2(pair, userWeth);
        (uint256 size, uint256 profit) = bestSize(v3, pair);
        require(size > 0, "the user swap opened no gap");
        console.log("contract dust before (WETH + USDC + ETH)", held());
        uint256 bid = profit / 2; // half to the builder (the bot's -bid-share decides live)
        bytes memory route = abi.encodePacked(hop(v3, false, USDC), hop(pair, true, WETH));
        uint256 morphoBefore = IERC20(WETH).balanceOf(MORPHO);
        uint256 dustBefore = held(); // the fork's deploy address can already hold mainnet dust (OBSERVED 0.000577)
        vm.prank(BOT);
        uint256 g = gasleft();
        uint256 kept = arb.backrun(WETH, size, profit - bid, bid, block.number, route);
        g -= gasleft();
        console.log("size WETH (wei)", size);
        console.log("profit WETH (wei), pools' own maths", profit);
        console.log("bid to coinbase (wei)", bid);
        console.log("gas used by backrun() (call only: + 21k base + calldata)", g);
        assertEq(kept, profit - bid, "kept == profit - bid, to the wei");
        assertEq(IERC20(WETH).balanceOf(OWNER), profit - bid, "owner got the rest");
        assertEq(BUILDER.balance, bid, "builder got the bid in ETH");
        assertEq(IERC20(WETH).balanceOf(MORPHO), morphoBefore, "Morpho repaid exactly (fee 0)");
        assertEq(held(), dustBefore, "the contract keeps nothing from the backrun");
    }

    function held() internal view returns (uint256) {
        return IERC20(WETH).balanceOf(address(arb)) + IERC20(USDC).balanceOf(address(arb)) + address(arb).balance;
    }

    // ---------------------------------------------------------------- tests

    function test_fork_v3_to_uniV2_exactProfit_bidPaid() public {
        if (!ok) return vm.skip(true);
        run(v3_500, uniV2, 300e18);
    }

    function test_fork_v3_to_sushi_exactProfit_bidPaid() public {
        if (!ok) return vm.skip(true);
        run(v3_3000, sushi, 100e18);
    }

    /// same route without the user's swap: no gap -> the contract must revert (LowProfit / CannotRepay), never lose
    function test_fork_noGap_reverts() public {
        if (!ok) return vm.skip(true);
        bytes memory route = abi.encodePacked(hop(v3_500, false, USDC), hop(uniV2, true, WETH));
        vm.prank(BOT);
        vm.expectRevert();
        arb.backrun(WETH, 1e18, 1, 0, block.number, route);
    }
}
