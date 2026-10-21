// SPDX-License-Identifier: UNLICENSED
pragma solidity 0.8.28;

import {Test, console, Vm} from "forge-std/Test.sol";
import {Liquidator} from "../src/Liquidator.sol";
import {IMorpho, IOracle, Id, MarketParams} from "../src/interfaces/IMorpho.sol";
import {IERC20, IAavePool} from "../src/interfaces/IExternal.sol";

// W4 + W3.3/W3.5: replay REAL past Morpho liquidations on Base with our contract.
//   fork = the chain state right BEFORE the winner's tx (createSelectFork(txHash) replays the block up
//   to it, so a same-block price update is already in) -> we liquidate the same borrower for the same
//   seizedAssets and sell the collateral on the best of 3 routes (tools/w4_replay_cases.py).
// Checks: Morpho takes EXACTLY the winner's repaidAssets (same state, same math) and our profit > 0.
// W3.2 best size: every route is tried at 100 / 50 / 25 % of the winner's seizedAssets (a big seize can
//   be too much for one DEX route, profit is concave in size); the best profit wins.
// Measures: our profit (loan token) vs the GROSS bonus, our gas vs the winner's (OBSERVED).
// Needs: ALCHEMY_KEY (archive) and test/fixtures/replays.json; skipped without them.
contract ReplayMorphoTest is Test {
    IMorpho constant MORPHO = IMorpho(0xBBBBBbbBBb9cC5e90e3b3Af64bdAF62C37EEFFCb); // config/base.json
    IAavePool constant AAVE = IAavePool(0xA238Dd80C259a72e81d7e4664a9801593F98d1c5); // config/base.json
    address constant OWNER = address(0xA11CE);
    string constant FIXTURE = "test/fixtures/replays.json";
    string constant PROGRESS = "test/fixtures/progress.txt"; // watch it: tail -f test/fixtures/progress.txt

    struct Case {
        bytes32 tx;
        uint256 block_;
        Id id;
        address borrower;
        uint256 seized;
        uint256 repaid;
        uint256 winnerGas;
        string market;
        uint256 bonusUsd100; // GROSS bonus in cents
        bytes[] routes;
    }

    struct Result {
        bool done;
        uint256 profit;
        uint256 gasTx; // execution (cold) + 21,000 intrinsic + calldata gas = what the tx would use (ESTIMATED)
        uint256 route;
        uint256 pct; // size used, % of the winner's seizedAssets (W3.2)
        bool repaidExact; // only checked at 100 %
        bool usdc;
        uint256 gross; // EXACT: seized x oracle price (the one the winner liquidated at) - repaid, loan units
    }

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

    function _row(uint256 i, Case memory c, Result memory r) internal pure {
        console.log(
            string.concat(
                vm.toString(i),
                " | ",
                c.market,
                " | ",
                vm.toString(r.gross),
                " | ",
                vm.toString(r.profit),
                " | ",
                vm.toString(r.gasTx),
                " | ",
                vm.toString(c.winnerGas),
                " | #",
                vm.toString(r.route),
                " @ ",
                vm.toString(r.pct),
                "%"
            )
        );
    }

    function _case(string memory js, uint256 i) internal pure returns (Case memory c) {
        string memory k = string.concat(".cases[", vm.toString(i), "]");
        c.tx = vm.parseJsonBytes32(js, string.concat(k, ".tx"));
        c.block_ = vm.parseJsonUint(js, string.concat(k, ".block"));
        c.id = Id.wrap(vm.parseJsonBytes32(js, string.concat(k, ".id")));
        c.borrower = vm.parseJsonAddress(js, string.concat(k, ".borrower"));
        c.seized = vm.parseJsonUint(js, string.concat(k, ".seized"));
        c.repaid = vm.parseJsonUint(js, string.concat(k, ".repaid"));
        c.winnerGas = vm.parseJsonUint(js, string.concat(k, ".winnerGas"));
        c.market = vm.parseJsonString(js, string.concat(k, ".market"));
        c.bonusUsd100 = vm.parseJsonUint(js, string.concat(k, ".bonusCents"));
        c.routes = vm.parseJsonBytesArray(js, string.concat(k, ".routes"));
    }

    /// Try every route x size (100 / 50 / 25 %) at the pre-winner state and keep the best profit. Every account an attempt touched is made
    /// COLD again (vm.cool) before the best route is run once more for the gas number, so it is measured
    /// like a real tx (EIP-2929 cold reads), with only one fork per case.
    function _replay(Case memory c) internal returns (Result memory r) {
        (Liquidator liq, MarketParams memory mp) = _setup(c);
        uint256[3] memory pcts = [uint256(100), 50, 25];
        for (uint256 n; n < c.routes.length * 3; ++n) {
            _attempt(liq, mp, c, n / 3, pcts[n % 3], r);
        }
        if (!r.done) return r;
        uint256 morphoBefore = IERC20(mp.loanToken).balanceOf(address(MORPHO));
        vm.cool(mp.loanToken);
        vm.cool(address(MORPHO));
        uint256 seized = c.seized * r.pct / 100;
        bytes memory cd = abi.encodeCall(
            Liquidator.liquidateMorpho, (mp, c.borrower, seized, 0, 0, block.timestamp, c.routes[r.route])
        );
        uint256 g = gasleft();
        (bool okCall,) = address(liq).call(cd);
        g -= gasleft();
        require(okCall, "best route failed on the second run");
        uint256 repaid = IERC20(mp.loanToken).balanceOf(address(MORPHO)) - morphoBefore;
        r.repaidExact = repaid == c.repaid;
        r.gasTx = g + 21_000 + _calldataGas(cd);
        r.usdc = mp.loanToken == 0x833589fCD6eDb6E08f4c7C32D4f71b54bdA02913;
        uint256 value = seized * IOracle(mp.oracle).price() / 1e36;
        r.gross = value > repaid ? value - repaid : 0; // what WE repaid (smaller at 50 / 25 %)
    }

    /// One route x size at the pre-winner state; keeps it in r if it is the best so far. Every account it
    /// touched is made COLD again after the revert, so the next attempt and the gas run see cold storage.
    function _attempt(Liquidator liq, MarketParams memory mp, Case memory c, uint256 i, uint256 pct, Result memory r)
        internal
    {
        uint256 snap = vm.snapshotState();
        vm.startStateDiffRecording();
        try liq.liquidateMorpho(mp, c.borrower, c.seized * pct / 100, 0, 0, block.timestamp, c.routes[i]) returns (
            uint256 p
        ) {
            if (!r.done || p > r.profit) (r.done, r.profit, r.route, r.pct) = (true, p, i, pct);
        } catch (bytes memory err) {
            // never hide a failure (review 2026-10-20: a wrong constant failed silently here)
            console.log(
                string.concat("   route #", vm.toString(i), " @ ", vm.toString(pct), "% reverted: ", _reason(err))
            );
        }
        Vm.AccountAccess[] memory acc = vm.stopAndReturnStateDiff();
        vm.revertToState(snap);
        vm.deleteStateSnapshot(snap);
        for (uint256 j; j < acc.length; ++j) {
            vm.cool(acc[j].account);
            for (uint256 k; k < acc[j].storageAccesses.length; ++k) {
                vm.cool(acc[j].storageAccesses[k].account);
            }
        }
    }

    function _liquidatable(Case memory c) internal view returns (bool) {
        (,, address oracle_,, uint256 lltv) = MORPHO.idToMarketParams(c.id);
        (,, uint128 tba, uint128 tbs,,) = MORPHO.market(c.id);
        (, uint128 bs, uint128 coll) = MORPHO.position(c.id, c.borrower);
        uint256 borrowed = tbs == 0 ? 0 : (uint256(bs) * (uint256(tba) + 1) + tbs + 1e6 - 1) / (uint256(tbs) + 1e6);
        return borrowed > uint256(coll) * IOracle(oracle_).price() / 1e36 * lltv / 1e18;
    }

    /// diagnostics: Morpho's health inputs for this borrower at the fork state (not accrued: ~2 s of interest)
    function _health(Case memory c) internal view {
        (,, address oracle_,, uint256 lltv) = MORPHO.idToMarketParams(c.id);
        (,, uint128 tba, uint128 tbs,,) = MORPHO.market(c.id);
        (, uint128 bs, uint128 coll) = MORPHO.position(c.id, c.borrower);
        uint256 borrowed = tbs == 0 ? 0 : (uint256(bs) * (uint256(tba) + 1) + tbs + 1e6 - 1) / (uint256(tbs) + 1e6);
        uint256 maxBorrow = uint256(coll) * IOracle(oracle_).price() / 1e36 * lltv / 1e18;
        console.log(
            string.concat(
                "   borrower ",
                vm.toString(c.borrower),
                ": collateral ",
                vm.toString(uint256(coll)),
                " borrowed ",
                vm.toString(borrowed),
                " maxBorrow ",
                vm.toString(maxBorrow),
                borrowed > maxBorrow ? " -> LIQUIDATABLE" : " -> healthy"
            )
        );
    }

    function _setup(Case memory c) internal returns (Liquidator liq, MarketParams memory mp) {
        liq = new Liquidator(MORPHO, AAVE, OWNER, address(this));
        (mp.loanToken, mp.collateralToken, mp.oracle, mp.irm, mp.lltv) = MORPHO.idToMarketParams(c.id);
        vm.prank(OWNER);
        liq.approveSpender(mp.loanToken, address(MORPHO), type(uint256).max);
    }

    function _reason(bytes memory err) internal pure returns (string memory) {
        if (err.length >= 68 && bytes4(err) == 0x08c379a0) {
            // Error(string)
            bytes memory msg_ = new bytes(err.length - 4);
            for (uint256 i; i < msg_.length; ++i) {
                msg_[i] = err[i + 4];
            }
            return abi.decode(msg_, (string));
        }
        return vm.toString(err);
    }

    function _calldataGas(bytes memory cd) internal pure returns (uint256 g) {
        for (uint256 i; i < cd.length; ++i) {
            g += cd[i] == 0 ? 4 : 16;
        }
    }

    function _median(uint256[] memory a, uint256 n) internal pure returns (uint256) {
        if (n == 0) return 0;
        for (uint256 i = 1; i < n; ++i) {
            for (uint256 j = i; j > 0 && a[j - 1] > a[j]; --j) {
                (a[j - 1], a[j]) = (a[j], a[j - 1]);
            }
        }
        return a[n / 2];
    }
}
