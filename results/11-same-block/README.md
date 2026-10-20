# 11 — The same-block race (R5, risk 1)

**Question:** most big Base liquidations are won in the SAME block as the Chainlink update (study 02: 61% cbXRP, 90% WETH).
How do winners do it, how much money can each method compete for, and what should we build?

Design + sources: [`docs/BASE_ORDERING.md`](../../docs/BASE_ORDERING.md) (official Base docs + builder code + contracts).
Short answer: Base **validity transactions** (live since 2026-09-30) let a signed liquidation wait inside the sequencer
for free and be promoted right after the price update → build that (W4–W5), measure first.

| File | Made by | What |
|---|---|---|
| `sameblock_report.txt` | `python3 tools/sameblock_study.py` | win classes, GROSS $/30d per method, month trend, before/after Cobalt (study 02 data) |
| `deep_recent/` | `make research` (full) | R3: last 60 days WITH failed attempts + same-block report |
| `validity_check_<UTC>.txt` | `./bin/liqbot validity-check` | proven Chainlink + Morpho slots, triggers of nearest positions |
| `flashwatch_<UTC>_report.txt` + CSVs | `./bin/liqbot flashwatch` | in which 200 ms piece updates and winners land, live |

## Result 1 — `validity-check`, Base block 52,852,286 (2026-10-20 10:58 UTC) ✅ feasible

| Check | Result | Label |
|---|---|---|
| Chainlink aggregators: answer slot found + `getStorageAt == latestRoundData` | **60 / 61 PASS** (all our main feeds: XRP, ETH, SOL, DOGE, LTC, ADA, cbETH, USDC …) | EXACT |
| storage layouts seen | two: `s_transmissions` at slot **12** (most feeds) and slot **17** (the big ones: ETH, XRP, SOL, BTC, DOGE, LTC, ADA, HYPE, ZEC) → found per feed, never hard-coded | EXACT |
| 1 FAIL | "Redstone Price Feed" `0xc49f…a161`: not a Chainlink OCR2 layout → markets on it get no validity tx (block-level only) until we read its source | OBSERVED |
| Morpho position slots | **200 / 200** == our exact state | EXACT |
| sequencer `base_sendRawTransactionValidity` | **exists on Base Mainnet**; our invalid tx rejected: `-32602 typed transaction too short` | OBSERVED |
| nearest positions (first version of the table) | all 15 were **already liquidatable but untouched** (USDC/LCAP, AFAKE/WETH fake token, DEGEN, WETH/EURA…) = stuck positions nobody wants → table now split into A. waiting / B. stuck | OBSERVED |

**Verdict:** the validity-tx plan works on today's Base, read-only proven. Next proof: end-to-end on Base Sepolia (W5.1b).

## Result 2 — `sameblock_study.py` regime check (study 02 data, to 2026-10-14)

| Check | Result | Label |
|---|---|---|
| last same-block win | **2026-08-30** | OBSERVED |
| after it | 1,327 liquidations, **$453,704 GROSS**, all won 1+ blocks after the update | OBSERVED |
| data gap? | no: oracle updates per month stay normal in `deep_oracle.csv` | OBSERVED |
| updates at the END of their block? | **not known**: update tx index median 284 (60-day run: 369), but we do not have each block's tx COUNT, so we cannot say whether that is the end. (Earlier I wrote "refuted" — wrong: the next block's winner index says nothing about the update's own block.) | OBSERVED / open |
| cause | **unknown** — to measure: update position = tx index / block tx count + its Flashblock index (`flashwatch`) | — |

**Read:** since 2026-08-30 nobody wins in the update's own block. Either the spot right after the update is free (validity tx
would take it), or updates now sit at the very end of their block (then the race is the top of the next block). `flashwatch`
decides which. If the spot is free: a validity tx (promoted right after the update) would today have **no rival there**
(ESTIMATED, until R6 measures it live after Cobalt). Re-check monthly: if same-block wins come back, others use validity txs too.

## Result 3 — `flashwatch` run 2 (2026-10-20, ~68 min, 2,037 blocks): stream works, method changed after it

| Check | Result | Label |
|---|---|---|
| Flashblocks received (`newFlashblocks`, after the pending-block parser fix) | 13,766 messages, ~6.8 per block | OBSERVED |
| liquidations seen | 3: 2 × NO-RECENT-UPDATE (not after a price update), 1 × FEEDS-UNKNOWN (yoUSD oracle) — calm hour, no price-driven race to measure | OBSERVED |
| problems | reconnect ("unexpected EOF") about once a minute; long RPC timeouts while `detect` ran at the same time | OBSERVED |

**Why it changed:** `newFlashblocks` sends the WHOLE pending block with full txs again in every ~200 ms piece (Base code
`get_latest_block(true)`), so it is heavy (ESTIMATED several Mbit/s — the next run measures MB/h), and after every reconnect
the first message re-counted a whole block as one piece (wrong piece numbers). Also the loop waited on slow RPC calls
without reading the stream. **Now:** `pendingLogs` with our 3 topics (price updates, Morpho Liquidate, Aave LiquidationCall)
= only the logs we need, from the newest piece; finished-block RPC calls run in a worker; report shows MB in, dropped
messages, coverage of our logs. "piece" = burst number (logs of one Flashblock arrive together; ESTIMATED, not the index).

