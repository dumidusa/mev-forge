// SPDX-License-Identifier: UNLICENSED
pragma solidity 0.8.28;

import {console} from "forge-std/Test.sol";
import {ReplayBase} from "./ReplayBase.sol";
import {Liquidator} from "../src/Liquidator.sol";
import {MarketParams} from "../src/interfaces/IMorpho.sol";

// Gas profile: ONE liquidation per test, so `forge test --match-contract GasProfile -vvvv` prints one call
// trace per case (gas per frame: Morpho, oracle, each pool, each token call). The state is the end of the
// block before the winner's; the first route that works is used (cold accounts: nothing ran before it).
// Cases: test/fixtures/gasprofile.json (same format as replays.json). Skipped without it / BASE_FORK_RPC.
contract GasProfileTest is ReplayBase {
    string constant FIXTURE = "test/fixtures/gasprofile.json";

    function test_profile_0() public {
        _profile(0);
    }

    function test_profile_1() public {
        _profile(1);
    }

    function test_profile_2() public {
        _profile(2);
    }

    /// The same cases through ReplayBase._replay (the harness behind the 734k p50): its gas for comparison.
    function test_harness() public {
        if (!vm.exists(FIXTURE) || bytes(vm.envOr("BASE_FORK_RPC", string(""))).length == 0) return;
        string memory js = vm.readFile(FIXTURE);
        for (uint256 i; i < vm.parseJsonUint(js, ".n"); ++i) {
            Case memory c = _case(js, i);
            vm.createSelectFork("base", c.tx);
            if (!_liquidatable(c)) continue;
            Result memory r = _replay(c);
            if (r.done) _row(i, c, r);
        }
    }

    function _profile(uint256 i) internal {
        if (!vm.exists(FIXTURE) || bytes(vm.envOr("BASE_FORK_RPC", string(""))).length == 0) {
            console.log("SKIP: needs test/fixtures/gasprofile.json and BASE_FORK_RPC (archive)");
            return;
        }
        string memory js = vm.readFile(FIXTURE);
        if (i >= vm.parseJsonUint(js, ".n")) return;
        Case memory c = _case(js, i);
        vm.createSelectFork("base", c.tx); // the state right before the winner's tx (replays the block up to it)
        (Liquidator liq, MarketParams memory mp) = _setup(c);
        uint256 route = vm.envOr("PROFILE_ROUTE", uint256(0));
        bytes memory cd = abi.encodeCall(
            Liquidator.liquidateMorpho, (mp, c.borrower, c.seized, 0, 0, block.timestamp, c.routes[route])
        );
        vm.cool(mp.loanToken);
        vm.cool(mp.collateralToken);
        vm.cool(address(MORPHO));
        uint256 g = gasleft();
        (bool ok,) = address(liq).call(cd);
        g -= gasleft();
        if (!ok) {
            // the trace still shows where the gas went (e.g. a thin pool crossing many ticks, then LowProfit / repay fails)
            console.log(
                string.concat("PROFILE ", c.market, ": REVERTED after ", vm.toString(g), " gas (try PROFILE_ROUTE=1)")
            );
            return;
        }
        console.log(
            string.concat(
                "PROFILE ",
                c.market,
                ": execution ",
                vm.toString(g),
                " + 21000 + calldata ",
                vm.toString(_calldataGas(cd)),
                " = tx gas ",
                vm.toString(g + 21_000 + _calldataGas(cd)),
                " | hops ",
                vm.toString(c.routes[route].length / 41),
                " | winner gas ",
                vm.toString(c.winnerGas)
            )
        );
    }
}
