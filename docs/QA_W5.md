# QA after Week 5 — what is tested, how, and what is still open (W5.8 part 2)

Companion to [`docs/SYSTEM.md`](SYSTEM.md) (how the system works). This file says **how sure we are** that it
works, and where we are not. Status: 2026-10-31, before the W5.7 server dry-run week (§9 is filled after it).

## 1. The test ladder

```text
  cheap ──────────────────────────────────────────────────────────────────────────► real
  ┌────────────┐   ┌──────────────┐   ┌──────────────────┐   ┌──────────────┐   ┌─────────────┐
  │ 1 UNIT     │ → │ 2 FORK       │ → │ 3 LIVE READ-ONLY │ → │ 4 DRY-RUN    │ → │ 5 LIVE TINY │
  │ hand-made  │   │ real Base    │   │ detect on the    │   │ 1 week on    │   │ W6 caps     │
  │ numbers    │   │ state, cold  │   │ real chain, logs │   │ the server   │   │ $2k / $5    │
  │ offline    │   │ gas (forge)  │   │ only, no keys    │   │ decide+build │   │ real money  │
  └────────────┘   └──────────────┘   └──────────────────┘   └──────────────┘   └─────────────┘
       ✅               ✅                    ✅ 8 h crash wave        ⏳ W5.7            ⏳ W6
```

Rule: a step is only trusted when the step before it passed. Every money number in a test is computed **by hand**
in the test comment (CLAUDE.md §10), never copied from the code's own output.

## 2. Inventory (2026-10-31)

| Layer | Tool | Count | Runs where |
|---|---|---|---|
| Go unit | `go test ./...` | 273 test funcs, 46 packages | cloud + Mac (seconds) |
| Python research | `tools/test_*.py` (in every `make research-*`) | 238 test funcs, 24 files | cloud + Mac |
| Solidity | `forge test` (`contracts/test/`) | 49 tests, 6 files (incl. 2 fuzz, fork replays) | Mac; cloud via `tools/forge_cloud.sh` (solcjs 0.8.28 shim, 48 passed + 1 fork test skipped, 2026-10-31) |
| Live read-only | `liqbot detect` (dry-run modules) | 8 h run 2026-10-29 + earlier 1 h runs | Mac → server (W5.7) |
| Live sequencer | `liqbot validity-e2e` | ⏳ not run yet (no test ETH: option C at W6) | Mac |

## 3. Coverage of the money path (Go, `go test -cover`, statements)

| Package | Cover | What the tests prove | Not covered |
|---|---|---|---|
| `bid` | 100 % | tip per gas = 3 % NET / gas, floor 0.02, cap 6 gwei, cents | — |
| `liqtx` | 100 % | calldata of single + batch liquidations, byte-exact | — |
| `keccak` | 100 % | every topic / selector used | — |
| `strategy` (Runner) | 91.8 % | OFF/dry-run by default, caps, day budgets, kill switch (> max reverts), restart keeps a kill, O5 cooldown (doubling, cap, landed clears, lost does not cool) | rare file-system errors of the state file |
| `sender` | 92.1 % | nonce lane, 2 endpoints, "already known", resync; receipt watcher: profit = Transfer to OWNER only, gas incl. tip + L1, RPC error ≠ not included, money split, cooldown groups | — |
| `validity` | 89.8 % | slots, predicates, exact trigger X, lanes, park / settle, re-park checks, **lane priority + queue + refill**, stale / dead plans | the real sequencer (step 5) |
| `modules/liquidation` (M1) | 90.7 % | detect → simulate (5 sizes, exact Morpho rounding) → build; batches; waiting plans; cooldown exclusion | — |
| `liq` | 84.8 % | two-stage health check (float pre-filter, exact uint256) | — |
| `aavesync` / `morphosync` / `oraclesync` | 88 / 83 / 85 % | event apply, interest, drift checks | reorg corner cases (also checked live) |
| `pnl` | 88.7 % | ledger round trip, NET per day × market, clean-day streak | — |
| `monitor` | 86.5 % | metrics, watchdog edge alerts, webhook cooldown | — |
| `dexquote` | 50.9 % | quoter calls, route encoding | error paths of exotic venues |
| `route` | 55.4 % | route search basics | — |
| `cmd/liqbot` | 21.7 % | gates of `-live`, router, ledger rows, wait plans, race classes, latency | the big detect loop: proven by **live runs** (§5), not unit tests |

## 4. Safety: every guard has a test

