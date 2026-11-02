# 50 · I4 pull-oracle liquidations: where, how, and can we join?

**Question.** Push oracles on Base are mostly SVR auctions (R2b). Do some markets use PULL oracles (Pyth / RedStone),
where the liquidator pushes the fresh price in its own tx = an open speed race with no auction?

## 1. Where (svr_multi.py, sprint 1, biggest txs per chain × protocol, OBSERVED)

PULL share of liquidation GROSS: **HyperEVM Aave fork (HyperLend) 92 %** ($35.4k sampled) · HyperEVM Morpho 7 % ·
**every other chain 0 %**. HyperLend pull wins: USDC/WHYPE $17.8k (6 liqs, 55 % ⚠ concentration), kHYPE/WHYPE $7.4k,
UBTC/USDC $2.8k, others $3.9k. Sprint 1: HyperEVM Aave forks ≈ $12k / 30 d GROSS all bots, steady $5–14k / month.

## 2. How the winners do it (Mac, Alchemy + HyperSync, 2026-11-02, OBSERVED)

| | |
|---|---|
| market | **HyperLend** (`getMarketId` = "HyperLend Market"): pool `0x00a8…1a8b`, provider `0x72c9…170c`, oracle `0xc9fb…630e` (doctor: provider → pool + oracle ✅) |
| oracle | WHYPE + USDC sources → RedStone multi-feed adapter **`0xe4ae…c6a6`** (`getPriceFeedAdapter`) |
| winner tx | **one tx**: RedStone `ValueUpdate` (0xf36866d9 = ValueUpdate(uint256,bytes32,uint256)) → HyperLend FlashLoan → LiquidationCall → V3 swap → repay. Calldata carries the RedStone marker. (NOT Pyth: no PriceFeedUpdate log) |
| push function | `updateDataFeedsValuesPartial(bytes32[])` = 0xb7a16251 (keccak) + signed payload |
| payload | `…#1.0.0#data-packages-wrapper` · **3 signed packages per feed** (3 signers) · package time = 10 s steps · pushed 6–8 s after |
| regular pushers | 2 senders, 63 pushes / 24 h (HYPE, kHYPE, SOL, ETH, BTC, UBTC, stables) |

## 3. Can we join? — the push is OPEN ✅, the data is KEYED ⚠

- **Open:** a regular pusher's tx replayed unchanged from a **random address** at block-1 → ✅ OK (both pushers;
  `tools/redstone_check.py`). No updater whitelist: anyone with valid signed data may push.
- **Data:** the public gateways (`oracle-gateway-1/2.a.redstone.finance`) answer **403** for every service; the current
  RedStone SDK (`packages/sdk/src/data-services-urls.ts`, `fetch-data-packages.ts`) fetches prod packages only from
  **authenticated gateways with an `x-api-key` header** (`oracle-gateway.a.redstone.finance`).

**Verdict:** idea 2 is real and open on HyperLend, but it needs a **RedStone API key**. CLAUDE.md §7 / RULE 4: no paid
data → only if RedStone gives a key for free (liquidators / integrators). ⏳ Dumidu: ask RedStone (Discord / docs
contact) for a liquidator API key and its price. If free → build: fetch 3 signed packages for HYPE / kHYPE / UBTC
each 10 s, compute HyperLend health with the fresh price, dry-run "would push + liquidate", compare with winners.
Value for us (ESTIMATED): ≈ $0.8–1.5k / month (sprint-1 #2–#10 average) = cheap add-on tier.

## 4. RedStone's own settings for HyperLend (app.redstone.finance/push-feeds, 2026-11-02, OBSERVED)

HyperLend has its own relayer **`hyperevmHyperLendMultiFeed`**; its feeds (HYPE `0xb602…2c94`, USDC `0xEdC6…3add4` = the
sources HyperLend's oracle reads ✅, kHYPE_FUNDAMENTAL/USD, UBTC, BTC, ETH, SOL, USDT, USDe, sUSDe, wstHYPE, beHYPE) all
update at **0.5 % deviation or a 6 h heartbeat**. → between relayer pushes the on-chain price can lag by up to ~0.5 %:
that is the window the push-it-yourself winners take (matches the 92 %). The page says nothing about API keys.
