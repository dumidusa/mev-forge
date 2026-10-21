// SPDX-License-Identifier: UNLICENSED
pragma solidity 0.8.28;

import {console} from "forge-std/Test.sol";
import {ReplayBase} from "./ReplayBase.sol";

// W3.5: would a VALIDITY TX have won these real liquidations?
//   A validity tx (Base Cobalt, 2026-09-30) waits in the sequencer on a Chainlink storage predicate and is
//   promoted right after the price update that makes the position liquidatable. Replayed here exactly:
//   fork = state just BEFORE the update tx (all earlier txs of the block applied) -> vm.transact(update)
//   -> our liquidation at once, ahead of the gap_txs the real winner came after.
// Cases: tools/w3_validity_cases.py (same-block, non-SVR liquidations).
// Checks: liquidatable right after the update (else the predicate would never fire) and >= 80 % of those
//   replay with profit > 0. Measures: our NET vs the winner's GROSS, gas (OBSERVED).
// Needs: ALCHEMY_KEY (archive) and test/fixtures/validity.json; skipped without them.
contract ValidityReplayTest is ReplayBase {
    string constant FIXTURE = "test/fixtures/validity.json";
    string constant PROGRESS = "test/fixtures/progress_validity.txt"; // watch it: tail -f

    struct Totals {
        uint256 n;
        uint256 before; // already liquidatable BEFORE the update: a validity tx was not needed
        uint256 ready; // liquidatable right after the update: the predicate fires
        uint256 ok; // replayed with profit
        uint256 profitCents; // USDC-loan cases only
        uint256 grossCents;
    }

    function test_validity() public {
        if (!vm.exists(FIXTURE) || bytes(vm.envOr("ALCHEMY_KEY", string(""))).length == 0) {
            console.log("SKIP: run tools/w3_validity_cases.py first (needs ALCHEMY_KEY)");
            return;
        }
        string memory js = vm.readFile(FIXTURE);
        vm.writeFile(PROGRESS, "validity replay started\n");
        Totals memory t;
        t.n = vm.parseJsonUint(js, ".n");
        console.log(
            "case | market | GROSS at our moment (loan units, EXACT) | our profit | our gas | winner gas | route @ size | winner was N txs after the update"
        );
        Forks memory f;
        for (uint256 i; i < t.n; ++i) {
            Case memory c = _case(js, i);
            string memory k = string.concat(".cases[", vm.toString(i), "]");
            bytes32 update = vm.parseJsonBytes32(js, string.concat(k, ".update"));
            uint256 gap = vm.parseJsonUint(js, string.concat(k, ".gap"));
            bool exact = vm.parseJsonBool(js, string.concat(k, ".updateExact"));

            bool wasLiq = _at(update, c, f, i, t.n);
            if (wasLiq) t.before++;
            if (!_liquidatable(c)) {
                console.log(
                    string.concat(
                        vm.toString(i),
                        " | not liquidatable right after the update",
                        exact ? "" : " (update tx ASSUMED: not the market's own feed?)",
                        " -> the predicate would not fire"
                    )
                );
                continue;
            }
            t.ready++;
            Result memory r = _replay(c);
            if (!r.done) {
                console.log(string.concat(vm.toString(i), " | ", c.market, " | FAILED on every route x size"));
                continue;
            }
            t.ok++;
            if (r.usdc) {
                t.profitCents += r.profit / 1e4;
                t.grossCents += r.gross / 1e4;
            }
            _row(i, c, r);
            console.log(
                string.concat(
                    "   ^ winner came ",
                    vm.toString(gap),
                    " txs after the update",
                    wasLiq ? " (already liquidatable before it)" : ""
                )
            );
        }
        console.log(
            string.concat(
                "W3.5: ",
                vm.toString(t.ready),
                " / ",
                vm.toString(t.n),
                " liquidatable right after the update (",
                vm.toString(t.before),
                " already before it) - replayed with profit: ",
                vm.toString(t.ok)
            )
        );
        console.log(
            string.concat(
                "USDC-loan cases: GROSS $",
                vm.toString(t.grossCents / 100),
                " - our NET after the DEX sale $",
                vm.toString(t.profitCents / 100),
                " = ",
                vm.toString(t.grossCents == 0 ? 0 : t.profitCents * 100 / t.grossCents),
                "% kept (before gas and the validity-tx fee)"
            )
        );
        assertGe(t.ok * 10, t.ready * 8, "at least 80% of the predicate-ready cases must replay with profit");
    }

    struct Forks {
        bytes32 update; // the update tx these forks belong to
        uint256 pre; // untouched: state just before the update
        uint256 post; // the update applied once
        uint256 snap; // clean snapshot of `post`
    }

    /// One fork pair per update tx (several cases share one). Returns whether the borrower was liquidatable
    /// BEFORE the update, and leaves the clean state right after it selected (undoes the previous case).
    function _at(bytes32 update, Case memory c, Forks memory f, uint256 i, uint256 n) internal returns (bool wasLiq) {
        vm.writeLine(
            PROGRESS,
            string.concat("case ", vm.toString(i + 1), " / ", vm.toString(n), update != f.update ? " (new fork)" : "")
        );
        if (update != f.update) {
            f.pre = vm.createFork("base", update);
            f.post = vm.createSelectFork("base", update);
            vm.transact(update); // the Chainlink update, as the sequencer committed it
            f.snap = vm.snapshotState();
            f.update = update;
        }
        vm.selectFork(f.pre);
        wasLiq = _liquidatable(c);
        vm.selectFork(f.post);
        vm.revertToState(f.snap);
    }
}
