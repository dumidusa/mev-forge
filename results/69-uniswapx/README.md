# 69 — UniswapX filling (idea B): worth a module for a no-inventory filler?

**Question:** with ~$50, no token inventory, free infra, can we fill UniswapX orders through the reactor
callback (input arrives first → swap it on a DEX → pay the user) for **≥ $500/month NET**?

```text
user signs order ─► RFQ: quoters bid (permissioned) ─► winner gets EXCLUSIVE window (~24 s ETH, ~2-4 s V3 chains)
                                                         │ (others may fill only by paying +override bps)
                                                         ▼
                                      open Dutch decay (~1 min) ─► anyone: execute / executeWithCallback
                                      ▲ OUR only entry (no quoter status, no inventory → callback + DEX)
```

> ⚠️ **Status:** Ethereum **90 days done** (2026-08-25 → 11-24, 165k fills). Base / Arbitrum / Unichain need
> ENVIO_API_TOKEN → run on the A1 (commands at the end). Lead time (API order seen → fill) not measured yet.

## How (tools/uniswapx_study.py · test: tools/test_uniswapx_study.py, 12 offline tests)

| Step | Method | Label |
|---|---|---|
| reactors | Uniswap/UniswapX README (2026-11-22) → on-chain check: code + `permit2()` = Permit2 + Fill seen | OBSERVED |
| fills | `Fill(bytes32,address,address,uint256)` (keccak in the test) · ETH: Blockscout (v2 pages when /api = 429) · L2: HyperSync JoinAll | OBSERVED |
| amounts | signed order found **inside any executor's calldata** (reactor+swapper words → ABI head) → resolved with the reactor's own math (cosigner overrides, decay, exclusivity override, priority scaling) · self-check vs Transfer logs 90–98 % | EXACT |
| GROSS / NET | input $ − all outputs $ (fees incl.) − gas share, DefiLlama 5-min | ESTIMATED, noisy (± tens of bps) |
| **REALIZED** | net flow of filler contract + sender in the tx: Transfers + WETH Deposit/Withdrawal + native ETH (internal txs, for the tail and cut log lists) · "flat" = no leg > 5 % of input → a DEX-callback fill | ESTIMATED, noise only on the leftover |
| sample | per reactor: **top 25 by \|price GROSS\| always checked** (tail) + 400 random open-phase fills (body, scaled) + 100 others | body CI by bootstrap |

Why REALIZED: per-fill price margins on volatile pairs swing −130 … +65 bps (OBSERVED: USDC→ETH fills at
−130 bps, which no filler takes on purpose) → 5-min prices can't measure a few-bps margin. A callback
filler's leftover in the tx **is** its profit, so it is measured almost noise-free.

## Result — Ethereum, 90 days — OBSERVED counts, EXACT amounts, ESTIMATED $

| Reactor | Fills/30 d | Volume/30 d | Leader (count) | Exclusive (RFQ) phase | DEX-callback share | REALIZED pie/30 d, open phases (all callback fillers) |
|---|---|---|---|---|---|---|
| V2 Dutch (`0x0000…89Be`) | 34,987 | ≈ $1.12 B | 0x225a38bc 45 % (66 % of $) | **92 %**, RFQ winner fills 96 % | 41 % (sample) | body ≈ **$18.5k** (90 % CI $9–30k) + tail ≈ $104k ⚠ = **ONE fill** |
| Exclusive Dutch (`0x6000…45C4`, limit orders) | 20,177 | ≈ $0.13 B | 0xa2233dbf 38 % | 0 % (all after decay) | 91 % | ≈ **$13.2k** (body $12.4k, CI $4.6–25k) |
| V3 Dutch (ETH) · Excl v1.0 | 0 | – | – | – | – | – (presence check timed out → ASSUMED idle, 0 in every sample) |

**Why the tail matters (OBSERVED, 2026-10-29 crash night):** one swapper sold ≈ $275M USDT → ETH through 4 orders
in 10 min. ETH went $2,302 → $2,566 (+11 %) in 9 min, so 5-min prices showed a fake "$9.2M margin" on the $100M fill.
On-chain the fillers kept: **$100M fill → $0** · $50M → $491 · **$75M (after decay, permissionless) → +119 ETH ≈ $305k**.
→ price-based NET (≈ $6.3M/30 d) is useless here; only REALIZED counts. That one fill = 83 % of the V2 pie.