| Risk | Guard | Test |
|---|---|---|
| bot sends by accident | 6 live gates (`-live` + `-confirm-live base`, `"live": true`, caps ≤ W6 ceilings, contract code, BOT()/isBot, gas) | `cmd/liqbot/live_test.go` |
| a module runs unchecked | Runner owns all limits; zero Limits = off | `TestZeroLimitsAreSafe` |
| repeated losses | kill switch after > `max_reverts_in_row`; loss/day; persisted | `TestLiveSendsAndKillSwitchOnReverts`, watcher end-to-end |
| one broken position eats the budget | **O5 cooldown** per position, batch keeps the healthy borrowers | `TestCooldownAfterRevert`, `TestDetectCoolingAndGroups`, `TestWatcherCoolsRevertedPositions` |
| leaked bot key drains funds | profit to OWNER in the same tx; contract keeps nothing; only OWNER sweeps / sets bots | `test_attack_*` (forge) |
| fake callback / reentry / pool asks more | stage guard (transient), expectedPool, payMax | `test_attack_fakeMorphoCallbacks`, `…poolAsksMoreThanItGot`, `…reentry` |
| sale below repay | `_payOut` profit ≥ minProfit else revert | `test_revert_sellBelowRepay_*`, `testFuzz_profitExact` |
| stale tx lands late | deadline (10 s normal, 360 s waiting) | `test_revert_expired` |
| waiting tx fires on a moved position | predicates: round > 0, answer ≤ X, position word = | `validity` tests + `ValidityReplay.t.sol` |
| a lane blocked by a low-value plan | priority refill | `TestRefillGivesTheLaneToTheBestPlan` |
| one position takes 2 lanes (round roll × 2 lanes) | lane key = the position, not the round | `TestOnePositionNeverHoldsTwoLanesAcrossRounds` |
| first free lane is poor, the other could pay (clamp × 2 lanes) | `pickLane`: the free lane that affords the bid | `TestClampUsesTheLaneThatAffordsTheBid` |
| a lagging RPC answers an old lane nonce after a win | per-lane nonce floor (a nonce never goes back) | `TestParkAfterAWinNeverSignsTheSpentNonce` |
| a stale head lets a re-park end after the contract deadline | deadline guard counts from the clock, like the block bound | `TestDeadlineGuardCountsFromNowNotFromAStaleHead` |
| a dry pool RPC (402) turns a 429 on the main RPC into a failed call | wait + retry from the first endpoint (bounded) | `TestDryPoolMemberDoesNotFailACallTheBusyMainCanStillServe` |
| the dashboard reads the scanner's token map (data race, can stop the bot) | `metaMu` (`learnMeta` / `dashSym`) | `TestDashboardSymbolsDoNotRaceWithANewMarket` (`-race`) |
| W6.6 re-park rule keeps a plan whose position word changed | the awaited `=` (SVR round) never stands in for the position `=`; also after a round roll | `TestMergedReparkNeverKeepsAChangedPosition`, `TestMergedReparkSVRPlanStillChecksThePosition` |
| an SVR leftover plan rolls to another round / pays a roll read | no `Cond.Round` on SVR plans, round kept in the lane key | `TestSVRLeftoverPlanNeverRolls` |
| an unproven SVR aggregator gets a plan | allowlist = exactly the PASS rows of results/60; wrong slot / bits / empty file refused | `TestSVRAllowlistIsExactlyTheProofsPassRows`, `TestSVRCollect` |
| a re-priced plan of a parked position is thrown away (no tx for ~41 % of the time, lane age reset) | queued as `ErrParkedNewer`, takes over at the next bound; age kept (AUDIT 2026-11-24, results/76) | `TestAParkedPositionIsCoveredBetweenRepricings`, `TestLaneAgeSurvivesTheCalldataDeadline`, `TestAnOldHogDoesNotTakeTheLaneBackFromAFreshPlan` |
| a fired position re-parks before its revert cooldown is booked | Settle drops the fired key's queued plan | `TestAFiredKeyDoesNotReparkItsQueuedPlanBeforeTheReceipt` |
| a "now" plan (-m1-now-validity, OFF) batches borrowers / sits on a waiting lane / outlives its deadline | one borrower per tx, its own lanes, bound 2 s, `ErrNowTooOld`, re-park stops before the deadline | `TestNowPlansOnePerBorrowerGuardedByThePositionWord`, `TestRouterNowPlans`, `TestNowPlanShortBoundRepark`, `TestSetupLiveNowLaneGuards` |
| a position unhealthy at start is never planned again | `stuck` ends when its flag closes | `TestStuckEndsWhenThePositionRecovers` |
| validity-only simulates normal hits it will refuse (RPC in front of waiting plans) | refused before Simulate (`Opportunity.Waiting`) | `TestValidityOnlyRefusesNormalHitsBeforeSimulate` |
| mock token / broken oracle | DefiLlama price check, verified markets only | `pricecheck`, `detect` verdict |
| keys in the repo / printed | signer refuses repo paths, world-readable files; prints the address only | `internal/signer` tests |

## 5. Proven on the real chain (OBSERVED, `detect`, Base, 8 h crash wave 2026-10-29)

| Check | Result | Verdict |
|---|---|---|
| speed: seen → decided | p50 395 ms · p95 880 ms (home Mac, Sri Lanka) | ✅ < 1 s |
| positions exact | Morpho 0 / 31,800 · Aave 0 / 15,900 mismatches | ✅ |
| Aave local math | proof 15,900 compared, 0 mismatches; 850,766 users decided locally | ✅ EXACT |
| oracle prices | 2 / 166,690 mismatched = new SVR feeds → switched to polling + saved | ✅ self-healing |
| real liquidations | 2,212 Morpho: MISSED 0 · UNEXPLAINED 0 | ✅ |
| shadow races (W6.1) | 231 in time, 226 PUBLIC (5 SVR) | ✅ real races exist |
| Flashblocks lead | p50 399 ms, max 843 ms | ✅ |
| RPC load | 125 × 429 in 8 h, 0 network stalls | ⚠️ fine for one bot; RPC2 fallback exists |

