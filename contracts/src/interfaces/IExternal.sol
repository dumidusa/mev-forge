// SPDX-License-Identifier: UNLICENSED
pragma solidity 0.8.28;

// Minimal interfaces, each copied from the source (read 2026-10-20).

interface IERC20 {
    function balanceOf(address) external view returns (uint256);
    function transfer(address to, uint256 amount) external returns (bool);
    function approve(address spender, uint256 amount) external returns (bool);
    function allowance(address owner, address spender) external view returns (uint256);
}

/// Uniswap V3 pool (Uniswap/v3-core UniswapV3Pool.sol) and Aerodrome Slipstream CLPool
/// (aerodrome-finance/slipstream contracts/core/CLPool.sol): same swap() and the same
/// callback name uniswapV3SwapCallback (ICLSwapCallback). Output is sent BEFORE the
/// callback; the pool checks its input balance AFTER it.
interface ICLPool {
    function swap(address recipient, bool zeroForOne, int256 amountSpecified, uint160 sqrtPriceLimitX96, bytes calldata data)
        external
        returns (int256 amount0, int256 amount1);
}

/// Aerodrome V2 pool (aerodrome-finance/contracts contracts/Pool.sol): input is sent first,
/// then swap(amount0Out, amount1Out, to, "") checks the curve; getAmountOut includes the fee.
interface IAeroPool {
    function getAmountOut(uint256 amountIn, address tokenIn) external view returns (uint256);
    function swap(uint256 amount0Out, uint256 amount1Out, address to, bytes calldata data) external;
}

/// Aave V3 Pool (aave-dao/aave-v3-origin src/contracts/protocol/pool/Pool.sol): debt is pulled
/// from msg.sender (transferFrom), collateral sent to msg.sender (receiveAToken = false).
interface IAavePool {
    function liquidationCall(address collateralAsset, address debtAsset, address user, uint256 debtToCover, bool receiveAToken)
        external;
}

/// Uniswap V2 pair (Uniswap/v2-core contracts/UniswapV2Pair.sol) and its forks (HyperSwap V2 on HyperEVM:
/// getReserves read by liqbot hyper-arb, fee 30 bps EXACT on 19/19 real swaps, results/73): input is sent
/// first, then swap(amount0Out, amount1Out, to, data) checks K with the 0.3 % fee; empty data = no callback.
interface IUniV2Pair {
    function getReserves() external view returns (uint112 reserve0, uint112 reserve1, uint32 blockTimestampLast);
    function swap(uint256 amount0Out, uint256 amount1Out, address to, bytes calldata data) external;
}

/// WETH9 (Ethereum 0xC02aaA39b223FE8D0A0e5C4F27eAD9083C756Cc2, WETH9.sol): withdraw burns `wad` and sends ETH with
/// `msg.sender.transfer(wad)` = a 2,300-gas stipend (the receiver's receive() must be trivial). Selector 0x2e1a7d4d
/// found in its bytecode (OBSERVED 2026-11-24).
interface IWETH9 {
    function withdraw(uint256 wad) external;
}
