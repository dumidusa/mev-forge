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

## 4. Decision 1 — "now" hits as loss-free validity txs (built 2026-11-24, OFF by default)

**Proof (OBSERVED, Base Sepolia, `liqbot validity-race`, Dumidu's Mac, reports validity_e2e_race_20261124-0845 / -0850):**
LOSE 3/3 PASS (+1 INVALID: gate timeout, not a verdict) · TAKEN 2/2 · WIN 2/2 · NOW 2/2 (included 1.0–1.1 s after the
send) · 0 FAIL → a validity tx whose position was taken first by a higher fee is **not included: $0**.
⚠️ Sepolia only: the mainnet sequencer may differ (BASE_ORDERING risk 1) → one `-mainnet i-pay-real-gas` race run
before `-m1-now-validity` goes live.

```text
scan NEW hit ─► market priced by a POLLED (SVR) feed? ─ no ─► normal hit (validity_only refuses it, as before)
                     │ yes, and -m1-now-validity
                     ▼
Batch{Now} ─► M1: ONE plan per borrower ─► Simulate (normal bid rule) ─► Build:
              predicate = Morpho position word "=" · bound 10 blocks (2 s) · deadline block time + 20 s · priority = NET
          ─► Runner (validity_only lets it through: it is a validity tx; every other limit unchanged)
          ─► router: Cond.Now ─► its OWN validity sender + lanes (-now-lane-keys) ─► Settle / Refill each tick
```

| rule | why |
|---|---|
| one borrower per tx | a batch has ONE position predicate: if its first borrower is taken the others are lost |
| own lanes, never the waiting lanes | waiting plans park at the 23 gwei cap: a now plan can never pay the +10 % replacement bump |
| bound 2 s, deadline 20 s, re-park until deadline − bound − 2 s | a late try dies fast; a park never ends after the deadline (it could revert `Expired`) |
| refused at Send when already too old (`ErrNowTooOld`) | same reason, before anything is signed |
| normal bid (3 % NET, floor 15.5, cap 23), worst case still priced at revert_gas | Nov 21: SVR leftovers won at p50 3 gwei, 65 % at ≤ 15.5 (OBSERVED); a revert for another cause (LowProfit) still costs gas |
| no auction weight on the priority | the auction already happened: this is what it left |

| step | flags on the A1 | what happens |
|---|---|---|
| 1 dry run (RULE 4, 1 week) | `-m1-now-validity` (no `-now-lane-keys`) | each now plan is built + priced, DECIDE line `M1n … send: "now" validity plans are not live`: NET per plan, nothing sent |
| 2 mainnet race | `liqbot validity-race -mainnet i-pay-real-gas` (3 test wallets) | must PASS like Sepolia |
| 3 live | `-m1-now-validity -now-lane-keys /keys/now1` (funded, `setBot`-allowed, not the bot / a waiting lane) | sent on its own lane |
Tests: `TestNowPlansOnePerBorrowerGuardedByThePositionWord`, `TestNowPlansAreOffByDefault`, `TestValidityOnlyLetsNowPlansThrough`,
`TestNowPlanShortBoundRepark`, `TestRouterNowPlans`, `TestSplitNow`, `TestSetupLiveNowLaneGuards`.

**Decision (Dumidu 2026-11-24):** skip the dry run and the mainnet race run: `NOW_LIVE=1 ./tools/w6.sh restart` = lane 2 sends
now plans, lane 1 keeps the waiting plans. Caps and gates unchanged ($10/day loss, kill after 2 reverts in a row, every
live gate). Risk accepted: the re-check is proven on Sepolia only. If mainnet differs, a lost race is included and
reverts (~$7 at our bid, ESTIMATED), so the loss cap / kill switch stop it within a day. Watch `RESULT … reverted` in the first hours.

## 5. Correction (2026-11-26): the "now" path reaches almost nothing (OBSERVED, public RPC receipts)

41 h live with NOW_LIVE=1: 0 now plans. Not a bug: a now plan needs a NEW hit = the position still open at one of our
scanned tips (range poll every 2 s + ~1 s apply). SVR leftovers are gone before that:

| window | SVR-market PUBLIC liqs | taken | GROSS (USDC loans, ESTIMATED) |
|---|---|---|---|
| Nov 21 crash 03–07 UTC | 1,476 | same block as the SVR write 48 % · < 3 s 48 % · ≥ 3 s **4 %** | ≥ 3 s: **$34** of $202k |
| Nov 24 00:00 → Nov 26 | 10 | 8 of 9 txs at **31 s after the primary update, tx index 2** = the first block of the SVR fallback (known ahead, rivals pre-parked); 1 dust | $52.7 all |

→ §2's "69 % won at ≤ 23 gwei" was by count among all leftovers, and almost all of them are out of reach at our latency.
The now path stays as code (OFF in the default w6.sh); the reachable $ needs plans parked AHEAD of the write:
W6.6 `-m1-svr-leftovers` (same-block bucket, $124k GROSS in the crash) and an SVR-fallback plan (block bound at
primary update + cutoff, not built; Nov 24–26 ≈ $53 GROSS all bots → < $500/month, RULE: no extra work).
