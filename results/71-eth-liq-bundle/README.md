# 71 — idea E: Ethereum liquidations by bundle (a lost bundle = $0)

**Question:** can M1 liquidate on Ethereum (Aave v3 Core / Prime / EtherFi, SparkLend, Morpho Blue) by sending
Flashbots-style bundles? How much is PUBLIC (not won by the Chainlink SVR auction), what do winners pay the builder,
and what is left for us?
**Gate (first-dollar mode):** est. NET for us ≥ **$100 / month** at 5 % share, build ≤ 1 week, a loss costs ~$0.

## STATUS (2026-11-23)
| Step | State |
|---|---|
| Tool `tools/eth_bundle_liq.py` + offline test (7 tests, hand-computed) | ✅ |
| Smoke run, last 7,000 blocks (~1 day), publicnode, no key | ✅ below |
| **90-day run** (HyperSync) | ⏳ **blocked here**: the saved HyperSync token answers `401 token is malformed` → run on the Mac |
| Step 2 (bundle sender code) | ⛔ not started; only if the 90-day run passes the gate |

## HOW
```text
liq logs (5 venues) ──► receipt + block ──► Chainlink logs of that block ──► class
                                                         │
     SVR_BUNDLE  = SecondaryRoundIdUpdated 1–3 txs before the liq (update tx + backrun)   ← auction, not ours
     SVR_INTX    = the update inside the liq tx                                           ← auction
     SVR_SAMEBLOCK = SVR update earlier in the block, not right before                   ← shown, not counted
     PUBLIC_SAMEBLOCK / PUBLIC_LATER = no SVR update before it                          ← OUR race
                                                         │
bribe = priority fee × gas + ETH sent to block.coinbase (Blockscout internal txs)
GROSS = Aave: seized × P(coll) − repaid × P(debt) · Morpho: repaid × P(debt) × (LIF − 1)   (DefiLlama prices)
NET us = GROSS × 97 % − winner's bribe × 1.05 − our 450k gas × base fee      → est = share × Σ NET us / 30 d
```

Run it:
- `make research-ethbundle`: 90 days. Needs `ENVIO_API_TOKEN`. Bribes come from Blockscout and prices from DefiLlama, no other key.
- `ETHB_DAYS=7 make research-ethbundle`: a 7-day sample first.
- `ETHB_SOURCE=rpc make research-ethbundle`: the last ~1 day via publicnode, no key.

## VERIFIED
| What | How | Result |
|---|---|---|
| Aave Core `0x8787…4E2` · Prime `0x4e03…8B1` · EtherFi `0x0AA9…3c0` · Spark `0xC13e…987` | `ADDRESSES_PROVIDER().getPool()` == pool | ✅ all 4 (OBSERVED) |
| Morpho Blue `0xBBBB…FFCb` | code 15.6 kB + `owner()` | ✅ |
| 5 topics + 3 selectors | keccak (internal/keccak + own Python keccak in the test) | ✅ pinned |
| ETH SVR shape | block 26,467,682: tx 4 = `SecondaryRoundIdUpdated + NewTransmission + AnswerUpdated`, tx 5 = Aave liq | ✅ OBSERVED |
| SVR winner's builder payment | same tx: **32.76 ETH** to coinbase (≈ $56k at $1,712), 538 internal calls | OBSERVED |

## SMOKE RESULT (last 7,000 blocks, 2026-11-22, calm day) — NOT the answer
| | Value |
|---|---|
| liquidations | 7 (5 verified, 2 without a DefiLlama price) |
| GROSS all bots | $5 in the day (ESTIMATED) |
| class | 100 % PUBLIC_LATER (the big SVR liq above was 470 blocks before the window) |
| winners' bribe | median 97 % of GROSS per row (tiny rows: gas > bonus) |
| est. us at 5 % | **$4 / 30 d** → FAIL on this day, but 1 day says nothing (crash weeks carry the money: 608 Aave Core liqs in the 7.4 days before, OBSERVED count) |

## WHAT DECIDES (read the 90-day report.txt)
1. **OPEN $ / 30 d**: Sprint 1 said ETH Aave ≈ 92 % SVR. If OPEN GROSS is under ~$5k/30d, the gate fails even at 0 % bribe (5 % × $5k × 0.97 ≈ $240, before bribes and gas).
2. **bribe / GROSS** of the open part: Ethereum bundle winners usually give most of the bonus to the builder. At 80 %+ the gate fails.
3. **concentration**: one day or one market > 50 % → treat the number as a crash-day number, not monthly income.

## IF IT PASSES → step 2 (smallest path, ≤ 1 week)
- `config/ethereum.json`: the venues above, flash-loan source (Morpho `flashLoan`, fee 0), builder endpoints (verify each one's docs + rules before use)
- contract: the existing Liquidator style + `block.coinbase.transfer(bribe)` at the end, bribe = % of NET, `minProfit`, `targetBlock` → reverts otherwise → builders drop it → **lost bundle = $0**
- sender: `eth_sendBundle` to several builders, dry-run first (logs "would send"), OFF by default, caps + kill switch
- fork tests (forge) on ≥ 5 past PUBLIC liqs from liqs.csv, hand-checked numbers
- never sent from this session; Dumidu runs live later
