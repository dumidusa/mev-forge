# 72 — Idea F: HyperEVM DEX arbitrage (is it worth a module for us?)

DATA STUDY ONLY: read-only, never sends a tx. Public RPC `rpc.hyperliquid.xyz/evm` (no key) + DefiLlama.
Tool: `tools/hyperevm_arb_study.py` (13 offline tests: `tools/test_hyperevm_arb.py`) · `make research-hyperarb`
(`HYPERARB_DAYS=1` = ~30 min sample, `7` = default). Out: `<date>_<N>d/report.txt` (+ CSVs, git-ignored).

```text
headers (every 2,000th + 3 runs of 200)  ──► small vs big blocks, base fee, timestamps
eth_getLogs (13 swap kinds + flash + V3 Mint, ≤ 1,000 blocks/call) ──► pools: token0/1 + factory() (Multicall3)
   ──► factory VERIFIED (getPair / getPool / poolByPair returns the pool) + name() of the V2 LP / V3 position NFT
   ──► arb = l2_arb_scan.detect_arb (≥ 2 pools, no token negative, profit in the token paid first)
   ──► receipts (gas $) ──► NET · winners · trigger (same block / +k blocks) · gap after big swaps · spam sample
```

## Result: 1 day (2026-11-22 03:35 → 11-23 03:35 UTC, blocks 51,912,380..52,000,220) — 7 days: see below

| Question | Answer | Label |
|---|---|---|
| Blocks | small: **1 s, 3M gas** · big: **30M gas every 61 blocks (~60 s)**, 1.8 % of blocks · one block-number chain | OBSERVED (600 headers) |
| Gas | base fee **0.1 gwei** · arb tx p50 252k gas at 0.19 gwei = **$0.0032** (p90 $0.021) | OBSERVED, $ ESTIMATED |
| Venues (19 factories, all but one VERIFIED on-chain) | PRJX V3 38k swaps · Nest (Algebra) 24k · `0x07e6…` CL 21k · Algebra-NPM `0x5f95…` 11k · HyperSwap V3 9.8k · Hybra 6.4k · HyperSwap V2 2.8k · UltraSolid CL · Ring V2 · Ramses (not verified) | OBSERVED |
| Arb txs | **3,463 / day**, 22 bots | OBSERVED |
| GROSS / gas / NET (all bots) | $90 / $62 / **$28 per day = $843 / 30 d** | ESTIMATED |
| NET per arb | p10 $0.0000 · **median $0.0003** · p90 $0.0078 · max $4.47 | ESTIMATED |
| Leader | 28 % of NET (2,820 arbs, 1 EOA) · top 5 = 76 % | OBSERVED |
| When arbs land | same block 8 % (43 % of $) · +1 block 29 % (34 % of $) · +2..20 48 % · none 6 % | OBSERVED |
| Gap after a big user swap (≥ $5k, 1,669) | **64 % never arbed within 50 blocks**; when arbed p50 12 blocks (~12 s), p90 36 | OBSERVED |
| Spam (600 blocks of receipts) | 592 of 2,750 txs failed (all senders); top bot 5 failed / 37 ok, failed gas ≈ $0.002 | OBSERVED |
| Flash sources | **Morpho Blue free** (756 FlashLoan / day, used by the top arb) · HyperLend 4 bps (`FLASHLOAN_PREMIUM_TOTAL`, on-chain) · V2/V3 flash swaps = pool fee · `0xBA12…` has code, 0 FlashLoan events (identity not verified) | OBSERVED |
| Concentration | ⚠ WHYPE/USDC = 42 % of NET · ⚠ 2026-11-22 = 72 % of NET (window split over 2 dates) | OBSERVED |
| **Est. for us** (NET / month) | 5 % **$42** · 10 % **$84** · 20 % **$169** | ESTIMATED (share ASSUMED) |

Hand check (EXACT): top arb tx `0x25e9e638…` = Morpho flash 3,923.20 USDC → 63.11 WHYPE (pool `0x5a177c…`) →
3,927.73 USDC (pool `0x6c9a33…`) → repay → **4.531628 USDC** profit to a sink wallet. The script said GROSS $4.53.

## Verdict (first-dollar mode: ≥ $100 / month for us, ≤ 1 week build, a loss costs cents)

| Check | Value | Pass? |
|---|---|---|
| est. NET for us at 10 % | ~$84 / month | ❌ (< $100) |
| a lost try | ≤ $0.003 gas | ✅ |
| build | ≤ 1 week (Morpho flash + 2-pool V3/Algebra route) | ✅ |
| capital | $0 (Morpho flash is free) | ✅ |

**❌ (1 day) — the shape fits us perfectly, but the whole market is ~$28/day NET for ALL bots.** Gaps stay open
for seconds (no same-block race needed), yet they are worth fractions of a cent. Only the 20 % share clears $100,
and a 20 % share against a leader with 2,820 arbs/day is not a first-month number. 7-day result decides.

## Not seen (honest)

Arbs with a HyperCore leg (CoreWriter / spot precompile — needs capital on HyperCore anyway) · 3,938 of 124,923
swaps (3 %) on pools without `factory()` (V4-style / custom PMMs: e.g. `0x8f10b468…`, `0x76abc66e…` emit events we
do not decode) · inventory arbs that end in another token (not "no token negative") · official Hyperliquid docs
(host blocked from the cloud session: the dual-block design above is MEASURED, not read) · `eth_getTransactionCount`
ignores the block tag on this node (always latest, OBSERVED) → spam = sampled receipts only.

## 7 days

Running (`HYPERARB_DAYS=7`): added here when done.
