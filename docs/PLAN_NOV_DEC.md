# Plan Nov 18 → Dec 31, 2026 (agreed with Dumidu 2026-11-18)

Short version: keep M1 running, prove M3 with data, get faster for free, decide on Dec 11.

## 0. DECISION 2026-11-20 (Dumidu): new focus = ETHEREUM BUNDLE BOT

Stop waiting for Base crash days. M1 keeps running untouched (free lottery ticket); ALL new work goes to one
Ethereum bot that sends Flashbots-style bundles (a lost bundle = $0, flash loans = no trading capital, 12 s blocks
so our ~0.7 s speed is enough), fed by 3 sources:
1. MEV-Share backruns (hint stream) · 2. other orderflow auctions (MEV Blocker, bloXroute) · 3. Ethereum
liquidations (M1's Morpho + Aave adapters). Estimate for us $0–650/month (ESTIMATED, most likely ~$100–250).
Order: Nov 21 listener (free, 24–48 h) → if >= $500/month est. → bundle sender + backrun contract + fork tests →
~$30–40 of mainnet ETH → live with small caps. M3 / HyperEVM: data only, no build effort unless their data changes.

### Three tracks (Dumidu 2026-11-20: "help 1, 3 and 4, I coordinate")

Edge for a small, slow, low-capital player = time not speed · complexity · niches too small for big teams · knowledge.
| Track | Steps | Rules |
|---|---|---|
| **#3 ETH bundle bot** | Nov 21 listener (MEV-Share SSE, read-only, 48 h) → Nov 23 read data → build if >= $500/month est. | lost bundle = $0, small caps |
| **#1 Dutch-auction liquidations** (Sky/Maker clip, Euler v2, Ajna, ...) | Nov 22 data study: auctions/month, size, winners, price-decay timing, flash "take" (callee) possible? → adapter if worth it | data before code |
| **#4 Bug bounties** (Immunefi etc.) · first target **Capyfi** (Compound v2 fork, live Nov 2025, max $1M; focus oracles, empty-market / exchange-rate math, liquidations — oracle manipulation = 14 of 33 lending hacks in 2026 per Immunefi) · then Twyne | one in-scope program at a time: read contracts, prove findings ONLY on a local fork, report under Dumidu's name | in-scope only · fork PoC only · never touch real funds · follow each program's rules · responsible disclosure |

### M3 = LATER, after profit (Dumidu 2026-11-20)

M3 (Base backrun arb) is real money but a pure speed race: m3-dry 43 h (OBSERVED) = 345 gaps, $976 GROSS all bots
(~$545/day), only 2 gaps worth $0.33 stayed open >= 1 block → nothing catchable at our ~0.7 s on free RPCs.
**Build M3 only AFTER the Ethereum bot makes money**, then: paid fast RPC near the Base sequencer (Alchemy PAYG
~$31–72/month, ESTIMATED) + the free speed pass (local quotes, parallel calls, caches, Flashblocks preview) + re-run
m3-dry to confirm the gaps we can now reach. Uniswap V4 (the GULD/GROW token family) needs its own pool math too.

## 1. Where we are (2026-11-18, OBSERVED)

| Part | State |
|---|---|
| M1 Base liquidations | LIVE on the A1 (4 OCPU / 24 GB, Always Free) since 2026-11-18 · 36 tries, 0 won, **$0 spent** |
| HyperEVM | dry run (watch only) on the E5, started 2026-11-18, 1 week |
| RPC | 7 free providers, round-robin + fast lane for urgent calls + daily budget guard · websocket heads (publicnode) |
| Why 0 wins | calm market since Nov 15 · the 7 winnable races of Nov 12–14 were lost to bugs / full lanes (fixed) · ~70 % of races are out of reach (winners pay 50–4,700 gwei) |

## 2. Dates

| Date | What |
|---|---|
| Nov 19 | W6.6 SVR leftovers **shadow mode** (logs "would park", no lanes, no extra RPC) · **M3 data re-check** |
| Nov 20–21 | E5 → stop using; delete after the HyperEVM week |
| **Nov 25** | HyperEVM dry-run review (reminder set) · plan E5 delete (credit ends ~Dec 6) |
| **Dec 11** | **30-day checkpoint** (live since Nov 11) — see 3 |
| Dec 31 | year review → 2027 plan |

## 3. The Dec 11 rule

| Result | Decision |
|---|---|
| ≥ 1 win, NET > 0 | keep M1, scale from profit (lane refill, cap 50 at +$25) |
| $0, no volatile day happened | not a fair test: +2 weeks max |
| $0 despite volatile days | **pivot**: M1 → "light" background mode, effort → M3 |

Priority always goes to **whatever earns**; the data decides, not a feeling.

## 4. M3 = Base backrun arbitrage (the pivot pick)

Big swap moves pool A → price gap vs pool B → our arb right behind it closes the gap. Validity tx (lost = $0)
+ flash loan (no capital). Pie: ~$10K NET/day all bots (OBSERVED 1 day, Nov 7) but 75 % from ONE token family.

Steps: (1) data re-check: is the token family alive, who wins, at what fee, **how long arbs stay open**
→ (2) dry run 1 week (logs only, no lanes) → (3) live with M1's caps ($10/day) → (4) priority #1 if it
earns: lanes first, most of the RPC budget; M1 light keeps catching crash days → (5) profit → own lanes,
paid RPC at +$150.

Capital: enough to start (flash loan, $0 on a loss, lanes 0.0177 ETH each, contract deploy = cents).
2-week estimate if it works (ESTIMATED): bad $0 · realistic $150–700 · good $700–2,000.
**M3 is a speed game** (gap usually closes the next block, ~200 ms) — see 5.

Why not first: on Oct 13 liquidations looked like $28–34K/mo and L2 arb a spam war; SVR (83 % of M1) and
validity txs (arb losses = $0) were found later. ~80 % of M1's machinery is reused by M3.

## 5. Speed ideas (all free)

Decide is ~0.7 s (A1, OBSERVED) because of calls IN A ROW; the fast providers answer in 10–20 ms.

| # | Idea | Gain (ESTIMATED) |
|---|---|---|
| 1 | **local pool prices** (`-opt-local-dex`, X5, exists, OFF): reserves in memory from logs, quotes on our server | biggest: quotes ~ms |
| 2 | parallel calls (gas + loan check + quotes at once) | −30–50 % |
| 3 | caches (gas price once per block) | −10–20 % |
| 4 | Flashblocks preview (Base public preconf endpoint — VERIFY first) | +200 ms head start |
| 5 | Rust revm local sim for M3 | the long-term M3 edge, bigger build |

Target ~700 ms → ~50–150 ms with 1–3. Order: turn on 1 for M1 first (safe win), then 2+3, M3 gets all of it.

## 6. Other options (smaller)

| Option | Est. / month | Note |
|---|---|---|
| HyperEVM liquidations | $0.8–2.4K | normal txs (a loss costs gas), top bot 69 % · Nov 25 data decides · ~$15 HYPE |
| W6.6 SVR leftovers | ~$1.4K | shadow-mode data decides; competes for M1's lanes |
| Avalanche (Benqi / Aave) | ~$1K | new adapter + gas |
| Keeper bounties (Beefy, Base) | ❌ $0 | checked 2026-11-19: caller fee ≈ $0.01–0.02 < gas per harvest |
| Non-bot | — | the built system is a strong DevOps + Web3 portfolio (freelance infra / bot work) |

## 7. Money ladder (scale ONLY from profit)

first win → refill that lane (`tools/owner_topup.sh`, Mac) · +$25 → cap 50 · +$15–20 → HyperEVM live (if data says so)
· +$40 → M3 own lanes · +$75 → LANE3 · +$150 → paid RPC. Never raise a loss cap without profit first.
Later (once there is profit AND a customer product, e.g. loan-health Telegram alerts for Base/Morpho borrowers):
a small paid boost on LinkedIn / X / Telegram — test ~$20–50 first, keep only what brings real users.
