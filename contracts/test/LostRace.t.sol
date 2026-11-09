// SPDX-License-Identifier: UNLICENSED
pragma solidity 0.8.28;

import {console, Vm} from "forge-std/Test.sol";
import {ReplayBase} from "./ReplayBase.sol";
import {Liquidator} from "../src/Liquidator.sol";
import {MarketParams} from "../src/interfaces/IMorpho.sol";

// 2026-11-09: what does a LOST race cost us? (sets revert_gas in config/base_modules_w6*.json)
//   fork right BEFORE the winner's tx -> vm.transact(winner's tx): the rival goes first (its own SVR price
//   write included) -> our liquidateMorpho for the same borrower + seize, every account COLD -> it must revert;
//   gas used = execution + 21,000 + calldata (ESTIMATED like ReplayBase: what the reverted tx would pay).
// The runner's worst-case gate prices a plan's possible loss at revert_gas instead of the full 600k ASSUMED.
// Also counts the cases where our tx does NOT revert (a partial rival fill left something): those would pay
//   full gas or even win -> if many, revert_gas must stay higher.
// Needs: BASE_FORK_RPC (archive) and test/fixtures/replays.json (tools/w4_replay_cases.py); skipped without.
contract LostRaceTest is ReplayBase {
    string constant FIXTURE = "test/fixtures/replays.json";

    function test_lostRaceGas() public {
        if (!vm.exists(FIXTURE) || bytes(vm.envOr("BASE_FORK_RPC", string(""))).length == 0) {
            console.log("SKIP: needs BASE_FORK_RPC (archive) + test/fixtures/replays.json (tools/w4_replay_cases.py)");
            return;
        }
        string memory js = vm.readFile(FIXTURE);
        uint256 n = vm.parseJsonUint(js, ".n");
        uint256 max = vm.envOr("LOST_RACE_CASES", uint256(15)); // each case = 1 fork + 1 tx replay
        if (n > max) n = max;
        uint256[] memory gas = new uint256[](n);
        uint256 reverted;
        uint256 notReverted;
        bytes32 lastTx;
        console.log("case | market | our gas when we LOSE (tx est., cold) | winner gas | how it reverted");
        for (uint256 i; i < n; ++i) {
            Case memory c = _case(js, i);
            if (c.tx == lastTx) continue; // one case per winner tx (a batch replayed once is enough)
            lastTx = c.tx;
            vm.createSelectFork("base", c.tx);
            vm.transact(c.tx); // the rival wins first
            (Liquidator liq, MarketParams memory mp) = _setup(c);
            bytes memory cd = abi.encodeCall(
                Liquidator.liquidateMorpho, (mp, c.borrower, c.seized, 0, 1, block.timestamp, c.routes[0])
            );
            _coolAll(mp, address(liq), cd);
            uint256 g = gasleft();
            (bool ok, bytes memory err) = address(liq).call(cd);
            g = g - gasleft() + 21_000 + _calldataGas(cd);
            if (ok) {
                notReverted++;
                console.log(string.concat(vm.toString(i), " | ", c.market, " | ", vm.toString(g), " | ",
                    vm.toString(c.winnerGas), " | DID NOT REVERT (partial rival fill?)"));
                continue;
            }
            gas[reverted++] = g;
            console.log(string.concat(vm.toString(i), " | ", c.market, " | ", vm.toString(g), " | ",
                vm.toString(c.winnerGas), " | ", _reason(err)));
        }
        uint256 p90 = _pct(gas, reverted, 90);
        console.log(string.concat("LOST RACE gas: n ", vm.toString(reverted), " median ", vm.toString(_median(gas, reverted)),
            " p90 ", vm.toString(p90), " max ", vm.toString(_pct(gas, reverted, 100)), " - did not revert: ",
            vm.toString(notReverted)));
        console.log("-> set revert_gas = p90 rounded UP to the next 10,000 (OBSERVED on these cases)");
        assertGt(reverted, 0, "no lost race measured");
    }

    /// every account + slot our tx touches starts COLD, like a real tx (EIP-2929): one recorded dry call
    /// (state reverted after it) lists them all - Morpho, tokens, the oracle AND its feeds, IRM, pools
    function _coolAll(MarketParams memory mp, address liq, bytes memory cd) internal {
        uint256 snap = vm.snapshotState();
        vm.startStateDiffRecording();
        (bool ok,) = liq.call(cd);
        ok; // the dry call only lists accesses
        Vm.AccountAccess[] memory acc = vm.stopAndReturnStateDiff();
        vm.revertToState(snap);
        vm.deleteStateSnapshot(snap);
        for (uint256 j; j < acc.length; ++j) {
            vm.cool(acc[j].account);
            for (uint256 k; k < acc[j].storageAccesses.length; ++k) {
                vm.cool(acc[j].storageAccesses[k].account);
            }
        }
        vm.cool(address(MORPHO));
        vm.cool(mp.loanToken);
        vm.cool(mp.collateralToken);
    }

    function _pct(uint256[] memory a, uint256 n, uint256 q) internal pure returns (uint256) {
        if (n == 0) return 0;
        _median(a, n); // sorts a[0..n)
        uint256 k = (n - 1) * q / 100;
        return a[k];
    }
}