| Number | Value | Label |
|---|---|---|
| V2 open-phase fills (where we could compete) | 8,354 / 90 d ≈ 2,800/30 d · 54 callback fillers, top 12 % | OBSERVED |
| V2 open-phase decay used when filled | p10 0.03 · **p50 0.18** · p90 0.78 → filled early in a ~1 min decay (a race) | EXACT |
| V2 realized per callback fill (body) | p10 −$0.98 · **p50 $0.85** · p90 $28 · top 5 fills = 64 % of the sum ⚠ | ESTIMATED |
| Excl realized per callback fill | p10 $0.00 · **p50 $0.08** · p90 $0.42 · 33 fillers, top **46 %** | ESTIMATED |
| gas per fill | V2 p50 $0.22 · Excl p50 $0.05 (low gas now) | ESTIMATED |
| priority fee | V2 maxPriorityFee p50 0.35 gwei, p90 2.25 gwei; direct builder tips (ETH transfers) NOT seen → NET = UPPER bound | OBSERVED |

**Steady pie without the one whale fill** ≈ V2 $18.5k + V2 tail rest ≈ $2k + Excl $13.2k ≈ **$34k/30 d** (all callback fillers).

| Our share (ASSUMED) | 2 % | 5 % | 10 % |
|---|---|---|---|
| est. for us, NET/month (ESTIMATED, UPPER bound) | ≈ $0.7k | ≈ $1.7k | ≈ $3.4k |

**Verdict (Ethereum, 90 d):** ⚠ **cheap add-on band ($500–2k)**, not a focus. The money is thin (p50 $0.08–0.85
per fill) and heavy-tailed (top 5 body fills ≈ 2/3; one crash-night fill = $305k). Open-phase fills are a race
(54 callback fillers on V2, decay used p50 0.18). It only pays if we see orders early → lead time from the API probe
decides. Final verdict after the L2 runs (Base / Arbitrum / Unichain = Dutch V3, 2–4 s exclusivity).

<details><summary>3-day sample (2026-11-20 → 23), kept for comparison</summary>

V2: 56,170 fills/30 d · exclusive 94 % · flat callback realized p50 −$0.09 · pie ≈ $39k/30 d, 73 % = one $1M
DAI→WBTC fill (+$1,131). Excl: realized ≈ $0 (p50 $0.05). → 3 days were too short: the 90-day tail and body differ.
</details>

## 5. Can we see orders before the fill? (docs, Uniswap/docs repo, 2026-11-22)

| Fact | Source |
|---|---|
| `GET https://api.uniswap.org/v2/orders?orderStatus=open&chainId=<id>&orderType=<Dutch_V2 \| Dutch_V3>&limit=50` | filling/overview.mdx |
| **no API key**, **4 RPS** max (above → 429, rolling 5-min window, do not retry), cached, **last 50 orders** only | filling/faq.mdx |
| webhooks **deprecated**, no new integrations; WebSocket "being explored" | filling/faq.mdx |
| ETH = Dutch_V2; Arbitrum, Base, Unichain (+ Arc, Avalanche, BNB, Ink, Monad, Robinhood, Tempo) = **Dutch_V3** | filling/overview.mdx |
| **Priority orders (Base/Unichain) deprecated** → RFQ + Dutch V3 everywhere | overview.mdx, priority page |
| exclusivity ETH ≈ 24 s (2 blocks); V3 chains ≈ 2–4 s; decay ≈ 1 min, then expiry | concepts/auction-types.mdx |
| quoters = vetted by Uniswap Labs, ≥ 5 exclusive fills in Beta, 500 ms quote budget, fade circuit breaker | become-a-quoter.mdx |

api.uniswap.org is blocked from the cloud (proxy 403) → **lead time (order seen → fill) not measured yet**:
`--probe-minutes 30` on the A1 polls the API at 1 req/s and matches orders with on-chain fills.

## Run on the A1 (needs ENVIO_API_TOKEN in env; no other key)

```bash
cd ~/mev-forge && git fetch origin claude/uniswapx-study && git checkout claude/uniswapx-study && git pull
```
```bash
UNIX_CHAINS=base,arbitrum,unichain UNIX_DAYS=3 make research-uniswapx
```
```bash
UNIX_CHAINS=base,arbitrum,unichain UNIX_DAYS=90 make research-uniswapx
```
```bash
python3 tools/uniswapx_study.py --chains ethereum,base,arbitrum,unichain --probe-minutes 30
```
(Ethereum 90 d is done in the cloud session — no need to re-run it; the probe polls api.uniswap.org at 1 req/s total, below the 4 RPS limit.)
Output: `results/69-uniswapx/<chain>/report.txt` · fills.csv · monthly.csv · fillers.csv · probe_report.txt ·
api_orders.csv · one log in `results/_runs/`.
