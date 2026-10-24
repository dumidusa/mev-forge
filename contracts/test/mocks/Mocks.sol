// SPDX-License-Identifier: UNLICENSED
pragma solidity 0.8.28;

import {MarketParams} from "../../src/interfaces/IMorpho.sol";

/// Test doubles that follow the REAL call order of each protocol (sources in src/interfaces):
/// Morpho sends collateral before the callback and pulls the loan token after it; CL pools send
/// output before the callback and check their input balance after it; Aerodrome V2 needs the
/// input first. Prices are fixed ratios (num/den) so expected numbers are easy to hand-compute.

contract MockERC20 {
    string public name;
    uint8 public immutable decimals;
    mapping(address => uint256) public balanceOf;
    mapping(address => mapping(address => uint256)) public allowance;
    uint256 public feeBps; // fee-on-transfer (burned)
    bool public noReturn; // USDT style: transfer/approve return nothing, approve needs 0 first
    address public hook; // called on every transfer (reentrancy test)

    constructor(string memory n, uint8 d) {
        name = n;
        decimals = d;
    }

    function mint(address to, uint256 a) external {
        balanceOf[to] += a;
    }

    function setFee(uint256 bps) external {
        feeBps = bps;
    }

    function setNoReturn(bool v) external {
        noReturn = v;
    }

    bool public returnFalse; // a token that says "false" instead of reverting

    function setReturnFalse(bool v) external {
        returnFalse = v;
    }

    function setHook(address h) external {
        hook = h;
    }

    function _move(address from, address to, uint256 a) internal {
        require(balanceOf[from] >= a, "balance");
        balanceOf[from] -= a;
        balanceOf[to] += a - a * feeBps / 10_000;
        if (hook != address(0)) Hook(hook).onTransfer();
    }

    function transfer(address to, uint256 a) external returns (bool) {
        if (returnFalse) return false;
        _move(msg.sender, to, a);
        if (noReturn) assembly { return(0, 0) }
        return true;
    }

    function transferFrom(address from, address to, uint256 a) external returns (bool) {
        uint256 al = allowance[from][msg.sender];
        require(al >= a, "allowance");
        if (al != type(uint256).max) allowance[from][msg.sender] = al - a;
        _move(from, to, a);
        if (noReturn) assembly { return(0, 0) }
        return true;
    }

    function approve(address s, uint256 a) external returns (bool) {
        if (noReturn) require(a == 0 || allowance[msg.sender][s] == 0, "approve from non-zero");
        allowance[msg.sender][s] = a;
        if (noReturn) assembly { return(0, 0) }
        return true;
    }
}


/// Mocks move tokens like the real protocols (SafeTransferLib): they accept tokens that return nothing.
function _send(address token, address to, uint256 a) {
    (bool ok, bytes memory r) = token.call(abi.encodeWithSignature("transfer(address,uint256)", to, a));
    if (!ok) assembly { revert(add(r, 32), mload(r)) } // keep the inner reason
    require(r.length == 0 || abi.decode(r, (bool)), "transfer failed");
}

function _pull(address token, address from, address to, uint256 a) {
    (bool ok, bytes memory r) = token.call(abi.encodeWithSignature("transferFrom(address,address,uint256)", from, to, a));
    if (!ok) assembly { revert(add(r, 32), mload(r)) } // keep the token's own reason ("balance", "allowance")
    require(r.length == 0 || abi.decode(r, (bool)), "transferFrom failed");
}

interface Hook {
    function onTransfer() external;
}

interface ILiqCallback {
    function onMorphoLiquidate(uint256, bytes calldata) external;
    function onMorphoFlashLoan(uint256, bytes calldata) external;
}

interface ISwapCallback {
    function uniswapV3SwapCallback(int256, int256, bytes calldata) external;
}

/// repaidAssets = seized * repayNum / repayDen (rounded up, like Morpho); healthy borrowers revert.
contract MockMorpho {
    uint256 public repayNum = 1;
    uint256 public repayDen = 1;
    mapping(address => bool) public healthy;

    function setRepay(uint256 num, uint256 den) external {
        repayNum = num;
        repayDen = den;
    }

    function setHealthy(address b, bool h) external {
        healthy[b] = h;
    }

    function liquidate(MarketParams memory mp, address borrower, uint256 seized, uint256 repaidShares, bytes memory data)
        external
        returns (uint256, uint256)
    {
        require((seized == 0) != (repaidShares == 0), "inconsistent input");
        require(!healthy[borrower], "position is healthy");
        if (seized == 0) seized = repaidShares; // shares mode: 1 share = 1 collateral unit in this mock
        uint256 repaid = (seized * repayNum + repayDen - 1) / repayDen;
        _send(mp.collateralToken, msg.sender, seized);
        if (data.length > 0) ILiqCallback(msg.sender).onMorphoLiquidate(repaid, data);
        _pull(mp.loanToken, msg.sender, address(this), repaid);
        return (seized, repaid);
    }

    function flashLoan(address token, uint256 assets, bytes calldata data) external {
        require(assets != 0, "zero assets");
        _send(token, msg.sender, assets);
        ILiqCallback(msg.sender).onMorphoFlashLoan(assets, data);
        _pull(token, msg.sender, address(this), assets);
    }
}

