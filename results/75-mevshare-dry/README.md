# 75 · MEV-Share backrun DRY RUN (track #3 step 1)

**Question:** for every MEV-Share hint with a visible Uniswap V2 / V3 swap on a pool we model, what is the best
2-pool backrun (size, GROSS, NET after gas + bid)? Then, did the hint land, and was it backrun, by whom?

Tool: `liqbot mevshare-dry` (cmd/liqbot/mevshare_dry.go). It never signs or sends anything. No keys.

```text
SSE hint ──► V2/V3 swap with amounts on a watched pool? ──no──► counted (hidden / other DEX / not watched)
               │ yes (unknown pool: load its pair's pools on the fly, tokens marked * = UNVERIFIED)
               ▼
   clone the pair's pools (book head) ──► hint swap = tx 0 ──► backrun.Replay ──► best 2-pool cycle
   (V3: the log IS the new state · V2: reserves + in − out)                       size · GROSS · NET
                                                                                   └► "WOULD SEND" if NET ≥ $0.10
block N ──► receipts ──► book (exact) + replay of the real block (the real gap at the user's tx)
                     └► landing check: hint's swap log (pool + topic + data) in N? tx index · next tx = rival?
```

NET = GROSS − gas × base fee − bid · bid = 90 % × (GROSS − gas) to the builder (ASSUMED) · gas 250k (ASSUMED,
step 2 fork tests replace it).

## Checks (2026-11-23, this cloud session, public RPC)

| Check | Result | Label |
|---|---|---|
| unit tests (V2 maths, hint → state, NET, landing, selftest pick) | pass, hand-computed (V2 backrun: profit 2,144.431969 Y, NET $213.69) | EXACT |
| book vs replay end state, mainnet | 1,320 / 1,320 (selftest 4 min) · 2,004 / 2,004 (live 5 min) | OBSERVED |
| `-selftest`: first swap per pair in each block = a fake hint, decided on the pre-block state | 52 hints, 52 landed; the one gap: predicted **$0.0126**, real block **$0.0126** | OBSERVED |
| real hints carry swap amounts? (60 s sample, 767 hints) | 45 V2 + 39 V3 swaps WITH data · 10 V3 hidden (`0x`) | OBSERVED |

## First live window (15 min, 2026-11-23 ~10:17 UTC) — too short for $, only "does it work"

All OBSERVED unless marked.

| Line | 15 min |
|---|---|
| hints · swap hints | 12,974 · 1,291 (≈ 1.25M hints/day, ≈ 124k swap hints/day ESTIMATED ×96) |
| V2/V3 amounts hidden · other DEX only · pool not watched | 109 · 271 · 583 |
| evaluated on our pools (start 61 pools / 12 pairs → 133 / 38 after 26 found from hints) | 328 |
| gaps ≥ $0.50 after a hint | **0** (biggest $0.16, XEN*/WETH) |
| landed within 3 blocks | 225 / 328 (69 %) |
| next tx touched the pair (rival backrun) | 8 (4 % of landed) · 0x5597…9ce5 6, 0x1f2f…f387 2 ⚠️ one = 75 % |
| real blocks, all senders: gaps ≥ $0.50 | 1 (biggest **$174.68 WXRP*/WETH**, not from a hint) |
| book vs replay end state | 7,481 / 7,481 exact |
| decision time, hint → decided | p50 647 ms · p90 1.85 s ⚠️ (queue behind block RPC + pool lookups; fixed, see below) |

```text
── mevshare-dry (FINAL, 15m0s, OBSERVED unless marked) ──
hints 12974 · swap hints 1291 · V2/V3 amounts hidden 109 · other DEX only 271 · pool not watched 583 · evaluated 328 (no gap ≥ $0.50: 328)
book: 133 pools on 38 pairs (discovered 26, lookups failed 0) · blocks 78 (fails 10) · replay end state exact 7481 / 7481 · V2 hint off-state 0
real blocks (all txs on our pools, any sender): gaps ≥ $0.50 1 · closed by the next tx on the pair 0 · biggest gap seen $174.6754 (WXRP*/WETH) · biggest after a hint $0.1625 (XEN*/WETH)
decision time (hint received -> decided, incl. queue): p50 646.683ms p90 1.851447s max 4.679334s
finished rows 328 · landed 225 (69 %) · next tx touched the pair (a rival backrun) 8 (4 % of landed)
```

## Second window (10 min, after the latency fix: block RPC in its own goroutine)

| Line | 10 min (OBSERVED) |
|---|---|
| hints · swap hints · evaluated | 10,391 · 815 · 222 |
| gaps after a hint ≥ $0.50 | **11**, GROSS p50 $0.93 · max $1.17 · sum $9.11 → none had NET ≥ $0.10 after gas (WOULD SEND 0) |
| real blocks, all senders: gaps ≥ $0.50 | 23 (8 closed by the next tx) · biggest **$1,504 USDC/WETH**, not from a hint |
| landed · rival backrun | 106 / 222 (48 %) · 16 (15 % of landed), 4 bots, top 31 % |
| decision time, known pools | p50 **2.3 ms** (was 647 ms) · p90 2.0 s ⚠️ |
| decision time, after a pool lookup (19 hints) | p50 1.7 s |
| replay exact | 4,313 / 4,313 |

