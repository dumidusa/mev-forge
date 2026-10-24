# R5 — Base ordering today, and how to win the same-block race

Research date: 2026-10-20. Every rule below is from a primary source (Base docs source + Base builder source +
Chainlink + Morpho contracts). Re-check monthly (LESSONS: "Chain ordering changes: re-verify, never assume").

| Source | Version read |
|---|---|
| Base docs (`github.com/base/docs`) | commit `efe7cf8`, 2026-10-20 |
| Base builder / sequencer code (`github.com/base/base`, `crates/builder`, `crates/execution/txpool`) | commit `e815775`, 2026-10-20 (main; deployed version may lag) |
| Chainlink `OCR2Aggregator.sol` (`smartcontractkit/libocr` contract2) | master, 2026-10-20 |
| Morpho `Morpho.sol`, `MorphoStorageLib.sol` (`morpho-org/morpho-blue`) | main, 2026-10-20 |
| Our data | study 02 (`results/02-base-morpho-deep`, 2025-10-01 .. 2026-10-14) |

---

## 1. The problem in one picture

```text
          one Base block = 2 s = ~10 Flashblocks ("pieces") of 200 ms
 ├─ FB1 ─┼─ FB2 ─┼─ FB3 ─┼─ FB4 ─┼ … ┼─ FB10 ─┤ block N sealed
             ▲  ▲                              │
             │  └ winner's liquidation, 2–8 txs later (study 02)
             └── Chainlink price update                ▼
                                          a bot that reads finished blocks sees it here
                                          → its tx lands in block N+1 → too late
```

OBSERVED (study 02, liquidations with bonus ≥ $1k = 75% of all bonus):

| | USDC/cbXRP | USDC/WETH |
|---|---|---|
| won in the same block as the price update | 61% | 90% |
| txs between the update and the winner (median per top bot) | 5–40 | 2–8 |
| winner priority fee (median per top bot) | 0.002–0.18 gwei (one bot: 90 gwei) | 0.01–0.18 gwei |

→ Most of the money is won by bots that were **already waiting** when the price update landed.

## 2. How Base orders transactions (EXACT, official docs)

| Rule | Source |
|---|---|
| Flashblocks are **always live**: blocks are built in 200 ms pieces, each a priority-fee auction | `specifications/flashblocks.mdx`, `transactions/transaction-ordering.mdx` |
| Once a piece is broadcast, its order is **locked**; a later, higher-fee tx cannot go into an earlier piece | `transaction-ordering.mdx` |
| **Dynamic mempool**: order is by fee *at the time of selection*; "arrival timing matters as much as fee" inside a 200 ms window | same |
| Apps read Flashblocks via their provider: `eth_subscribe("newFlashblocks" / "pendingLogs")`, `pending` tag | `api-reference/flashblocks-api/*` |
| **Validity transactions** (Cobalt hard fork, **Base Mainnet 2026-09-30**): `base_sendRawTransactionValidity` = signed tx + storage / balance / block / Flashblock-index predicates; submit to `https://mainnet-sequencer.base.org` | `build-transaction/*`, `upgrades/cobalt`, docs git history (warning "mainnet not confirmed" removed 2026-09-30) |
| A tx that is not included pays nothing; an included tx pays fees even if it reverts | `build-transaction/fees-ordering-and-lifecycle.mdx` |
| Every validity tx needs a `block_number` upper bound ≤ **60 s** ahead; at most **64** predicates | docs + `txpool/src/validity.rs` (`DEFAULT_MAX_VALIDITY_EXPIRY_SECS = 60`, `DEFAULT_MAX_VALIDITY_PREDICATES = 64`) |
| **Denim** hard fork: Sepolia **2026-10-21**, Mainnet **planned Nov 2026** → real 200 ms blocks; Flashblocks API and `pending` go away | `upgrades/denim/*` |

### What the builder does with a waiting validity tx (EXACT, builder source)

```text
validity tx arrives, predicate false ──► PARKED (no fee; its sender's nonce lane is blocked)
every committed tx ──► "which parked txs watch a slot this tx changed?"           (context.rs: affected_by_state)
                       └─► re-check ──► true ──► PROMOTED "back at its priority position" (best_txs.rs)
                                               → can be the very next tx after the price update, same piece
limit: 10 ms of predicate checks per piece (predicate_eval_hard_cutoff); the rest wait for the next piece
```

So since 2026-09-30 **anyone** can wait for a price update *inside the sequencer*, for free, and be promoted right after it.
Before Cobalt the same effect needed spam (send early, revert and pay gas until the price moves) — R3 measures that.

## 3. The options, compared

