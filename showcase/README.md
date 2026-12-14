# On-chain Liquidation Bot on Base — a build log (Oct–Dec 2026)

A 24/7 automated system that watches lending positions on **Base** (an Ethereum L2) and tries to
liquidate unhealthy loans — built solo, from research to live production, with strict money-safety rules.

**Result:** it ran reliably for weeks, saw thousands of opportunities, and stopped itself exactly as
designed — but it did not earn. This repo explains what I built, what the data showed, and why.

![Architecture](architecture.svg)

## What it does

```
new block ─▶ position tracker (~20k loans: Morpho Blue + Aave v3)
          ─▶ health check (exact on-chain math)
          ─▶ simulation (DEX sale quote, gas, profit after costs)
          ─▶ safety gates (daily loss cap, kill switch, size cap)
          ─▶ pre-signed "validity" tx parked inside the Base sequencer
          ─▶ fires only when its on-chain price trigger is met
```

## Tech stack

| Layer | Tools |
|---|---|
| Core engine | Go |
| Smart contract | Solidity, Foundry (unit, fuzz and mainnet-fork tests) |
| Research | Python (~20 data studies) |
| Ops | Docker, Linux, Oracle Cloud Free Tier |
| Monitoring | live web dashboard, Discord alerts, health watchdog |

## Engineering highlights

- **Exact math:** 256-bit integer arithmetic and a full simulation before every transaction
- **Validity transactions:** signed transactions that wait in the sequencer for an on-chain condition
- **Flash-loan contract:** no trading capital needed; unprofitable executions revert
- **RPC resilience:** a pool of 7+ providers with health checks, daily budget guard and automatic failover
- **Safety first:** daily loss cap, automatic kill switch, dry-runs and mainnet-fork tests before going live
- **Secrets:** never in code or logs — environment-only configuration and encrypted keystores

## What the data said

| Finding | Number |
|---|---|
| Share of Base liquidation value won through oracle (OEV) auctions | ~83 % |
| Strategy ideas measured with data before writing a bot for them | ~20 |
| Liquidations on the biggest crash day I observed | 16,616 |
| Live result | 0 wins · ~$30 lost · kill switch fired as designed |

## Lessons

1. **Measure before you build.** Most ideas died in a one-day data study — that saved weeks.
2. **Testnet ≠ mainnet.** A path proven loss-free on testnet still reverted on mainnet.
3. **Infrastructure speed decides MEV races.** Free RPC endpoints can't compete with co-located bots.
4. **Hard stop rules beat optimism.** A loss cap decided before going live protected the budget.
5. **Honest metrics matter.** Every number was labelled observed / estimated / assumed.

## Screenshots

_Dashboard and alert screenshots (addresses removed) — add your images here._

---

Built by **&lt;your name&gt;** · Linux & DevOps engineer · open to freelance work → &lt;your Upwork / LinkedIn link&gt;
