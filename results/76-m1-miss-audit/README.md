# 76 · M1 miss audit (A1 live, W6) — 2026-11-24

Question: why did the live M1 bot (5 days on the A1, 630 sent, **0 landed**, $0 lost) never win, and which misses
are bugs vs out of scope? Money safety unchanged (every fix is stricter or equal).

## 1. Pipeline and where a liquidation can be dropped

```text
head poll 2 s ─► range getLogs (≤20 blocks) ─► applyBlocks (SVR/polled feeds read at the LAST block only)
   ─► scan (tip only) ─► NEW hits ──────────────► M1 ─► Runner: validity_only ─► REFUSED (W6 config)
                    └► anticipate: event feeds, ≤2 % near, ≤10/scan, not stuck, not handed (1500 blocks / new round)
                         ─► M1 Simulate (quotes, L1 fee, loan gate) ─► Build (deadline 360 s) ─► Runner limits
                         ─► validity.Send: lane free? ─ no ─► preempt (aged prio ≥ 1.5×) ─ no ─► queue (64)
                         ─► parked (bound 20 s) ─► Settle (nonce moved?) ─► Refill (queue + expired, aged prio)
                         ─► promoted by the sequencer when round R+1 ≤ X and the position word is unchanged
```

| step | silent drop | intended? |
|---|---|---|
| range batch | prices of polled (SVR) feeds only at the batch's last block | ✅ free-RPC budget; but it hid auctions as UNEXPLAINED (fixed: classes) |
| scan | positions taken inside one 2 s batch are never flagged | ✅ latency of range following (free RPC) |
| anticipate | `stuck` at start = never planned again | ❌ **bug F2** (fixed) |
| anticipate | feed demoted to polled (aggregator moved / drift) = no waiting plans for the rest of the run | ⚠️ gap G3 (rare) |
| Runner | normal hits simulated, then refused by validity_only | ❌ **bug F3** (fixed: refused before Simulate) |
| validity.Send | re-priced plan of a parked position → `ErrParked` → dropped | ❌ **bug F1** (fixed) |
| Refill | "contract deadline" drop reset the lane age | ❌ **bug F1b** (fixed) |
| Settle | fired key + queued re-priced plan could re-park before the receipt / cooldown | ⚠️ introduced risk of F1, closed in the same change |
| report | "in-time-waiting" = parked at ANY time before the race | ❌ misleading (new counter: on a lane at the race) |

## 2. The chain on Nov 21 (OBSERVED, public RPC, receipts of every Morpho Liquidate)

Crash 03:00–07:00 UTC: 2,223 of the day's 2,270 Morpho liqs (+ 96 Aave = the DAILY's 2,367).

| market feed | class | liqs | share | winners' prio p50 | won at ≤ 23 gwei | W6 scope |
|---|---|---|---|---|---|---|
| SVR | PUBLIC (price already on chain) | 1,476 | 66 % | 3.0 gwei | 69 % | ❌ "now" hits refused (validity_only), SVR leftovers flag OFF |
| SVR | AUCTION (SecondaryRoundIdUpdated in the liq tx) | 629 | 28 % | 15.0 | n/a | ❌ by design |
| event (cbETH) | PUBLIC | 59–61 | 3 % | 9.7 | 51 % | ✅ waiting plans |
| none (JitoSOL custom) | both | 57 | 3 % | 0.35 | 62 % | ❌ |

cbETH (the only in-scope market): 59 liqs, **GROSS $5,464** (ESTIMATED: repaid × (LIF − 1), LIF 1.0741 at LLTV 77 %).
Won at ≤ 23 gwei: 30 liqs but **$29 GROSS (1 %)**. The top 5 ($3,748) were won at **1,556–2,157 gwei**.

→ DAILY classes explained: UNEXPLAINED ≈ SVR markets (auction + leftovers whose polled price lags inside a range batch),
no plan ≈ positions never liquidatable at a scanned tip (auction / taken inside 2 s), dropped ≈ validity_only refusals.

**Honest verdict:** the lane bugs were real (a parked position was uncovered ~41 % of the time and 4 positions held the
lanes), but even a perfect lane system would have won ≈ $29 GROSS in this crash at our 23 gwei cap. The money is
(a) cbETH at 500–2,000 gwei and (b) SVR leftovers we do not plan for. Same lesson as results/65 (rivals 612 / 900 gwei).

## 3. Fixes (each with an offline test, hand-computed)

| ID | fix | test |
|---|---|---|
| F1 | a re-priced plan of a parked position is queued (`ErrParkedNewer`) and takes over at the lane's next bound | `TestAParkedPositionIsCoveredBetweenRepricings` (old code 528/900 ticks = 59 % covered, new 100 %) |
| F1b | a dead calldata (deadline, position moved, refusal) keeps the position's lane age | `TestLaneAgeSurvivesTheCalldataDeadline`, `TestAnOldHogDoesNotTakeTheLaneBackFromAFreshPlan` (old: hog back 42 % of ticks) |
| F1c | a fired key drops its queued plan (no re-park before the receipt books a revert cooldown) | `TestAFiredKeyDoesNotReparkItsQueuedPlanBeforeTheReceipt` (fails without the line) |
| F2 | `stuck` ends when the position's flag closes (healthy again / debt gone) | `TestStuckEndsWhenThePositionRecovers` |
| F3 | validity_only refuses normal hits BEFORE Simulate (`Opportunity.Waiting`) | `TestValidityOnlyRefusesNormalHitsBeforeSimulate` |
| R1 | classes AUCTION + POLLED (SVR aggregator logs ride on the same getLogs: 0 extra calls with `-range-whole`) | `TestClassifyAuctionAndPolled` |
| R2 | "on a lane at the race" counter (DAILY + report line) | `TestOnLane`, `TestDailyReport`, `TestRaces` |

Method: one-off scripts on `base-rpc.publicnode.com` (eth_getLogs complete: 5,000-block call = 10 × 500, OBSERVED);
SVR aggregator list = `config/base_svr_feeds.json`; selectors from `internal/oracle/oracle_test.go` (keccak-checked).

## 4. Decision 1 — "now" hits as loss-free validity txs (OFF until proven)

Proof first (`liqbot validity-race`, docs/VALIDITY_E2E.md "Race test", contract `contracts/src/e2e/Race.sol`):
two parked racers promoted by one gate, the higher tip takes the position, is the lower one dropped ($0) or reverted
(gas)? Verdict logic `judgeRace` is offline-tested (9 hand cases); the run itself needs 3 test wallets (~cents).

Only after every LOSE trial + TAKEN pass, the bot change (flag OFF by default, 1 week dry run, RULE 4):

| piece | rule |
|---|---|
| which hits | liquidatable now, verified market, NET > min; validity_only stays ON (the plan is `Waiting`) |
| predicates | position word "=" (as today) + block bound ≈ 2 s (10 blocks): a late tx dies fast |
| lane | its own lane class: a "now" plan never preempts a waiting plan's lane unless its aged priority wins (same rule) |
| bid | the normal bid rule (3 % of NET), floor / cap as today; the Runner's worst case keeps revert_gas |
| FAIL result | the path is not built; SVR leftovers stay out of scope |
