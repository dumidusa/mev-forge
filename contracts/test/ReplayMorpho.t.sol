// SPDX-License-Identifier: UNLICENSED
pragma solidity 0.8.28;

import {console} from "forge-std/Test.sol";
import {ReplayBase} from "./ReplayBase.sol";
import {IOracle} from "../src/interfaces/IMorpho.sol";

// W4 + W3.3/W3.2: replay REAL past Morpho liquidations on Base with our contract.
//   fork = the chain state right BEFORE the winner's tx (createSelectFork(txHash) replays the block up
//   to it, so a same-block price update is already in) -> we liquidate the same borrower for the same
//   seizedAssets and sell the collateral on the best of 3 routes (tools/w4_replay_cases.py).
// Checks: Morpho takes EXACTLY the winner's repaidAssets (same state, same math) and our profit > 0.
// W3.2 best size: every route is tried at 100 / 50 / 25 % of the winner's seizedAssets (a big seize can
//   be too much for one DEX route, profit is concave in size); the best profit wins.
// Measures: our profit (loan token) vs the GROSS bonus, our gas vs the winner's (OBSERVED).
// Needs: ALCHEMY_KEY (archive) and test/fixtures/replays.json; skipped without them.
contract ReplayMorphoTest is ReplayBase {
    string constant FIXTURE = "test/fixtures/replays.json";
    string constant PROGRESS = "test/fixtures/progress.txt"; // watch it: tail -f test/fixtures/progress.txt

    struct Totals {
        uint256 n;
        uint256 ok;
        uint256 exact;
        uint256 full; // replayed at 100 % size (the exact-repaid check applies to these)
        uint256 smaller; // best at 50 / 25 % (W3.2)
        uint256 profitCents; // USDC-loan cases only
        uint256 bonusCents;
        uint256 grossCents; // USDC-loan cases, EXACT per case
    }

    function test_replay() public {
        if (!vm.exists(FIXTURE) || bytes(vm.envOr("ALCHEMY_KEY", string(""))).length == 0) {
            console.log("SKIP: run tools/w4_replay_cases.py first (needs ALCHEMY_KEY)");
            return;
        }
        string memory js = vm.readFile(FIXTURE);
        vm.writeFile(PROGRESS, "replay started\n");
        Totals memory t;
        t.n = vm.parseJsonUint(js, ".n");
        uint256[] memory ours = new uint256[](t.n);
        uint256[] memory theirs = new uint256[](t.n);
        console.log(
            "case | market | GROSS (loan units, EXACT) | our profit (loan units) | our gas (tx est., cold) | winner gas (tx / liqs in it) | route @ size"
        );
        Forks memory f;
        for (uint256 i; i < t.n; ++i) {
            Case memory c = _case(js, i);
            _prepare(c, f);
            _health(c);
            Result memory r = _replay(c);
            vm.writeLine(
                PROGRESS,
                string.concat(
                    vm.toString(i + 1),
                    " / ",
                    vm.toString(t.n),
                    "  ",
                    r.done ? "ok" : "failed",
                    r.done && !r.repaidExact ? " (repaid differs: state changed earlier in the block)" : ""
                )
            );
            if (!r.done) {
                console.log(string.concat(vm.toString(i), " | ", c.market, " | FAILED on every route"));
                continue;
            }
            ours[t.ok] = r.gasTx;
            theirs[t.ok] = c.winnerGas;
            t.ok++;
            if (r.pct != 100) {
                t.smaller++;
            } else if (r.repaidExact) {
                (t.full, t.exact) = (t.full + 1, t.exact + 1);
            } else {
                t.full++;
                console.log(
                    string.concat(
                        "   case ",
                        vm.toString(i),
                        ": repaid differs (a tx earlier in block ",
                        vm.toString(c.block_),
                        " changed the position)"
                    )
                );
            }
            t.bonusCents += c.bonusUsd100;
            if (r.usdc) {
                t.profitCents += r.profit / 1e4;
                t.grossCents += r.gross / 1e4;
            }
            _row(i, c, r);
        }
        console.log(
            string.concat(
                "replayed ",
                vm.toString(t.ok),
                " / ",
                vm.toString(t.n),
                " - at 100% size: ",
                vm.toString(t.full),
                " (repaid == winner's: ",
                vm.toString(t.exact),
                ") - best at a smaller size (W3.2): ",
                vm.toString(t.smaller)
            )
        );
        console.log(
            string.concat(
                "USDC-loan cases: GROSS bonus $",
                vm.toString(t.grossCents / 100),
                " (EXACT, per case) - our NET after the DEX sale $",
                vm.toString(t.profitCents / 100),
                " = ",
                vm.toString(t.grossCents == 0 ? 0 : t.profitCents * 100 / t.grossCents),
                "% kept (before gas)"
            )
        );
        console.log(
            string.concat(
                "median gas: ours ", vm.toString(_median(ours, t.ok)), " - winners ", vm.toString(_median(theirs, t.ok))
            )
        );
        assertGe(
            t.exact * 10, t.full * 8, "Morpho must take exactly the winner's repaidAssets in >= 80% of full-size cases"
        );
        assertGe(t.ok * 10, t.n * 8, "at least 80% of cases must replay");
    }

    struct Forks {
        bytes32 tx; // the tx the forks below belong to
        uint256 end; // fork at the END of the winner's block
        uint256 pre; // fork right BEFORE the winner's tx
        uint256 base; // clean snapshot of `pre`
    }

    /// The price the winner liquidated at: its own tx writes it (Chainlink SVR secondary report,
    /// SecondaryRoundIdUpdated as its first log - tools/w4_inspect_tx.py, 2026-10-21), so read the oracle
    /// at the END of the block, then go to the state right BEFORE the winner's tx and mock that price.
    /// One fork pair per tx: several cases of the same tx (a bot liquidating many borrowers at once) reuse
    /// it (revert to the clean snapshot); the price mock is set per case (markets differ).
    function _prepare(Case memory c, Forks memory f) internal {
        if (c.tx != f.tx) {
            f.end = vm.createFork("base", c.block_);
            f.pre = vm.createSelectFork("base", c.tx);
            f.base = vm.snapshotState();
            f.tx = c.tx;
        }
        vm.clearMockedCalls();
        (,, address oracle_,,) = MORPHO.idToMarketParams(c.id);
        vm.selectFork(f.end);
        uint256 pWinner = IOracle(oracle_).price();
        vm.selectFork(f.pre);
        vm.revertToState(f.base); // the pre-winner state, clean (undoes the previous case)
        uint256 pBefore = IOracle(oracle_).price();
        if (pWinner != pBefore) {
            vm.mockCall(oracle_, abi.encodeWithSelector(IOracle.price.selector), abi.encode(pWinner));
        }
        console.log(
            string.concat(
                "   oracle before the winner's tx ",
                vm.toString(pBefore),
                " - after its block ",
                vm.toString(pWinner),
                pWinner != pBefore ? " (SVR: price set inside the winner's tx, used here)" : ""
            )
        );
    }
}
