// SPDX-License-Identifier: UNLICENSED
pragma solidity 0.8.28;

import {Test, console, Vm} from "forge-std/Test.sol";
import {Liquidator} from "../src/Liquidator.sol";
import {IMorpho, IOracle, Id, MarketParams} from "../src/interfaces/IMorpho.sol";
import {IERC20, IAavePool} from "../src/interfaces/IExternal.sol";

/// Shared by the fork replays (ReplayMorpho.t.sol: W3.3 + W3.2, ValidityReplay.t.sol: W3.5): one real
/// liquidation case, our contract tried on every route x size at the current fork state, gas measured cold.
abstract contract ReplayBase is Test {
    IMorpho constant MORPHO = IMorpho(0xBBBBBbbBBb9cC5e90e3b3Af64bdAF62C37EEFFCb); // config/base.json
    IAavePool constant AAVE = IAavePool(0xA238Dd80C259a72e81d7e4664a9801593F98d1c5); // config/base.json
    address constant OWNER = address(0xA11CE);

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