⚠️ p90 2 s: a pool lookup (RPC, ~1.7 s) still runs inline and the hints behind it wait. OK for a dry run (it measures
$); must go async before live sending (step 3).

## What this means (so far)

- Matches results/66 (est. you ~$187/month): 2-pool V2/V3 backruns of MEV-Share hints are SMALL. 15 min proves
  the tool, not the money. → the 24 h run on the A1 decides.
- `pool not watched` is big (216 of 489 swap hints in 5 min): most are long-tail tokens with ONE pool on our
  venues (no 2nd pool = no 2-pool arb). Multi-hop (A → WETH → B) and V4 are the next coverage levers, but only if
  the 24 h data shows money near them.

## Run

```bash
./bin/liqbot mevshare-dry -duration 24h
```

Out: `results/75-mevshare-dry/mevshare_dry_<block>.csv` (one row per hint × pair, git-ignored) + raw hints
`raw-YYYYMMDD.jsonl.gz` + a report every 10 min on stdout.

## A1 dry run 4.7 h (Dumidu, 2026-11-24, OBSERVED unless marked)

WOULD SEND 40 · NET p50 $0.27 p90 $2.23 · sum $51.64 (≈ $264/day IF we won every one, ESTIMATED ×5.1) · prediction
exact p50 1.00 · top rival 13 %.

Gas correction (step 2 fork test): the real call is 308k–474k + 21k, not 250k (ASSUMED). At today's base fee
(p50 0.124 gwei, OBSERVED) the extra 100k gas = 100k × 0.124 gwei × $1,694 ≈ **$0.02 per row** → about −$0.8 on the
40 rows: the result holds. On a 5 gwei day the same 100k gas costs $0.85 per row: then most of these rows are gone.

## Step 2 + 3 (2026-11-24): contract + bundle sender built, nothing sent yet

- contracts/src/EthBackrun.sol (contracts/README.md): Morpho flash → 2 hops → repay → WETH bid to coinbase → rest to OWNER
- `mevshare-dry -live on`: bundles to relay.flashbots.net (format verified from the Flashbots sources), every gate +
  cap in internal/mevshare/guard.go, docs/MEVSHARE_LIVE.md (keys, ETH needed, steps), tools/mevshare.sh
- live gates proven on an anvil fork with the deployed contract (relay pointed at a dead local port: nothing left the box)

⚠️ `-selftest` $ is NOT money (found 2026-11-24): it takes each block's first swap per pair as a fake hint, which can be
a sandwich FRONT leg. Example, block 26,485,186, USDC/WETH 0.01 % pool: tx 1 sells 100.75 WETH, tx 2 (victim) swaps
0.84 WETH, tx 3 (same sender as tx 1) buys 100.77 WETH back → selftest showed a "$2,169 GROSS gap, rival = tx 2".
The gap was real (prediction = replay, ratio 1.00), but it belonged to the sandwicher's own back leg. MEV-Share hints
are Protect users, not sandwich legs. Use selftest only to check plumbing + exactness.

## 24 h dry run, landed-only pie (A1, 2026-11-26, `tools/mevshare_landed.py --recheck`, OBSERVED unless marked)

| | rows (hints) | NET / 24 h | /30 d at 100 % | 30 % win (ASSUMED) | 10 % |
|---|---|---|---|---|---|
| all WOULD SEND (upper bound) | 238 (140) | $300.54 · p50 $0.28 p90 $4.91 | $9,018 | $2,705 | $902 |
| **user tx LANDED (lower bound)** | 42 (26) | **$51.13** · p50 $0.13 p90 $2.23 | $1,534 | **$460** | $153 |

- Break-even for $100/month: win share ≈ 6.5 % (ESTIMATED, landed only).
- LOWER bound: only 33 of 220 "not landed" rows could be rechecked (187 had no raw hint); 24 of those 33 HAD landed
  (73 %) → most "not landed" are detection misses. Cause of the missing raw hints: the raw cap counted UNCOMPRESSED
  bytes (1 GB ≈ a few hours) → fixed 2026-11-26 (compressed bytes on disk, `-raw-max-gb 3`, a warning when hit).
- ⚠️ concentration: WETH/USDT = 64 % of the landed NET, top row $16.19 = 32 %. Without the top row: $314/month at 30 %.
- ⚠️ 21 of 42 landed rows are unverified tokens (Mog*, TEL*, POPO*): live refuses them by default. Verified only
  (WETH/USDT + USDC/WETH) ≈ $36/day → $325/month at 30 %, $108 at 10 % (ESTIMATED).
- rival took the next tx 7 / 42 (17 %) · real gap / predicted p50 1.00 (n 18) · would-send hints with the user's tx hash 8 / 26.
- Verdict: ≥ $100/month holds down to a ~10 % win share even verified-only → GO for a capped live start; the real
  win share only comes from live sends. (CLAUDE.md §6: < $500 = no extra work → no more building for it until live data.)
