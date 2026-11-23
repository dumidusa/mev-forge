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

> ⚠️ **Status:** Ethereum **3-day sample** below (2026-11-20 → 23). The 90-day Ethereum run is in progress;
> Base / Arbitrum / Unichain need ENVIO_API_TOKEN → run on the A1 (commands at the end).

## How (tools/uniswapx_study.py · test: tools/test_uniswapx_study.py, 12 offline tests)

| Step | Method | Label |
|---|---|---|
| reactors | Uniswap/UniswapX README (2026-11-22) → on-chain check: code + `permit2()` = Permit2 + Fill seen | OBSERVED |
| fills | `Fill(bytes32,address,address,uint256)` (keccak in the test) · ETH: Blockscout (v2 pages when /api = 429) · L2: HyperSync JoinAll | OBSERVED |
| amounts | signed order found **inside any executor's calldata** (reactor+swapper words → ABI head) → resolved with the reactor's own math (cosigner overrides, decay, exclusivity override, priority scaling) · self-check vs Transfer logs 90–98 % | EXACT |
| GROSS / NET | input $ − all outputs $ (fees incl.) − gas share, DefiLlama 5-min | ESTIMATED, noisy (± tens of bps) |
| **REALIZED** | net token flow of filler contract + sender in the tx (ETH≡WETH), "flat" = no leg > 5 % of input → a DEX-callback fill | ESTIMATED, noise only on the leftover |

Why REALIZED: per-fill price margins on volatile pairs swing −130 … +65 bps (OBSERVED: USDC→ETH fills at
−130 bps, which no filler takes on purpose) → 5-min prices can't measure a few-bps margin. A callback
filler's leftover in the tx **is** its profit, so it is measured almost noise-free.

## Result — Ethereum, 3 days (sample) — OBSERVED counts, EXACT amounts, ESTIMATED $

| Reactor | Fills/30 d | Volume/30 d | Leader (count) | Exclusive (RFQ) phase | DEX-callback share | REALIZED pie, open phases |
|---|---|---|---|---|---|---|
| V2 Dutch (`0x0000…89Be`) | 56,170 | ≈ $1.5 B | 0x225a38bc 46 % (63 % of $) | **94 %**, RFQ winner fills 97 % | 26 % (sample) | ≈ $39k/30 d ⚠️ 73 % = ONE $1M fill |
| Exclusive Dutch (`0x6000…45C4`, limit orders) | 6,460 | ≈ $0.2 B | 0xeff6cb8b 22 % | 0 % (all after decay) | 62 % | ≈ $0 (p50 $0.05/fill) |
| V3 Dutch (ETH) · Excl v1.0 | 0 | – | – | – | – | – |

- **How the price is won (ETH):** 97 % of V2 orders carry an RFQ exclusive filler; fills land p50 **17 s before**
  decayStart (inside the window). Only **~6 %** of fills (≈ 105/day) are in the open phase; there the decay used
  is p50 0.20 (fills come early in the decay → competition)
- **Override** (non-quoter during the window, +100 bps p50): 27 fills in 3 days
- **Inventory vs callback:** 74 % of sampled V2 fills have NO DEX swap in the tx → market makers' inventory
  (hedged off-chain). Flat DEX-callback fills in the open phase: 41 of 124 sampled
- **Realized per callback fill:** p50 **−$0.09**, p10 −$3.08, p90 +$19 → typical fill ≈ $0 after gas;
  the money is in rare big orders ($1M DAI→WBTC: +$1,131, 11 bps) → **heavy tail, ⚠️ concentration**
- Without that one fill: ≈ $10k/30 d pie (all callback fillers) → 5 % share ≈ $530/month (ESTIMATED, before
  builder tips: Ethereum NET is an UPPER bound — coinbase tips are not logs)
- Limit-order reactor: callback-style is common (62 %) but realized ≈ $0 → crowded, no margin

**Early verdict (3 days, ETH):** borderline at best — ≈ $0.5–2k/month at 5 % only if we catch the rare
big open-phase orders; the typical open fill pays ≈ $0. Final verdict after the 90-day run + L2 chains.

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
(Ethereum 90 d runs in the cloud session; the probe polls api.uniswap.org at 1 req/s total, below the 4 RPS limit.)
Output: `results/69-uniswapx/<chain>/report.txt` · fills.csv · monthly.csv · fillers.csv · probe_report.txt ·
api_orders.csv · one log in `results/_runs/`.
