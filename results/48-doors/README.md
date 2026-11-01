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

## Runs 2–3 + merge: weekday windows (same filters; borrows = own funds since this run)

`mon-1026-1500/` (Mon Oct 26 14:30–15:00 UTC, calm, NY) · `thu-1029-2200/` (Thu Oct 29 21:30–22:00, crash) ·
`python3 tools/door_scan.py --merge results/48-doors/*/`

Fixed on the way: **Morpho Blue `Borrow`** showed as a door (a loan = debt, not profit) → Borrow events (Morpho,
Aave V3, Compound V2 forks) now = own funds.

| payer (Basescan) | windows (of 3) | ≈ $/day per window Mon / Sun / Thu (ESTIMATED) | txs | callers | read |
|---|---|---|---|---|---|
| [0xf101…13c0](https://basescan.org/address/0xf101d8e533b8bc7a28ab9a8656247619f39113c0) | **3** (⭐ in all 3) | $684 / $568 / $482 | 7/6/5 | 4/3/5 | **the one real repeat door candidate** — same event 0x74ceb617, median ~$2 |
| [0x0f7a…9fd2](https://basescan.org/address/0x0f7a3a8f4da01637d1202bb5443fcf7f88f99fd2) | 3 | $2,622 / $2,362 / $1,653 | 115/85/71 | 25/21/20 | repeats, but 20+ callers = contested (or users) |
| [0x78eb…40f6](https://basescan.org/address/0x78ebda137c73c6c8cd233052b220a739eb4540f6) · [0xdb8e…06bf](https://basescan.org/address/0xdb8e22661d68ca61a97907a89ab3db6d9b8806bf) | 3 | $6.4k / 7.2k / 36.8k · $2.0k / 0.4k / 2.2k | 6/4/3 · 4/2/3 | = txs | every tx a DIFFERENT caller → users claiming their own (not a door) |
| 0x7796…, 0x4ad4…, 0x663d… (Sunday ⭐) | 1 | — | — | — | did not come back on the weekdays → noise / one-off |
| [0xd552…a3db](https://basescan.org/address/0xd55273357eb916e62e7b23114312989dfee4a3db) · [0x52aa…e497](https://basescan.org/address/0x52aa899454998be5b000ad077a46bbe360f4e497) · [0x00fc…223e](https://basescan.org/address/0x00fc00edbe7c003b006f870068c548940000223e) | 1–2 | $0.2–3.5M (!) | 3–4 | 1–2 | medians $1–15k, 1 caller → most likely OTC / intent repayments or a loan type not filtered yet: check by hand, do not count |

**Read:** after 3 windows only **one** door repeats with few callers: `0xf101…` ≈ **$500–700/day for all callers**
(3–5 bots, OBSERVED amounts, ESTIMATED /day). If real and open to anyone: a 1-of-4 share ≈ $120–170/day GROSS ≈
$3.5–5k/month (ASSUMED share, before gas + checks) → worth the hand check. The rest = users, contested, or one-offs.
The scan's main job is done: most "free money" on Base is own funds, loans, wallets or known trades.

## Door check (idea D, 2026-11-01) — every repeat candidate opened on-chain (public RPC; Basescan blocked in the cloud)

| payer | what it really is (OBSERVED from txs / receipts / code) | verdict |
|---|---|---|
| `0xf101…` (3 of 3 windows) | B3 **reward distributor**: a relayer EOA pays gas, calls the user's **EIP-7702 wallet** (`tx.to`, code `0xef0100…`) which claims a fixed 3,097 B3 (≈ $2) from 0xf101 into itself — 18 txs, 18 different user wallets, 7 relayers | ❌ users' own rewards |
| `0x05d2…` (Mon + Thu) | itself a **user's EIP-7702 wallet** paying a fixed **2 USDC** fee to one service contract (`0x6cd5…`, then LINK) per tx | ❌ a private service fee |
| `0x0f34…` (Mon + Thu, $270–660/day) | **Arcadia Staked Metadex03 CL Position**: 2 bots call an Arcadia asset-manager contract that compounds AERO rewards of margin accounts | ❌ likely Arcadia's own per-account initiators (permissioned); its docs not reachable here |
| `0x25a4…` (Sun + Mon) | $3–107/day | ❌ too small |

Scan fixes from this check: a group whose txs pay a NEW recipient (tx.to) almost every time = users (relayers
can sponsor many wallets) · a payer with EIP-7702 code counts as a wallet.

**Verdict idea 1 / D: no open, repeatable door ≥ $500/month for us on Base** in 3 windows (calm Mon, crash Thu, Sun).
Most "free money" = own funds, loans, wallets, sponsored reward claims or known trades. Re-check: `make research-doors`
in a month (new protocols launch doors), or on another chain (`DOOR_CHAIN=`).

## Next

| step | what | decides |
|---|---|---|
| ✅ repeat | Mon (calm) + Thu (crash) + Sun: one repeat door, `0xf101…` | done |
| ✅ hand check | done on-chain (table above): no open door | ❌ |
| hand check big one-offs | 0xd552 / 0x52aa / 0x00fc: what kind of payout | another filter or a real big door |
| if a door repeats ≥ $500/month for us | card in docs/IDEAS.md, then a module (RULE 4: no capital, OFF by default, 1 week dry run) | build |
