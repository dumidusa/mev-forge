// SPDX-License-Identifier: MIT
pragma solidity 0.8.28;

/// W5.1b(c) Base Sepolia end-to-end test target - TEST ONLY, never on mainnet.
/// slot 0 = flag (what the parked validity tx watches), slot 1 = hits.
/// Anyone may set the flag: it guards nothing.
contract Flag {
    uint256 public flag; // slot 0
    uint256 public hits; // slot 1

    event Hit(uint256 flag, uint256 blockNumber);

    function set(uint256 v) external {
        flag = v;
    }

    /// The parked tx calls this; it only succeeds once the flag is 1 (= the predicate was true for real).
    function hit() external {
        require(flag == 1, "flag");
        ++hits;
        emit Hit(flag, block.number);
    }
}
