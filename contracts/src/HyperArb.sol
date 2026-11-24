// SPDX-License-Identifier: UNLICENSED
pragma solidity 0.8.28;

import {IMorpho, IMorphoFlashLoanCallback} from "./interfaces/IMorpho.sol";
import {IERC20, ICLPool, IUniV2Pair} from "./interfaces/IExternal.sol";

/// @notice Idea F step 2: executes ONE HyperEVM DEX arbitrage decided off-chain by `liqbot hyper-arb`
/// (DEFI_CONTRACT_GUIDELINES §1: it only executes; the route, size and minProfit come from the bot).
///
///   arb(token, amountIn, minProfit, deadline, route)
///     ──► Morpho.flashLoan(token, amountIn)              (fee 0, results/72: no capital needed)
///     ──► onMorphoFlashLoan: hop 1 (token → X) ──► hop 2 (X → token) [≤ 4 hops]
///     ──► approve Morpho exactly amountIn ──► Morpho pulls it back
///     ──► profit = token balance after − before ≥ minProfit, else REVERT (we lose only gas, cents on HyperEVM)
///     ──► profit sent to OWNER in the same tx (the contract keeps nothing)
///
/// Venues (callback names read from each pool's bytecode on HyperEVM, OBSERVED 2026-11-23):
///   Uniswap V3 forks call uniswapV3SwapCallback (PRJX, UltraSolid CL, Hybra CL, CL 0x07e6, V3 0x2dc0);
///   HyperSwap V3 calls hyperswapV3SwapCallback (selector 0xfa85398b); both pay the pool the same way.
///   Uniswap V2 forks (HyperSwap V2): input first, then swap(); fee 30 bps (EXACT on 19/19 real swaps, results/73).
///
/// Safety (§2-§3): only BOT starts; onMorphoFlashLoan only from MORPHO and only while our arb() runs
/// (transient `stage`); a swap callback only from the pool we are calling, once, at most what we offered
/// (no partial fill); the route must start and end in the borrowed token; nonReentrant by `stage`.
contract HyperArb is IMorphoFlashLoanCallback {
    IMorpho public immutable MORPHO;
    address public immutable OWNER;
    address public immutable BOT;

    // "No price limit" for an exact-input swap: TickMath MIN_SQRT_RATIO + 1 / MAX_SQRT_RATIO - 1
    // (EXACT, Uniswap/v3-core libraries/TickMath.sol; the same values as Liquidator.sol, review finding 1).
    uint160 internal constant MIN_SQRT_PRICE_LIMIT = 4295128740;
    uint160 internal constant MAX_SQRT_PRICE_LIMIT = 1461446703485210103287273052203988822378723970341;

    // route: hops of 41 bytes = pool (20) | flags (1) | tokenOut (20); direction computed on-chain
    // (pools sort their tokens: tokenIn is token0 exactly when tokenIn < tokenOut)
    uint256 internal constant HOP = 41;
    uint256 internal constant MAX_HOPS = 4; // §8: no unbounded loops
    uint8 internal constant FLAG_V2 = 1; // a Uniswap V2 fork pair; else a Uniswap V3-style CL pool
    uint256 internal constant V2_FEE_KEEP = 9970; // out of 10,000: the 30 bps fee (EXACT, results/73)

    uint256 internal constant IDLE = 0;
    uint256 internal constant ARB = 1;
    uint256 internal constant IN_CALLBACK = 2;

    // transient: reset by the EVM after every tx (Cancun TSTORE/TLOAD run on HyperEVM: OBSERVED 2026-11-23)
    uint256 internal transient stage;
    address internal transient startToken; // the borrowed token = the profit token
    address internal transient expectedPool; // the CL pool whose swap callback we wait for
    address internal transient payToken; // what that callback must pay
    uint256 internal transient payMax; // and at most how much (= the amount we offered)

    error NotBot();
    error NotOwner();
    error BadSetup();
    error Expired();
    error Busy();
    error BadCaller();
    error BadRoute();
    error PartialFill();
    error CannotRepay(uint256 got, uint256 owed);
    error LowProfit(uint256 got, uint256 min);
    error TokenCall();

    event Arb(address indexed token, uint256 amountIn, uint256 profit);

    constructor(IMorpho morpho, address owner, address bot) {
        if (address(morpho) == address(0) || owner == address(0) || bot == address(0) || owner == bot) revert BadSetup();
        MORPHO = morpho;
        OWNER = owner;
        BOT = bot;
    }

    /// Borrow `amountIn` of `token` from Morpho, run `route` (it must end in `token`), repay, keep the rest.
    function arb(address token, uint256 amountIn, uint256 minProfit, uint256 deadline, bytes calldata route)
        external
        returns (uint256 profit)
    {
        if (msg.sender != BOT) revert NotBot();
        if (block.timestamp > deadline) revert Expired();
        if (stage != IDLE) revert Busy();
        uint256 n = route.length / HOP;
        if (
            amountIn == 0 || n < 2 || n > MAX_HOPS || route.length != n * HOP
                || address(bytes20(route[route.length - 20:])) != token
        ) revert BadRoute();
        stage = ARB;
        startToken = token;
        uint256 before = _balance(token);
        MORPHO.flashLoan(token, amountIn, route);
        uint256 afterBal = _balance(token);
        profit = afterBal > before ? afterBal - before : 0;
        if (afterBal < before || profit < minProfit) revert LowProfit(profit, minProfit);
        if (profit != 0) _transfer(token, OWNER, profit);
        stage = IDLE;
        emit Arb(token, amountIn, profit);
    }

    /// Morpho sent `assets` of startToken; run the route; approve exactly `assets` for Morpho to pull back.
    function onMorphoFlashLoan(uint256 assets, bytes calldata route) external {
        if (msg.sender != address(MORPHO) || stage != ARB) revert BadCaller();
        stage = IN_CALLBACK;
        address token = startToken;
        uint256 got = _swapAll(token, assets, route);
        if (got < assets) revert CannotRepay(got, assets); // a clear reason instead of Morpho's transferFrom revert
        _approve(token, address(MORPHO), assets); // exact; Morpho pulls exactly this -> the allowance ends at 0
        stage = ARB;
    }

    /// Uniswap V3 forks (PRJX, UltraSolid, Hybra, CL 0x07e6, V3 0x2dc0)
    function uniswapV3SwapCallback(int256 amount0Delta, int256 amount1Delta, bytes calldata) external {
        _payPool(amount0Delta, amount1Delta);
    }

    /// HyperSwap V3 (its pools call this name; selector 0xfa85398b found in the pool bytecode)
    function hyperswapV3SwapCallback(int256 amount0Delta, int256 amount1Delta, bytes calldata) external {
        _payPool(amount0Delta, amount1Delta);
    }

    /// Rescue: any ERC-20 (amount 0 = all) and native HYPE sent here by mistake.
    function sweep(address token, address to, uint256 amount) external {
        if (msg.sender != OWNER) revert NotOwner();
        if (to == address(0)) revert TokenCall();
        if (token == address(0)) {
            (bool ok,) = to.call{value: amount == 0 ? address(this).balance : amount}("");
            if (!ok) revert TokenCall();
            return;
        }
        _transfer(token, to, amount == 0 ? _balance(token) : amount);
    }

    receive() external payable {}

    // ------------------------------------------------------------------ internals

    function _payPool(int256 amount0Delta, int256 amount1Delta) internal {
        if (msg.sender != expectedPool || msg.sender == address(0)) revert BadCaller();
        expectedPool = address(0); // once
        // forge-lint: disable-next-line(unsafe-typecast)
        uint256 owed = uint256(amount0Delta > 0 ? amount0Delta : amount1Delta);
        if (owed > payMax) revert PartialFill();
        _transfer(payToken, msg.sender, owed);
    }

    /// Runs every hop with the output of the previous one; returns the final amount (of `tokenIn`, the route ends there).
    function _swapAll(address tokenIn, uint256 amount, bytes calldata route) internal returns (uint256) {
        uint256 n = route.length / HOP;
        for (uint256 i; i < n; ++i) {
            uint256 at = i * HOP;
            address pool = address(bytes20(route[at:at + 20]));
            uint8 flags = uint8(route[at + 20]);
            address tokenOut = address(bytes20(route[at + 21:at + HOP]));
            if (tokenOut == tokenIn) revert BadRoute();
            bool zeroForOne = tokenIn < tokenOut;
            amount = flags & FLAG_V2 != 0 ? _swapV2(pool, tokenIn, amount, zeroForOne) : _swapCL(pool, tokenIn, amount, zeroForOne);
            tokenIn = tokenOut;
        }
        return amount;
    }

    /// Uniswap V3-style CL pool: exact input, no price limit; the pool must take exactly `amount` (no partial fill)
    /// and must ask to be paid once (expectedPool cleared by _payPool).
    function _swapCL(address pool, address tokenIn, uint256 amount, bool zeroForOne) internal returns (uint256) {
        if (amount > uint256(type(int256).max)) revert BadRoute();
        (expectedPool, payToken, payMax) = (pool, tokenIn, amount);
        (int256 a0, int256 a1) = ICLPool(pool).swap(
            address(this),
            zeroForOne,
            // forge-lint: disable-next-line(unsafe-typecast)
            int256(amount), // checked above
            zeroForOne ? MIN_SQRT_PRICE_LIMIT : MAX_SQRT_PRICE_LIMIT,
            ""
        );
        if (expectedPool != address(0)) revert BadCaller(); // the pool never asked to be paid
        (int256 paid, int256 got) = zeroForOne ? (a0, a1) : (a1, a0);
        // forge-lint: disable-next-line(unsafe-typecast)
        if (paid != int256(amount) || got >= 0) revert PartialFill();
        return uint256(-got);
    }

    /// Uniswap V2 fork: out = in·9970·rOut / (rIn·10000 + in·9970) (= UniswapV2Library.getAmountOut), input first.
    function _swapV2(address pair, address tokenIn, uint256 amount, bool zeroForOne) internal returns (uint256 out) {
        (uint112 r0, uint112 r1,) = IUniV2Pair(pair).getReserves();
        (uint256 rIn, uint256 rOut) = zeroForOne ? (uint256(r0), uint256(r1)) : (uint256(r1), uint256(r0));
        uint256 inWithFee = amount * V2_FEE_KEEP;
        out = inWithFee * rOut / (rIn * 10_000 + inWithFee);
        if (out == 0) revert BadRoute();
        _transfer(tokenIn, pair, amount);
        IUniV2Pair(pair).swap(zeroForOne ? 0 : out, zeroForOne ? out : 0, address(this), "");
    }

    function _balance(address token) internal view returns (uint256 b) {
        (bool ok, bytes memory r) = token.staticcall(abi.encodeCall(IERC20.balanceOf, (address(this))));
        if (!ok || r.length < 32) revert TokenCall();
        b = abi.decode(r, (uint256));
    }

    /// SafeERC20-style: accepts tokens that return nothing (USDT), rejects false and non-contracts.
    function _transfer(address token, address to, uint256 amount) internal {
        _call(token, abi.encodeCall(IERC20.transfer, (to, amount)));
    }

    function _approve(address token, address spender, uint256 amount) internal {
        _call(token, abi.encodeCall(IERC20.approve, (spender, amount)));
    }

    function _call(address token, bytes memory data) internal {
        (bool ok, bytes memory r) = token.call(data);
        if (!ok || (r.length == 0 ? token.code.length == 0 : !abi.decode(r, (bool)))) revert TokenCall();
    }
}
