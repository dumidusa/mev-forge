// SPDX-License-Identifier: MIT
pragma solidity 0.8.28;

/// TEST ONLY (`liqbot validity-race`, docs/VALIDITY_E2E.md "Race test"): one liquidation race in miniature.
///   slot 0 pos   = the "position word": 1 = open, 0 = taken          (Morpho: borrowShares | collateral)
///   slot 1 gate  = the "price update" every racer waits for          (Chainlink: s_transmissions[r+1])
///   slot 2 takes = how many take() calls succeeded
/// Two wallets park take() as validity txs on {gate == 1, pos == 1}; a third opens the gate. The first take() flips
/// pos to 0, so the second racer's predicate is false: is it then NOT included ($0), or included and reverted (gas)?
/// Anyone may call anything: it guards nothing and holds nothing.
contract Race {
    uint256 public pos; // slot 0
    uint256 public gate; // slot 1
    uint256 public takes; // slot 2

    event Took(address indexed by, uint256 blockNumber);

    /// a new race: the position is open, the gate is closed
    function open() external {
        pos = 1;
        gate = 0;
    }

    function setGate(uint256 v) external {
        gate = v;
    }

    /// what each racer's tx calls: succeeds only for the first one after the gate opened
    function take() external {
        require(pos == 1, "taken");
        require(gate == 1, "gate");
        pos = 0;
        ++takes;
        emit Took(msg.sender, block.number);
    }
}