| | A. Block-level (today's `liqbot detect`) | B. Flashblocks reaction | C. Pre-sent spam | **D. Validity tx** |
|---|---|---|---|---|
| sees the price update | after the block (~2 s+) | ~200 ms after its piece | never needs to | never needs to |
| lands | next block at best | a later piece of the same block | right after the update (if its fee wins) | right after the update (if its fee wins) |
| cost when it loses | nothing (not sent) | nothing / a revert | **gas of every failed try** | **nothing** (never included; position predicate) |
| competes for (study 02 classes) | LATER + NO-UPDATE (+ NEXT-BLOCK) | + SAME-LATER | + SAME-NEXT | + SAME-NEXT |
| works after Denim | ✅ (200 ms blocks) | ❌ (API removed) → becomes A at 200 ms | ✅ | ✅ (storage predicates; re-verify on Sepolia) |
| build effort | done | medium | medium | medium (slots + signer + resubmit loop) |
| new data source needed | no | Flashblocks WS | no | no |

**D dominates C** (same position in the block, no wasted gas) and **beats B** for price-driven liquidations.
A/B are still needed for liquidations that are *not* caused by a price update (interest, borrower actions, new markets).

## 4. Recommended design: "wait inside the sequencer"

```text
for every position within ~1 oracle step of liquidation (W2.2 index tells which):
   X  = exact feed answer that makes it liquidatable      (validity.FindTrigger: exact oracle + Morpho math)
   tx = liquidate(position, best size)   pre-built, pre-signed, gas-optimised   (W4 contract, W5 signer)
   predicates:
     1  aggregator s_transmissions[r+1].answer  > 0         (the NEXT update exists)
     2  aggregator s_transmissions[r+1].answer <= X         (and it crosses the line)
     3  Morpho position word == now                         (nobody liquidated / repaid first → else never included)
     4  block_number <= now + ~58 s                          (Base limit 60 s)
   send with base_sendRawTransactionValidity, one waiting tx per sender wallet (nonce lanes)
re-send: every ~50 s, after every AnswerUpdated (r moves), after every position change
```

Slot formulas (EXACT from source; proven live by `liqbot validity-check` before use):

| Value | Slot | Source |
|---|---|---|
| Morpho `position[id][user]` borrowShares (low 128) + collateral (high 128) | `keccak(user, keccak(id, 2)) + 1` | `MorphoStorageLib.positionBorrowSharesAndCollateralSlot` |
| Chainlink `s_transmissions[round]` answer (int192, low 192 bits) | `keccak(uint32 round, base)`; `base` found per aggregator | `OCR2Aggregator.sol` struct `Transmission` |
| next round | `latestRoundData().roundId + 1` on the aggregator (not the proxy) | `OCR2Aggregator.sol` `latestAggregatorRoundId++` |

## 5. Economics: it becomes a fee auction

Everyone waiting on the same price slot is promoted at the same moment → **highest priority fee per gas first**.
So the edge moves from "fastest" to:

| Edge | Why it matters |
|---|---|
| **gas efficiency** | the fee is *per gas*; a 300k-gas liquidation can bid 2× the gwei of a 600k one for the same $ |
| **exact X** | a too-high X gets included and reverts (pays gas); a too-low X misses. Ours is exact (binary search over exact math) |
| size to DEX depth + collateral exit (R1) | a higher NET allows a higher bid |
| coverage (every market, new markets W2.5) | the long tail has fewer waiting rivals (LESSONS: niches) |

Example (ASSUMED ETH = $4,000, gas used 600k, NET before bid $86 on a $100 GROSS cbXRP liquidation, R1 keeps 86%):
max priority fee = $86 / (600,000 gas × $4,000 per 1e9 gwei) ≈ **36 gwei**; at 300k gas ≈ **72 gwei**.
Study 02: most winners paid < 0.2 gwei (pre-Cobalt), one paid ~90 gwei and spent $14.5k for $60.5k bonus (OBSERVED).
→ R6 (P(win) vs fee) must be re-measured **after** 2026-09-30; that is the number that decides real profit.

## 6. Risks and open questions

| # | Risk / unknown | How we find out | Status |
|---|---|---|---|
| 1 | Deployed sequencer may differ from `main` (e.g. resting-predicate mode, eval budget) | Base Sepolia end-to-end test (free) before mainnet | ⬜ W5 |
| 2 | Code has an optional **EIP-712 sender signature** for predicates (`ValiditySignatureMode`); docs don't require it yet | watch docs; signer supports it before W5 | ⬜ |
| 3 | Some Base feeds may be Chainlink **DualAggregator** (SVR) with another layout | `liqbot validity-check` proves each aggregator | ⏳ you run it |
| 4 | Others already use validity txs → bids rise, our share falls | `sameblock_study.py` before/after Cobalt + R3 failed attempts + R6 | ⏳ |
| 5 | Denim (Nov 2026) changes blocks to 200 ms; Flashblocks gone | test on Sepolia (Denim live there 2026-10-21) | ⬜ |
| 6 | Two updates in one block (round r+2) | re-send after every update; rare | design |
| 7 | Many waiting txs on one slot: 10 ms eval budget per piece → some promoted one piece later | measure with `flashwatch` | ⏳ |
| 8 | Pre-signed txs need the key loaded and a wallet pool | W5 safety rules (3 keys, caps, kill switch) | ⬜ W5 |

## 7. Measurements (what you run) and decision gates

| Step | Command | Gate |
|---|---|---|
| prove slots | `./bin/liqbot validity-check --ping-sequencer` | all feeds PASS, positions 0 mismatches, method exists |
| race shape live | `./bin/liqbot flashwatch -duration 2h` | share SAME-PIECE-NEXT-TX vs LATER-PIECE; ms budget |
| race shape history | `python3 tools/sameblock_study.py` (study 02 CSV) | $/30d per method; trend; before/after Cobalt |
| R3 failed attempts | `make research` (full) | do same-block winners spam (pre-Cobalt) or not (post)? |

Decision:
- SAME-NEXT big and stable → build **D** in W4–W5 (contract gas-optimised, validity signer, resubmit loop). Most likely.
- LATER-PIECE big → add **B** cheaply (we already parse the stream).
- NO-UPDATE / LATER big → today's `detect` already competes; tune speed only.