/// Exact-input CL pool: out = in * num / den (down). mode: 0 honest · 1 asks 1 wei more · 2 calls back twice
/// · 3 never calls back (gives output for free).
contract MockCLPool {
    address public immutable token0;
    address public immutable token1;
    uint256 public num;
    uint256 public den;
    uint8 public mode;

    constructor(address a, address b, uint256 n, uint256 d) {
        (token0, token1) = a < b ? (a, b) : (b, a); // pools sort their tokens
        (num, den) = (n, d);
    }

    function setMode(uint8 m) external {
        mode = m;
    }

    // TickMath bounds (Uniswap/v3-core, Slipstream): the limit must be strictly inside them ("SPL")
    uint160 internal constant MIN_SQRT_RATIO = 4295128739;
    uint160 internal constant MAX_SQRT_RATIO = 1461446703485210103287273052203988822378723970342;
    uint256 public maxIn = type(uint256).max; // liquidity: takes at most this much input (partial fill)

    function setMaxIn(uint256 m) external {
        maxIn = m;
    }

    function swap(address recipient, bool zeroForOne, int256 amountSpecified, uint160 limit, bytes calldata data)
        external
        returns (int256 a0, int256 a1)
    {
        require(amountSpecified > 0, "exact input only");
        require(limit > MIN_SQRT_RATIO && limit < MAX_SQRT_RATIO, "SPL");
        if (uint256(amountSpecified) > maxIn) amountSpecified = int256(maxIn);
        uint256 amountIn = uint256(amountSpecified);
        uint256 out = amountIn * num / den;
        (address tin, address tout) = zeroForOne ? (token0, token1) : (token1, token0);
        _send(tout, recipient, out);
        uint256 ask = mode == 1 ? amountIn + 1 : amountIn;
        (a0, a1) = zeroForOne ? (int256(ask), -int256(out)) : (-int256(out), int256(ask));
        uint256 before = MockERC20(tin).balanceOf(address(this));
        if (mode != 3) ISwapCallback(msg.sender).uniswapV3SwapCallback(a0, a1, data);
        if (mode == 2) ISwapCallback(msg.sender).uniswapV3SwapCallback(a0, a1, data);
        if (mode != 3) require(MockERC20(tin).balanceOf(address(this)) >= before + ask, "IIA");
    }
}

/// Aerodrome V2 style: input first, then swap(amount0Out, amount1Out, to, data).
contract MockAeroPool {
    address public immutable token0;
    address public immutable token1;
    uint256 public num;
    uint256 public den;
    uint256 public reserve0;
    uint256 public reserve1;

    constructor(address a, address b, uint256 n, uint256 d) {
        (token0, token1) = a < b ? (a, b) : (b, a); // pools sort their tokens
        (num, den) = (n, d);
    }

    function sync() public {
        reserve0 = MockERC20(token0).balanceOf(address(this));
        reserve1 = MockERC20(token1).balanceOf(address(this));
    }

    function getAmountOut(uint256 amountIn, address tokenIn) external view returns (uint256) {
        require(tokenIn == token0 || tokenIn == token1, "token");
        return amountIn * num / den;
    }

    function swap(uint256 amount0Out, uint256 amount1Out, address to, bytes calldata) external {
        require((amount0Out == 0) != (amount1Out == 0), "one side");
        uint256 in0 = MockERC20(token0).balanceOf(address(this)) - reserve0;
        uint256 in1 = MockERC20(token1).balanceOf(address(this)) - reserve1;
        if (amount1Out > 0) require(in0 * num / den >= amount1Out, "K");
        else require(in1 * num / den >= amount0Out, "K");
        if (amount0Out > 0) _send(token0, to, amount0Out);
        if (amount1Out > 0) _send(token1, to, amount1Out);
        sync();
    }
}

/// Aave liquidationCall: covers min(debtToCover, cap), pulls that much debt, sends collateral = covered * num / den.
contract MockAave {
    uint256 public cap = type(uint256).max;
    uint256 public num = 1;
    uint256 public den = 1;

    function set(uint256 c, uint256 n, uint256 d) external {
        (cap, num, den) = (c, n, d);
    }

    function liquidationCall(address collateral, address debt, address, uint256 debtToCover, bool receiveAToken) external {
        require(!receiveAToken, "aToken");
        uint256 covered = debtToCover < cap ? debtToCover : cap;
        _pull(debt, msg.sender, address(this), covered);
        _send(collateral, msg.sender, covered * num / den);
    }
}
