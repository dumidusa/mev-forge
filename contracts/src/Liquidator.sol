// SPDX-License-Identifier: UNLICENSED
pragma solidity 0.8.28;

import {IMorpho, IMorphoLiquidateCallback, IMorphoFlashLoanCallback, MarketParams} from "./interfaces/IMorpho.sol";
import {IERC20, ICLPool, IAeroPool, IAavePool} from "./interfaces/IExternal.sol";

/// @notice Executes liquidations decided off-chain by liqbot (DEFI_CONTRACT_GUIDELINES §1: it only executes).
///
///   liquidateMorpho:  Morpho.liquidate ──► collateral arrives ──► onMorphoLiquidate: sell it (route)
///                     ──► Morpho pulls repaidAssets ──► profit = loan-token balance after − before ≥ minProfit
///                     ──► profit sent to OWNER (the contract keeps nothing)
///   liquidateAave:    Morpho.flashLoan(debt) ──► onMorphoFlashLoan: Aave.liquidationCall, sell collateral
///                     ──► Morpho pulls the loan back ──► same profit check, profit to OWNER
///
/// Safety (§1-§3): only BOT may start; callbacks only from MORPHO / the pool we are calling, and only
/// while our own call runs (transient `stage`); only the collateral THIS call received is sold; a CL pool
/// must take exactly what we offer (no partial fill); profit goes to OWNER in the same tx, so a leaked bot
/// key or a bad route can never reach saved funds (fresh-eyes review 2026-10-20, findings 2 + 3).
contract Liquidator is IMorphoLiquidateCallback, IMorphoFlashLoanCallback {
    IMorpho public immutable MORPHO;
    IAavePool public immutable AAVE;
    address public immutable OWNER;
    address public immutable BOT;

    // "No price limit" for an exact-input swap: TickMath MIN_SQRT_RATIO + 1 / MAX_SQRT_RATIO - 1.
    // EXACT from Uniswap/v3-core and aerodrome-finance/slipstream libraries/TickMath.sol (read 2026-10-20):
    // MIN_SQRT_RATIO = 4295128739, MAX_SQRT_RATIO = 1461446703485210103287273052203988822378723970342.
    uint160 internal constant MIN_SQRT_PRICE_LIMIT = 4295128740;
    uint160 internal constant MAX_SQRT_PRICE_LIMIT = 1461446703485210103287273052203988822378723970341;

    // route: hops of 41 bytes = pool (20) | flags (1) | tokenOut (20). The swap direction is NOT taken from
    // the route: pools sort their tokens, so tokenIn is token0 exactly when tokenIn < tokenOut.
    uint256 internal constant HOP = 41;
    uint8 internal constant FLAG_AERO_V2 = 2; // Aerodrome V2 pool; else a Uniswap V3 / Slipstream CL pool

    // transient: reset by the EVM after every tx, so nothing can be left "open" between txs
    uint256 internal transient stage; // 0 idle · 1 in liquidateMorpho · 2 in liquidateAave · 3 callback running
    address internal transient collToken; // collateral of the running liquidation
    uint256 internal transient collBefore; // our collateral balance before it (only the difference is sold)
    address internal transient aaveDebt;
    address internal transient aaveUser;
    address internal transient expectedPool; // the CL pool whose swap callback we wait for
    address internal transient payToken; // what that callback must pay
    uint256 internal transient payMax; // and at most how much (= the amount we offered)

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
    error PartialFill();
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
        _checkRoute(route, mp.loanToken);
        uint256 before = _balance(mp.loanToken);
        collToken = mp.collateralToken;
        collBefore = _balance(mp.collateralToken);
        MORPHO.liquidate(mp, borrower, seizedAssets, repaidShares, route);
        profit = _payOut(mp.loanToken, before, minProfit);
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
        _checkRoute(route, debt);
        uint256 before = _balance(debt);
        (collToken, aaveDebt, aaveUser) = (collateral, debt, user);
        collBefore = _balance(collateral);
        MORPHO.flashLoan(debt, debtToCover, route);
        profit = _payOut(debt, before, minProfit);
        stage = IDLE;
    }

    // ------------------------------------------------------------------ callbacks

    function onMorphoLiquidate(uint256, bytes calldata route) external {
        if (msg.sender != address(MORPHO) || stage != MORPHO_LIQ) revert BadCaller();
        stage = IN_CALLBACK;
        _sellNew(route);
        // Morpho now pulls repaidAssets of the loan token (allowance set once by the owner: approveSpender)
    }

    function onMorphoFlashLoan(uint256 assets, bytes calldata route) external {
        if (msg.sender != address(MORPHO) || stage != AAVE_LIQ) revert BadCaller();
        stage = IN_CALLBACK;
        AAVE.liquidationCall(collToken, aaveDebt, aaveUser, assets, false);
        _sellNew(route);
        // Morpho now pulls `assets` of the debt token back
    }

    /// Uniswap V3 / Slipstream swap callback: pay the pool we called, once, at most what we offered.
    function uniswapV3SwapCallback(int256 amount0Delta, int256 amount1Delta, bytes calldata) external {
        if (msg.sender != expectedPool || msg.sender == address(0)) revert BadCaller();
        expectedPool = address(0);
        uint256 owed = uint256(amount0Delta > 0 ? amount0Delta : amount1Delta);
        if (owed > payMax) revert PartialFill();
        _transfer(payToken, msg.sender, owed);
    }

    // ------------------------------------------------------------------ owner

    /// One-time max allowance for the two protocol contracts only (§3). The contract holds no funds
    /// between txs, so an allowance can never reach saved money.
    function approveSpender(address token, address spender, uint256 amount) external {
        if (msg.sender != OWNER) revert NotOwner();
        if (spender != address(MORPHO) && spender != address(AAVE)) revert BadSpender();
        _approve(token, spender, 0); // USDT-style tokens: 0 first
        if (amount != 0) _approve(token, spender, amount);
    }

    /// Rescue: any ERC-20 (amount 0 = all) and ETH sent here by mistake.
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

    function _checkRoute(bytes calldata route, address finalToken) internal pure {
        uint256 n = route.length / HOP;
        if (n == 0 || route.length != n * HOP || address(bytes20(route[route.length - 20:])) != finalToken) {
            revert BadRoute();
        }
    }

    /// profit = balance after − before ≥ minProfit, sent to OWNER now (§1: the contract keeps nothing).
    function _payOut(address token, uint256 before, uint256 minProfit) internal returns (uint256 profit) {
        uint256 afterBal = _balance(token);
        profit = afterBal > before ? afterBal - before : 0;
        if (afterBal < before || profit < minProfit) revert LowProfit(profit, minProfit);
        if (profit != 0) _transfer(token, OWNER, profit);
    }

    /// Sells exactly the collateral this liquidation brought in (balance now − balance before; also right
    /// for fee-on-transfer tokens), along `route`.
    function _sellNew(bytes calldata route) internal {
        address tokenIn = collToken;
        uint256 amount = _balance(tokenIn) - collBefore;
        uint256 n = route.length / HOP;
        for (uint256 i; i < n; ++i) {
            uint256 at = i * HOP;
            address pool = address(bytes20(route[at:at + 20]));
            uint8 flags = uint8(route[at + 20]);
            address tokenOut = address(bytes20(route[at + 21:at + HOP]));
            bool zeroForOne = tokenIn < tokenOut;
            if (flags & FLAG_AERO_V2 != 0) {
                uint256 out = IAeroPool(pool).getAmountOut(amount, tokenIn);
                _transfer(tokenIn, pool, amount);
                IAeroPool(pool).swap(zeroForOne ? 0 : out, zeroForOne ? out : 0, address(this), "");
                amount = out;
            } else {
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
                if (paid != int256(amount)) revert PartialFill(); // ran out of liquidity: collateral would stay here
                amount = uint256(-got);
            }
            tokenIn = tokenOut;
        }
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
