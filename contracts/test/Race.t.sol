// SPDX-License-Identifier: MIT
pragma solidity 0.8.28;

import {Test} from "forge-std/Test.sol";
import {Race} from "../src/e2e/Race.sol";

/// The race contract the `liqbot validity-race` proof parks on. The Go tool reads slots 0 (pos) and 1 (gate) with
/// eth_getStorageAt and puts them in the validity predicates, so the layout is part of the test.
contract RaceTest is Test {
    Race r;
    address a = address(0xA);
    address b = address(0xB);

    function setUp() public {
        r = new Race();
    }

    function test_slotLayout() public {
        r.open();
        r.setGate(1);
        assertEq(uint256(vm.load(address(r), bytes32(uint256(0)))), 1, "slot 0 = pos");
        assertEq(uint256(vm.load(address(r), bytes32(uint256(1)))), 1, "slot 1 = gate");
        vm.prank(a);
        r.take();
        assertEq(uint256(vm.load(address(r), bytes32(uint256(0)))), 0, "pos taken");
        assertEq(uint256(vm.load(address(r), bytes32(uint256(2)))), 1, "slot 2 = takes");
    }

    /// the second racer reverts "taken": this is the gas a lost race would burn IF the sequencer does not re-check
    function test_secondTakeReverts() public {
        r.open();
        r.setGate(1);
        vm.prank(a);
        r.take();
        vm.prank(b);
        vm.expectRevert(bytes("taken"));
        r.take();
    }

    function test_takeNeedsTheGate() public {
        r.open();
        vm.expectRevert(bytes("gate"));
        r.take();
    }

    /// open() starts a new race: a racer still parked from the last one waits for the gate again
    function test_openResetsTheGate() public {
        r.open();
        r.setGate(1);
        r.take();
        r.open();
        assertEq(r.pos(), 1);
        assertEq(r.gate(), 0);
    }

    function test_selectors() public pure {
        assertEq(Race.open.selector, bytes4(0xfcfff16f));
        assertEq(Race.setGate.selector, bytes4(0xf84c183e));
        assertEq(Race.take.selector, bytes4(0x159090bd));
    }
}
