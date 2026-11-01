# 48 · I12 profit doors: which contracts pay their CALLER on Base?

**Why.** Board ideas I9 (keeper bounties), I10 (fee auctions), I12 (hidden doors), R16 (Dutch auctions) all ask the
same thing: which public function pays whoever calls it? Big bots know the famous doors (liquidations, DEX arb);
small unknown ones = our niche (CLAUDE.md §9). `tools/door_scan.py` · `make research-doors` · public receipts, no keys.

```text
every tx: caller set {from, to} → tokens IN − tokens OUT (Transfer logs + native ETH value) × DefiLlama price = GROSS
   payer = who sent the most $ in → kind:
   liquidation · DEX arb · 1-swap trade (CEX–DEX) · own funds (LP burn/collect, withdraw, deposit receipt, unstake,
   bridge-in, USDC/EURC/cbBTC mint) · wallet transfer (no code / token call / bare payout) · trade (unknown DEX) · door?
   ⭐ = door?, ≥ 3 txs, ≤ 5 callers
```

## Run 1 — Base 2026-11-01 10:21–10:51 UTC (**Sunday**, 900 blocks) · `sun-1101/report_53369562.txt`

What the filters removed (all OBSERVED amounts, USD ESTIMATED): own funds ≈ $355M in 30 min (LPs pulling liquidity,
withdrawals, bridge mints) · wallet transfers $435k · then the real kinds: DEX arb $8.3k · 1-swap trade $7.1k.
False doors found and fixed on the way: V3 Burn + Collect · USDC mints · custody payouts · Aave supply (aToken mint).

**⭐ doors left: 7, GROSS $205 in 30 min ≈ $9.9k/day all callers (ESTIMATED, weak)**

| payer (Basescan) | event | txs | callers | ≈ $/day | median | read |
|---|---|---|---|---|---|---|
| [0x78eb…40f6](https://basescan.org/address/0x78ebda137c73c6c8cd233052b220a739eb4540f6) | none (Transfer only) | 4 | 4 | 7,217 | $36.69 | ⚠ no own event, 4 different callers → likely a claim / distributor (own money) — check |
| [0x7796…7853](https://basescan.org/address/0x7796fc53b75960a9762ba267c19f5da9868b7853) | 0x121cb44e | 13 | 2 | 1,008 | $1.70 | repeat, 2 bots → **door?** |
| [0x4ad4…021f](https://basescan.org/address/0x4ad4efa871b9a9d943cd69fd779c4d0230eb021f) | 0x2d491e87 | 13 | 1 | 592 | $0.86 | one bot → **door?** |
| [0xf101…13c0](https://basescan.org/address/0xf101d8e533b8bc7a28ab9a8656247619f39113c0) | 0x74ceb617 | 6 | 3 | 568 | $1.97 | **door?** |
| [0x663d…c251](https://basescan.org/address/0x663dc15d3c1ac63ff12e45ab68fea3f0a883c251) | 0xdde2f371 | 3 | 3 | 419 | $2.91 | **door?** |
| [0x7f84…7a09](https://basescan.org/address/0x7f84b6cd975db619e3f872e3f8734960353c7a09) | 0xf196aa03 | 3 | 1 | 51 | $0.28 | small |
| [0xad4c…4781](https://basescan.org/address/0xad4c87feedad39597281b898f0ae8ee2e3ab4781) | 0xcad09799 | 6 | 5 | 5 | $0.01 | ≈ $0 |

**Read:** the 4 rows marked **door?** ≈ **$2.6k/day for all callers together** (ESTIMATED from 3–13 txs each in
30 min of one Sunday = very weak). Not one is a known protocol name (no name() / symbol()); the cloud cannot reach
Basescan / 4byte, so each needs a hand check: verified source? who may call? does it need capital / a whitelist?
Also open: one-off big payers with event `0xc5a41753` ($1–11k, 1 tx each) — maybe intent / bridge repayments.

## Next

| step | what | decides |
|---|---|---|
| hand check | open the 5 Basescan links: contract name, verified source, the function the bot calls | real door or not |
| repeat | `make research-doors` on 2–3 more windows (a weekday, NY hours) | does each door repeat? |
| if a door repeats ≥ $500/month for us | card in docs/IDEAS.md, then a module (RULE 4: no capital, OFF by default, 1 week dry run) | build |
