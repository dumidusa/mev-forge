# 26 — UniswapX fills (idea I1, intents): is there room for a new filler?

**WHAT:** UniswapX users sign "sell X, want at least Y"; fillers compete to fill the order and keep the gap.
Question: how many fills per day, and how many does one filler take?

```text
user intent ──► RFQ quote (exclusive window) ──► open Dutch decay ──► any filler
                    big market makers win here       our only chance (no quoter status)
```

**HOW** — watch-only Go scanner (`uniswapx-scan`, outside this repo): counts `Fill` events on the
Arbitrum DutchV3OrderReactor `0xB274d5F4b833b61B340b654d600A864fB604a87c` (UniswapX deployment docs).
Since June 2026, Arbitrum + Base orders start with an RFQ exclusive window; open filling only after it.

```bash
LOOKBACK=345600 CHUNK=2000 RPC_URL=https://arb1.arbitrum.io/rpc go run .   # 1 day
```

**RESULT** — Arbitrum, 1 day (blocks 517572127 → 517917727, to 2026-10-24) — OBSERVED

| Filler | Fills | Share |
|---|---|---|
| `0x225a38bc71102999Dd13478BFaBD7c4d53f2DC17` | 105 | **80.8%** |
| `0xD767473b74397Fa9c1e7A2BdB210020c648A6836` | 18 | 13.8% |
| `0x38b08f1dADBff852204A0F2c6c16e16Abe8Fa87E` | 4 | 3.1% |
| 3 others | 1 each | 2.3% |
| **Total** | **130 / day** | |

- Leader > 80% → PRIORITY rule: **no extra work**
- Only ~25 fills/day left for 5 other fillers; some swappers repeat many times (fewer real users)
- Fills include RFQ exclusive fills → the open-phase share (what we could take) is even smaller
- Ceiling (ASSUMED $2–10 per fill, all 25 non-leader fills): $50–250/day GROSS → realistic **< $500/month NET** (ESTIMATED)

**VERDICT:** ❌ **not a strategy** (Arbitrum). One dominant filler, low flow.
Matches sprint 2 (I1, `tools/intent_scan.py`, docs/STRATEGY.md): on-chain UniswapX fills ≈ −gas = CEX-hedging
market makers. This study adds the filler concentration (one filler 80.8%).
Base not checked (needs the Base DutchV3 reactor address) — optional 1-day re-check only if UniswapX volume grows.

Background (2024–2025 studies): top 2–3 market makers fill ~80–90%+ of UniswapX volume; most of it from
private inventory, not AMM pools. Solana (JupiterZ RFQ = permissioned market makers) and Sui (no live
solver market) are not open to us.
