// SPDX-License-Identifier: UNLICENSED
pragma solidity 0.8.28;

import {IMorpho, IMorphoLiquidateCallback, IMorphoFlashLoanCallback, MarketParams} from "./interfaces/IMorpho.sol";
import {IERC20, ICLPool, IAeroPool, IAavePool} from "./interfaces/IExternal.sol";

/// @notice Executes liquidations decided off-chain by liqbot (DEFI_CONTRACT_GUIDELINES §1: it only executes).
///
///   liquidateMorpho:  Morpho.liquidate ──► collateral arrives ──► onMorphoLiquidate: sell it (route)
///                     ──► Morpho pulls repaidAssets ──► profit = loan-token balance after − before ≥ minProfit
///   liquidateAave:    Morpho.flashLoan(debt) ──► onMorphoFlashLoan: Aave.liquidationCall, sell collateral
///                     ──► Morpho pulls the loan back ──► profit check in the debt token
///
/// Safety (§2, §3): only BOT may start; callbacks only from MORPHO / the pool we are calling, and only
/// while our own call is running (transient `stage`); no funds needed (Morpho gives the collateral before
/// it takes the repayment); every call ends with balance-after − balance-before ≥ minProfit, else revert.
/// Profit stays here (no transfer: ~25k gas less per liquidation, W4.7) until the owner sweeps it.
contract Liquidator is IMorphoLiquidateCallback, IMorphoFlashLoanCallback {
    IMorpho public immutable MORPHO;
    IAavePool public immutable AAVE;
    address public immutable OWNER;
    address public immutable BOT;

    // Uniswap V3 TickMath MIN_SQRT_RATIO + 1 / MAX_SQRT_RATIO - 1: "no price limit" for an exact-input swap
    uint160 internal constant MIN_SQRT_PRICE_LIMIT = 4295128740;
    uint160 internal constant MAX_SQRT_PRICE_LIMIT = 1461446703485210103287583824274205296346103439419;

    // route: hops of 41 bytes = pool (20) | flags (1) | tokenOut (20)
    uint256 internal constant HOP = 41;
    uint8 internal constant FLAG_ZERO_FOR_ONE = 1; // tokenIn is the pool's token0
    uint8 internal constant FLAG_AERO_V2 = 2; // Aerodrome V2 pool; else a Uniswap V3 / Slipstream CL pool

    // transient: reset by the EVM after every tx, so nothing can be left "open" between txs
    uint256 internal transient stage; // 0 idle · 1 in liquidateMorpho · 2 in liquidateAave · 3 callback running
    address internal transient expectedPool; // the CL pool whose swap callback we wait for
    address internal transient payToken; // what that callback must pay

    uint256 internal constant IDLE = 0;
    uint256 internal constant MORPHO_LIQ = 1;
    uint256 internal constant AAVE_LIQ = 2;
    uint256 internal constant IN_CALLBACK = 3;

    error NotBot();
    error NotOwner();
    error Expired();
    error Busy();
    error BadCaller();
    error BadRoute();
    error LowProfit(uint256 got, uint256 min);
    error TokenCall();
    error BadSpender();

    constructor(IMorpho morpho, IAavePool aave, address owner, address bot) {
        require(owner != address(0) && bot != address(0) && owner != bot, "keys"); // §11: owner != bot
        MORPHO = morpho;
        AAVE = aave;
        OWNER = owner;
        BOT = bot;
    }

    // ------------------------------------------------------------------ entry points (bot)

    /// @param seizedAssets / repaidShares  exactly one non-zero (Morpho rule)
    /// @param route  hops selling the collateral into mp.loanToken (last tokenOut must be the loan token)
    function liquidateMorpho(
        MarketParams calldata mp,
        address borrower,
        uint256 seizedAssets,
        uint256 repaidShares,
        uint256 minProfit,
        uint256 deadline,
        bytes calldata route
    ) external returns (uint256 profit) {
        _enter(deadline, MORPHO_LIQ);
        if (route.length == 0 || _lastTokenOut(route) != mp.loanToken) revert BadRoute();
        uint256 before = _balance(mp.loanToken);
        MORPHO.liquidate(mp, borrower, seizedAssets, repaidShares, abi.encode(mp.collateralToken, route));
        profit = _profit(mp.loanToken, before, minProfit);
        stage = IDLE;
    }

    /// @param debtToCover  flash-borrowed from Morpho (fee 0); Aave may use less (close factor): the rest
    ///                     stays as debt token and is counted in the profit
    function liquidateAave(
        address collateral,
        address debt,
        address user,
        uint256 debtToCover,
        uint256 minProfit,
        uint256 deadline,
        bytes calldata route
    ) external returns (uint256 profit) {
        _enter(deadline, AAVE_LIQ);
        if (route.length == 0 || _lastTokenOut(route) != debt) revert BadRoute();
        uint256 before = _balance(debt);
        MORPHO.flashLoan(debt, debtToCover, abi.encode(collateral, debt, user, route));
        profit = _profit(debt, before, minProfit);
        stage = IDLE;
    }

    // ------------------------------------------------------------------ callbacks

    function onMorphoLiquidate(uint256, bytes calldata data) external {
        if (msg.sender != address(MORPHO) || stage != MORPHO_LIQ) revert BadCaller();
        stage = IN_CALLBACK;
        (address collateral, bytes memory route) = abi.decode(data, (address, bytes));
        _sellAll(collateral, route);
        // Morpho now pulls repaidAssets of the loan token (allowance set once by the owner: approveSpender)
    }

    function onMorphoFlashLoan(uint256 assets, bytes calldata data) external {
        if (msg.sender != address(MORPHO) || stage != AAVE_LIQ) revert BadCaller();
        stage = IN_CALLBACK;
        (address collateral, address debt, address user, bytes memory route) =
            abi.decode(data, (address, address, address, bytes));
        AAVE.liquidationCall(collateral, debt, user, assets, false);
        _sellAll(collateral, route);
        // Morpho now pulls `assets` of the debt token back
    }

    /// Uniswap V3 / Slipstream swap callback: pay the pool we called, once.
    function uniswapV3SwapCallback(int256 amount0Delta, int256 amount1Delta, bytes calldata) external {
        if (msg.sender != expectedPool || msg.sender == address(0)) revert BadCaller();
        expectedPool = address(0);
        uint256 owed = uint256(amount0Delta > 0 ? amount0Delta : amount1Delta);
        _transfer(payToken, msg.sender, owed);
    }

    // ------------------------------------------------------------------ owner

    /// One-time max allowance for the two trusted, immutable protocol contracts only (§3).
    function approveSpender(address token, address spender, uint256 amount) external {
        if (msg.sender != OWNER) revert NotOwner();
        if (spender != address(MORPHO) && spender != address(AAVE)) revert BadSpender();
        _approve(token, spender, 0); // USDT-style tokens: 0 first
        if (amount != 0) _approve(token, spender, amount);
    }

    /// Rescue / profit sweep: any ERC-20 (amount 0 = all) and ETH.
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

    function _enter(uint256 deadline, uint256 s) internal {
        if (msg.sender != BOT) revert NotBot();
        if (block.timestamp > deadline) revert Expired();
        if (stage != IDLE) revert Busy();
        stage = s;
    }

    function _profit(address token, uint256 before, uint256 minProfit) internal view returns (uint256 profit) {
        uint256 afterBal = _balance(token);
        profit = afterBal > before ? afterBal - before : 0;
        if (afterBal < before || profit < minProfit) revert LowProfit(profit, minProfit);
    }

    /// Sells this contract's whole balance of `tokenIn` along `route`. The contract holds no collateral
    /// between txs, so "whole balance" = what was just seized (also handles fee-on-transfer tokens).
    function _sellAll(address tokenIn, bytes memory route) internal {
        uint256 amount = _balance(tokenIn);
        uint256 n = route.length / HOP;
        if (n == 0 || route.length != n * HOP) revert BadRoute();
        for (uint256 i; i < n; ++i) {
            (address pool, uint8 flags, address tokenOut) = _hop(route, i);
            bool zeroForOne = flags & FLAG_ZERO_FOR_ONE != 0;
            if (flags & FLAG_AERO_V2 != 0) {
                uint256 out = IAeroPool(pool).getAmountOut(amount, tokenIn);
                _transfer(tokenIn, pool, amount);
                IAeroPool(pool).swap(zeroForOne ? 0 : out, zeroForOne ? out : 0, address(this), "");
                amount = out;
            } else {
                if (amount > uint256(type(int256).max)) revert BadRoute();
                expectedPool = pool;
                payToken = tokenIn;
                (int256 a0, int256 a1) = ICLPool(pool).swap(
                    address(this),
                    zeroForOne,
                    // forge-lint: disable-next-line(unsafe-typecast)
                    int256(amount), // checked above
                    zeroForOne ? MIN_SQRT_PRICE_LIMIT : MAX_SQRT_PRICE_LIMIT,
                    ""
                );
                if (expectedPool != address(0)) revert BadCaller(); // the pool never asked to be paid
                amount = uint256(-(zeroForOne ? a1 : a0));
            }
            tokenIn = tokenOut;
        }
    }

    function _hop(bytes memory route, uint256 i) internal pure returns (address pool, uint8 flags, address tokenOut) {
        assembly ("memory-safe") {
            let p := add(add(route, 32), mul(i, HOP))
            pool := shr(96, mload(p))
            flags := byte(0, mload(add(p, 20)))
            tokenOut := shr(96, mload(add(p, 21)))
        }
    }

    function _lastTokenOut(bytes calldata route) internal pure returns (address t) {
        if (route.length < HOP) revert BadRoute();
        t = address(bytes20(route[route.length - 20:]));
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
