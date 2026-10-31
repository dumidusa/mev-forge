// SPDX-License-Identifier: UNLICENSED
pragma solidity 0.8.28;

import {Test} from "forge-std/Test.sol";
import {Liquidator} from "../src/Liquidator.sol";
import {IMorpho, MarketParams} from "../src/interfaces/IMorpho.sol";
import {IAavePool} from "../src/interfaces/IExternal.sol";
import {MockERC20, MockMorpho, MockCLPool, MockAave} from "./mocks/Mocks.sol";

/// X13 invariant test: Foundry calls the Handler's functions in RANDOM sequences (random sizes, minProfit, repay
/// ratio, honest or hostile pool, attacker calls) and after every call checks the invariants below. The unit tests
/// check hand-picked cases; this checks "for any sequence". Offline (mocks, no RPC):  forge test --mt invariant -vv
contract Handler is Test {
    address internal constant OWNER = address(0xA11CE);
    address internal constant BOT = address(0xB07);
    address internal constant ATTACKER = address(0xBAD);
    address internal constant BORROWER = address(0xBEEF);

    Liquidator public liq;
    MockERC20 public coll;
    MockERC20 public usdc;
    MockMorpho public morpho;
    MockCLPool public pool;
    MarketParams internal mp;

    uint256 public profitSum; // what liquidateMorpho returned on success: must equal what the owner received
    uint256 public wins;
    uint256 public reverts;

    constructor(Liquidator l, MockERC20 c, MockERC20 u, MockMorpho m, MockCLPool p, MarketParams memory params) {
        liq = l;
        coll = c;
        usdc = u;
        morpho = m;
        pool = p;
        mp = params;
    }

    function route() internal view returns (bytes memory) {
        return abi.encodePacked(address(pool), uint8(0), address(usdc));
    }

    /// the bot liquidates: random size, random minProfit, random repay ratio (profitable or not), random pool mode
    /// (0 honest · 1 asks 1 wei more · 2 calls back twice · 3 never asks to be paid)
    function botLiquidate(uint256 seized, uint256 minProfit, uint256 repayPerColl, uint8 mode) external {
        seized = bound(seized, 1, 50e18);
        minProfit = bound(minProfit, 0, 50_000e6);
        morpho.setRepay(bound(repayPerColl, 1_000e6, 4_000e6), 1e18); // pool pays 3,000 per COLL
        pool.setMode(uint8(bound(mode, 0, 3)));
        vm.prank(BOT);
        try liq.liquidateMorpho(mp, BORROWER, seized, 0, minProfit, block.timestamp, route()) returns (uint256 p) {
            profitSum += p;
            wins++;
        } catch {
            reverts++;
        }
        pool.setMode(0);
    }

    /// an attacker tries every door: liquidate without being the bot, fake Morpho / swap callbacks, sweep, setBot
    function attack(uint8 which, uint256 amount) external {
        amount = bound(amount, 1, 1e30);
        vm.startPrank(ATTACKER);
        uint8 w = uint8(bound(which, 0, 5));
        if (w == 0) {
            try liq.liquidateMorpho(mp, BORROWER, amount, 0, 0, block.timestamp, route()) {} catch {}
        } else if (w == 1) {
            try liq.onMorphoLiquidate(amount, route()) {} catch {}
        } else if (w == 2) {
            try liq.uniswapV3SwapCallback(int256(amount), 0, "") {} catch {}
        } else if (w == 3) {
            try liq.onMorphoFlashLoan(amount, route()) {} catch {}
        } else if (w == 4) {
            try liq.sweep(address(usdc), ATTACKER, 0) {} catch {}
        } else {
            try liq.setBot(ATTACKER, true) {} catch {}
        }
        vm.stopPrank();
    }
}

contract LiquidatorInvariantTest is Test {
    address internal constant OWNER = address(0xA11CE);
    address internal constant BOT = address(0xB07);
    address internal constant ATTACKER = address(0xBAD);

    Handler internal h;
    Liquidator internal liq;
    MockERC20 internal coll;
    MockERC20 internal usdc;

    function setUp() public {
        coll = new MockERC20("COLL", 18);
        usdc = new MockERC20("USDC", 6);
        MockMorpho morpho = new MockMorpho();
        MockAave aave = new MockAave();
        MockCLPool pool = new MockCLPool(address(coll), address(usdc), 3000e6, 1e18);
        coll.mint(address(morpho), 1e30); // enough for every random liquidation of a long run
        usdc.mint(address(pool), 1e30);
        usdc.mint(address(morpho), 1e30);
        liq = new Liquidator(IMorpho(address(morpho)), IAavePool(address(aave)), OWNER, BOT);
        vm.prank(OWNER);
        liq.approveSpender(address(usdc), address(morpho), type(uint256).max);
        MarketParams memory mp = MarketParams(address(usdc), address(coll), address(0x0AC1E), address(0x1A1), 0.86e18);
        h = new Handler(liq, coll, usdc, morpho, pool, mp);
        targetContract(address(h));
    }

    /// §1: the contract keeps nothing between txs (profit goes to OWNER in the same tx)
    function invariant_holdsNothing() public view {
        assertEq(usdc.balanceOf(address(liq)), 0, "USDC left in the Liquidator");
        assertEq(coll.balanceOf(address(liq)), 0, "COLL left in the Liquidator");
    }

    /// every cent the owner received is a reported profit of a successful liquidation, and nothing else
    function invariant_ownerGetsExactlyTheProfit() public view {
        assertEq(usdc.balanceOf(OWNER), h.profitSum(), "owner balance != sum of reported profits");
    }

    /// after each run: the random space must include REAL liquidations, else the owner invariant is empty
    /// (2026-10-31 first run passed 128,000 calls but could not show how many liquidations succeeded)
    function afterInvariant() public view {
        assertGt(h.wins(), 0, "no liquidation succeeded: the handler bounds never reach a profitable case");
        assertGt(h.reverts(), 0, "no liquidation failed: the hostile cases were never reached");
    }

    /// the attacker never ends with anything, and never becomes a bot
    function invariant_attackerGetsNothing() public view {
        assertEq(usdc.balanceOf(ATTACKER), 0, "attacker got USDC");
        assertEq(coll.balanceOf(ATTACKER), 0, "attacker got COLL");
        assertFalse(liq.isBot(ATTACKER), "attacker became a bot");
    }
}
