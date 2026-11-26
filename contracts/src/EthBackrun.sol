// SPDX-License-Identifier: UNLICENSED
pragma solidity 0.8.28;

import {IMorpho, IMorphoFlashLoanCallback} from "./interfaces/IMorpho.sol";
import {IERC20, ICLPool, IUniV2Pair, IWETH9} from "./interfaces/IExternal.sol";

/// @notice Track #3 step 2: executes ONE Ethereum MEV-Share backrun decided off-chain by `liqbot mevshare-dry -live`
/// (DEFI_CONTRACT_GUIDELINES §1: it only executes; route, size, bid and minProfit come from the bot).
///
///   backrun(token, amountIn, minProfit, bid, maxBlock, route)          sent ONLY inside a bundle (never the mempool)
///     ──► Morpho.flashLoan(token, amountIn)             (fee 0; Morpho holds 17,678 WETH / 235M USDC, OBSERVED 2026-11-24)
///     ──► onMorphoFlashLoan: hop 1 (token → X) ──► hop 2 (X → token)   [2–4 hops]
///     ──► approve Morpho exactly amountIn ──► Morpho pulls it back
///     ──► profit = token balance after − before; profit ≥ bid + minProfit, else REVERT
///         (a reverting tx in a bundle = the bundle is dropped: we pay nothing, not even gas)
///     ──► bid > 0 (token must be WETH): unwrap `bid` and send it to block.coinbase = our payment to the builder,
///         which MEV-Share splits with the user (90 % refund by default, flashbots-docs 2026-11-23)
///     ──► the rest to OWNER in the same tx (the contract keeps nothing)
///
/// Venues on Ethereum: Uniswap V3 pools (uniswapV3SwapCallback) and Uniswap V2 / SushiSwap pairs (30 bps in the pair
/// code: K check with 997/1000, Uniswap/v2-core UniswapV2Pair.sol) — the pools mevshare-dry models.
///
/// Safety (§2-§3): only BOT starts; onMorphoFlashLoan only from MORPHO and only while our backrun() runs (transient
/// `stage`); a swap callback only from the pool we are calling, once, at most what we offered (no partial fill);
/// the route must start and end in the borrowed token; nonReentrant by `stage`; block.number ≤ maxBlock.
contract EthBackrun is IMorphoFlashLoanCallback {
    IMorpho public immutable MORPHO;
    IWETH9 public immutable WETH;
    address public immutable OWNER;
    address public immutable BOT;

    // "No price limit" for an exact-input swap: TickMath MIN_SQRT_RATIO + 1 / MAX_SQRT_RATIO - 1
    // (EXACT, Uniswap/v3-core libraries/TickMath.sol; same values as HyperArb.sol / Liquidator.sol).
    uint160 internal constant MIN_SQRT_PRICE_LIMIT = 4295128740;
    uint160 internal constant MAX_SQRT_PRICE_LIMIT = 1461446703485210103287273052203988822378723970341;

    // route: hops of 41 bytes = pool (20) | flags (1) | tokenOut (20); direction computed on-chain
    uint256 internal constant HOP = 41;
    uint256 internal constant MAX_HOPS = 4; // §8: no unbounded loops
    uint8 internal constant FLAG_V2 = 1; // a Uniswap V2 / Sushi pair; else a Uniswap V3 pool
    uint256 internal constant V2_FEE_KEEP = 997; // out of 1,000: UniswapV2Library.getAmountOut (EXACT)

    uint256 internal constant IDLE = 0;
    uint256 internal constant RUN = 1;
    uint256 internal constant IN_CALLBACK = 2;

    // transient: reset by the EVM after every tx (Ethereum: Cancun since 2024-03-13)
    uint256 internal transient stage;
    address internal transient startToken; // the borrowed token = the profit token
    address internal transient expectedPool; // the V3 pool whose swap callback we wait for
    address internal transient payToken; // what that callback must pay
    uint256 internal transient payMax; // and at most how much (= the amount we offered)

    error NotBot();
    error NotOwner();
    error BadSetup();
    error Expired();
    error Busy();
    error BadCaller();
    error BadRoute();
    error BidNeedsWeth();
    error PartialFill();
    error CannotRepay(uint256 got, uint256 owed);
    error LowProfit(uint256 got, uint256 need);
    error TokenCall();
    error PayFailed();

    event Backrun(address indexed token, uint256 amountIn, uint256 profit, uint256 bid);

    constructor(IMorpho morpho, IWETH9 weth, address owner, address bot) {
        if (
            address(morpho) == address(0) || address(weth) == address(0) || owner == address(0) || bot == address(0)
                || owner == bot
        ) revert BadSetup();
        MORPHO = morpho;
        WETH = weth;
        OWNER = owner;
        BOT = bot;
    }

    /// Borrow `amountIn` of `token`, run `route` (it must end in `token`), repay, pay `bid` (WETH only) to the block's
    /// builder, send the rest to OWNER. Reverts unless profit ≥ bid + minProfit and block.number ≤ maxBlock.
    function backrun(address token, uint256 amountIn, uint256 minProfit, uint256 bid, uint256 maxBlock, bytes calldata route)
        external
        returns (uint256 kept)
    {
        if (msg.sender != BOT) revert NotBot();
        if (block.number > maxBlock) revert Expired();
        if (stage != IDLE) revert Busy();
        if (bid != 0 && token != address(WETH)) revert BidNeedsWeth();
        uint256 n = route.length / HOP;
        if (
            amountIn == 0 || n < 2 || n > MAX_HOPS || route.length != n * HOP
                || address(bytes20(route[route.length - 20:])) != token
        ) revert BadRoute();
        stage = RUN;
        startToken = token;
        uint256 before = _balance(token);
        MORPHO.flashLoan(token, amountIn, route);
        uint256 afterBal = _balance(token);
        uint256 profit = afterBal > before ? afterBal - before : 0;
        if (afterBal < before || profit < bid + minProfit) revert LowProfit(profit, bid + minProfit);
        if (bid != 0) {
            WETH.withdraw(bid); // WETH9 sends ETH with a 2,300-gas stipend: receive() below must stay empty
            (bool ok,) = block.coinbase.call{value: bid}("");
            if (!ok) revert PayFailed();
        }
        kept = profit - bid;
        if (kept != 0) _transfer(token, OWNER, kept);
        stage = IDLE;
        emit Backrun(token, amountIn, profit, bid);
    }

    /// Morpho sent `assets` of startToken; run the route; approve exactly `assets` for Morpho to pull back.
    function onMorphoFlashLoan(uint256 assets, bytes calldata route) external {
        if (msg.sender != address(MORPHO) || stage != RUN) revert BadCaller();
        stage = IN_CALLBACK;
        address token = startToken;
        uint256 got = _swapAll(token, assets, route);
        if (got < assets) revert CannotRepay(got, assets);
        _approve(token, address(MORPHO), assets); // exact; Morpho pulls exactly this -> the allowance ends at 0
        stage = RUN;
    }

    /// Uniswap V3 pools pay-in callback
    function uniswapV3SwapCallback(int256 amount0Delta, int256 amount1Delta, bytes calldata) external {
        if (msg.sender != expectedPool || msg.sender == address(0)) revert BadCaller();
        expectedPool = address(0); // once
        // forge-lint: disable-next-line(unsafe-typecast)
        uint256 owed = uint256(amount0Delta > 0 ? amount0Delta : amount1Delta);
        if (owed > payMax) revert PartialFill();
        _transfer(payToken, msg.sender, owed);
    }

    /// Rescue: any ERC-20 (amount 0 = all) and ETH.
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

    /// Only for WETH.withdraw (2,300 gas stipend): no logic here.
    receive() external payable {}

    // ------------------------------------------------------------------ internals

    function _swapAll(address tokenIn, uint256 amount, bytes calldata route) internal returns (uint256) {
        uint256 n = route.length / HOP;
        for (uint256 i; i < n; ++i) {
            uint256 at = i * HOP;
            address pool = address(bytes20(route[at:at + 20]));
            uint8 flags = uint8(route[at + 20]);
            address tokenOut = address(bytes20(route[at + 21:at + HOP]));
            if (tokenOut == tokenIn) revert BadRoute();
            bool zeroForOne = tokenIn < tokenOut;
            amount = flags & FLAG_V2 != 0 ? _swapV2(pool, tokenIn, amount, zeroForOne) : _swapV3(pool, tokenIn, amount, zeroForOne);
            tokenIn = tokenOut;
        }
        return amount;
    }

    /// Uniswap V3 pool: exact input, no price limit; the pool must take exactly `amount` and ask to be paid once.
    function _swapV3(address pool, address tokenIn, uint256 amount, bool zeroForOne) internal returns (uint256) {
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

    /// Uniswap V2 / Sushi pair: out = in·997·rOut / (rIn·1000 + in·997), input first, then swap().
    /// A fee-on-transfer token makes the pair's K check fail -> revert (bundle dropped).
    function _swapV2(address pair, address tokenIn, uint256 amount, bool zeroForOne) internal returns (uint256 out) {
        (uint112 r0, uint112 r1,) = IUniV2Pair(pair).getReserves();
        (uint256 rIn, uint256 rOut) = zeroForOne ? (uint256(r0), uint256(r1)) : (uint256(r1), uint256(r0));
        uint256 inWithFee = amount * V2_FEE_KEEP;
        out = inWithFee * rOut / (rIn * 1000 + inWithFee);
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