## 6. Known gaps and risks (honest list)

| # | Gap | Effect | Plan |
|---|---|---|---|
| G1 | **validity txs never sent to the real sequencer** (faucets blocked) | the whole W6 fast path rests on fork + unit tests | option C at W6: one mainnet e2e for cents (docs/VALIDITY_E2E.md) |
| G2 | Liquidator never deployed on mainnet | deploy / approve / setBot steps untested live | W6 day 1, checked by the live gates |
| G3 | detect loop has only 21.7 % unit coverage | a bug there shows up only in live runs | W5.7 week = the integration test; report lines cover every stage |
| G4 | bid rule from the R6 sweep = UPPER bound; W6.1 shows rivals park validity txs in the same block | we may lose more races than "84 %" says | **bid audit** (2026-10-31): `make research-races` (old runs) + `detect` report line / `winners.csv` (new runs) = our tip vs the winner's fee per in-time race; retune before W6 |
| G5 | winners' gas 1.9M median was per tx, not per liquidation (fixed 2026-10-29) | older NET estimates are slightly low | fixed; NET uses gas per liquidation now |
| G6 | lane priority weights ASSUMED (0.5 % away = half) | lanes could favour the wrong plans | O2 (CEX lead) → measure P(trigger) |
| G7 | USD prices of the receipt watcher = the bot's own snapshot | PnL in USD is ESTIMATED (token amounts are exact) | compare with DefiLlama in the weekly review |
| G8 | single-chain, single-protocol income (Base Morpho) | a rule change (OEV on Morpho oracles, Base ordering) can zero it | RULE 2: HyperEVM after W6; rule-change alerts W2.7 |
| G9 | contract single-liquidation gas 575–709k (fork) vs winners 278–474k per liq (batched) | lower bid per gas than batchers | batching built (W5.1e); OWNER keeps 1 unit of each token (saves ~17k gas per payout) |

## 7. Numbers still ASSUMED (measure before trusting)

| Number | Value | Where | Measured by |
|---|---|---|---|
| gas of a single liquidation | 600k (until 5 winners seen) | `m1.go`, `detect -gas-used` | live: winners' median per liquidation |
| gas per extra batch borrower | 150k | `gas_per_extra_liq` | fork batch test → W6 receipts |
| slippage buffer | 50 bps | `slip_bps` | W6 receipts: realised vs quoted |
| waiting plan window | positions within 2 % | `-m1-wait-near` | W5.7: how many plans fire |
| re-price unchanged waiting plans | every 150 blocks | `-m1-wait-every` | W5.7 429 rate vs freshness |
| validity bound | 10 blocks (20 s) | `validity.defaultExpi` | e2e (G1) |
| lane priority weights | 0.5 % = ½, 2 % = ⅕ | `LanePriority` | O2 |
| cooldown after a revert | 600 s, doubling, max 6 h | `cooldown_after_revert_sec` | W6 revert log |
| dust | debt < $20, GROSS < $1 | `wait.go`, `-min-gross-usd` | W6 PnL per market |
| watchdog thresholds | see `monitor.go` | `cmd/liqbot/monitor.go` | W5.7 alerts |

## 8. How to run everything

```bash
go build ./... && go vet ./... && go test ./...          # Go: all packages (cloud or Mac)
for t in tools/test_*.py; do python3 "$t"; done            # Python research tools
cd contracts && forge test -vv                             # Solidity on the Mac (fork tests need BASE_RPC)
tools/forge_cloud.sh                                       # Solidity in a cloud session (no native solc download)
make research-quick                                        # all Python tests + a small research run, ONE log
./bin/liqbot detect -modules m1 -duration 8h               # live read-only integration (no keys)
```

Bugs found by tests and runs this week (each now has a regression test): stale 14.5 MB binary committed
([#41](https://github.com/dumidusa/mev-forge/pull/41)), winners' gas per tx not per liquidation
([#51](https://github.com/dumidusa/mev-forge/pull/51)), research runs dying with no resume
([#61](https://github.com/dumidusa/mev-forge/pull/61)), first-come lanes ([#63](https://github.com/dumidusa/mev-forge/pull/63)),
re-park beating a re-priced plan ([#64](https://github.com/dumidusa/mev-forge/pull/64)). Open bugs known: none.

## 9. After W5.7 (to fill in)

| Check | Target | Result |
|---|---|---|
| seen → decided p95 on the server | < 1 s (expect ~0.3 s) | ⏳ |
| 7 days without a crash / restart loop | 0 | ⏳ |
| watchdog alerts: real vs noise | ≥ 90 % real | ⏳ |
| decisions per day, waiting plans per day | baseline for W6 | ⏳ |
| the 25 unproven IRMs | proven or demoted | ⏳ |
