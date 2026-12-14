---
title: "I built a 24/7 DeFi liquidation bot over 10 weeks. It lost $30 — here's what I learned"
tags: devops, go, blockchain, buildinpublic
---

Since early October I have been building an automated liquidation bot for **Base**, an Ethereum layer-2 network.
It ran 24/7 on a free cloud server, watched about 20,000 loans, and sent real transactions.

It earned **$0** and lost about **$30** before its safety rules stopped it.
This post is the honest story: the architecture, the data, and the lessons.

## What is a liquidation bot?

Lending protocols like Morpho and Aave let people borrow against collateral. If the collateral's
value falls too far, *anyone* can repay part of the loan and receive the collateral at a discount.
Bots compete to do this first — that discount is the profit.

## The architecture

```
new block ─▶ position tracker (~20k loans)
          ─▶ health check (exact 256-bit math)
          ─▶ simulation (DEX sale quote, gas, profit after costs)
          ─▶ safety gates (loss cap, kill switch, size cap)
          ─▶ pre-signed validity tx waiting in the sequencer
          ─▶ executes only when the price trigger is met
```

- **Go** for the core engine: event-driven, exact integer math, a simulation before every send.
- **Solidity + Foundry** for the liquidation contract: flash loans mean no trading capital, and
  any unprofitable execution reverts. Tested with unit, fuzz and mainnet-fork tests.
- **Ops:** Docker on Oracle Cloud's free tier, a live dashboard, Discord alerts, and a pool of
  seven RPC providers with health checks and automatic failover.
- **Secrets:** environment-only configuration and encrypted keystores — never in code or logs.

## Research first

Before writing a bot for any idea, I measured it with on-chain data. I tested about 20 ideas:
liquidations on several chains, DEX arbitrage, MEV-Share backruns, Dutch auctions, keeper rewards,
vault price gaps and more. Most died in a one-day study. That habit saved weeks of building.

## What the data said

- About **83%** of liquidation value on Base is won through **oracle (OEV) auctions** — the
  oracle update itself is auctioned, so the winner liquidates inside the same transaction.
- What's left is a **speed race**. Winners often land in the same block as the price update.
- On the biggest crash day I observed there were **16,616 liquidations**. My bot saw most of the
  opportunities coming — and was too slow or out-bid on nearly all of them.

## Where I lost money

I used "validity transactions": signed transactions that wait in the sequencer and only execute
when an on-chain condition is met. On testnet I proved that a lost race costs nothing.

On mainnet, during a crash, one waiting transaction fired while the collateral price was falling
fast. The sale came in below my minimum profit, the contract reverted — and I paid the gas: about
$19. Later, two more reverted on mainnet for about $5 each.

**Testnet ≠ mainnet.**

## The part I'm proud of

I set hard rules *before* going live: a daily loss cap, an automatic kill switch, and a total
stop line. When the losses came, the bot stopped itself exactly as designed, and I paused the
project at the line I had agreed with myself.

## Lessons

1. **Measure before you build.** Data kills bad ideas cheaply.
2. **Testnet ≠ mainnet.** Prove assumptions where the money is, with tiny amounts.
3. **Infrastructure decides speed races.** Free endpoints can't compete with co-located bots.
4. **Stop rules beat optimism.** Decide your maximum loss before you start.
5. **Label every number.** Observed, estimated or assumed — it keeps you honest.

## What's next

I'm putting this experience into Linux and DevOps work, and I'm building **BLFS** (Beyond Linux
From Scratch) from source. If you need help with servers, Docker or monitoring, feel free to reach out.

*Architecture diagram and screenshots: &lt;link to your showcase repo&gt;*
