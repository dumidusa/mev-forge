// SPDX-License-Identifier: UNLICENSED
pragma solidity 0.8.28;

import {MockERC20, _send} from "./Mocks.sol";

interface IHyperCallbacks {
    function uniswapV3SwapCallback(int256, int256, bytes calldata) external;
    function hyperswapV3SwapCallback(int256, int256, bytes calldata) external;
}

/// Exact-input CL pool like MockCLPool, but it calls EITHER callback name (HyperSwap V3 uses its own,
/// OBSERVED in its bytecode). out = in * num / den. mode: 0 honest · 1 asks 1 wei more · 2 calls back twice
/// · 3 never calls back · 4 fills only maxIn.
contract MockCLPoolCb {
    address public immutable token0;
    address public immutable token1;
    uint256 public immutable num;
    uint256 public immutable den;
    bool public immutable hyperswap;
    uint8 public mode;
    uint256 public maxIn = type(uint256).max;
    uint160 internal constant MIN_SQRT_RATIO = 4295128739;
    uint160 internal constant MAX_SQRT_RATIO = 1461446703485210103287273052203988822378723970342;

    constructor(address a, address b, uint256 n, uint256 d, bool hs) {
        (token0, token1) = a < b ? (a, b) : (b, a);
        (num, den, hyperswap) = (n, d, hs);
    }

    function setMode(uint8 m) external {
        mode = m;
    }

    function setMaxIn(uint256 m) external {
        maxIn = m;
    }

    function _cb(int256 a0, int256 a1, bytes calldata data) internal {
        if (hyperswap) IHyperCallbacks(msg.sender).hyperswapV3SwapCallback(a0, a1, data);
        else IHyperCallbacks(msg.sender).uniswapV3SwapCallback(a0, a1, data);
    }

    function swap(address recipient, bool zeroForOne, int256 amountSpecified, uint160 limit, bytes calldata data)
        external
        returns (int256 a0, int256 a1)
    {
        require(amountSpecified > 0, "exact input only");
        require(limit > MIN_SQRT_RATIO && limit < MAX_SQRT_RATIO, "SPL");
        uint256 amountIn = uint256(amountSpecified) > maxIn ? maxIn : uint256(amountSpecified);
        uint256 out = amountIn * num / den;
        (address tin, address tout) = zeroForOne ? (token0, token1) : (token1, token0);
        _send(tout, recipient, out);
        uint256 ask = mode == 1 ? amountIn + 1 : amountIn;
        (a0, a1) = zeroForOne ? (int256(ask), -int256(out)) : (-int256(out), int256(ask));
        uint256 before = MockERC20(tin).balanceOf(address(this));
        if (mode != 3) _cb(a0, a1, data);
        if (mode == 2) _cb(a0, a1, data);
        if (mode != 3) require(MockERC20(tin).balanceOf(address(this)) >= before + ask, "IIA");
    }
}

/// Uniswap V2 pair with the REAL rules (Uniswap/v2-core UniswapV2Pair.swap): input first, then
/// swap(amount0Out, amount1Out, to, data); K check with the 0.3 % fee on the balances after the transfer:
/// (b0·1000 − in0·3)·(b1·1000 − in1·3) ≥ r0·r1·1000². Reserves update (Sync) at the end.
contract MockV2Pair {
    address public immutable token0;
    address public immutable token1;
    uint112 internal reserve0;
    uint112 internal reserve1;

    constructor(address a, address b) {
        (token0, token1) = a < b ? (a, b) : (b, a);
    }

    function sync() public {
        reserve0 = uint112(MockERC20(token0).balanceOf(address(this)));
        reserve1 = uint112(MockERC20(token1).balanceOf(address(this)));
    }

    function getReserves() external view returns (uint112, uint112, uint32) {
        return (reserve0, reserve1, 0);
    }

    function swap(uint256 amount0Out, uint256 amount1Out, address to, bytes calldata) external {
        require(amount0Out > 0 || amount1Out > 0, "UniswapV2: INSUFFICIENT_OUTPUT_AMOUNT");
        require(amount0Out < reserve0 && amount1Out < reserve1, "UniswapV2: INSUFFICIENT_LIQUIDITY");
        if (amount0Out > 0) _send(token0, to, amount0Out);
        if (amount1Out > 0) _send(token1, to, amount1Out);
        uint256 b0 = MockERC20(token0).balanceOf(address(this));
        uint256 b1 = MockERC20(token1).balanceOf(address(this));
        uint256 in0 = b0 > reserve0 - amount0Out ? b0 - (reserve0 - amount0Out) : 0;
        uint256 in1 = b1 > reserve1 - amount1Out ? b1 - (reserve1 - amount1Out) : 0;
        require(in0 > 0 || in1 > 0, "UniswapV2: INSUFFICIENT_INPUT_AMOUNT");
        require((b0 * 1000 - in0 * 3) * (b1 * 1000 - in1 * 3) >= uint256(reserve0) * reserve1 * 1000 ** 2, "UniswapV2: K");
        sync();
    }
}

/// WETH9-like: an ERC-20 whose withdraw() burns and sends ETH with transfer() (2,300-gas stipend, as WETH9.sol).
/// The test must give it ETH (vm.deal) to back the minted balance.
contract MockWETH is MockERC20 {
    constructor() MockERC20("WETH", 18) {}

    function withdraw(uint256 wad) external {
        require(balanceOf[msg.sender] >= wad, "balance");
        balanceOf[msg.sender] -= wad;
        payable(msg.sender).transfer(wad);
    }
}
