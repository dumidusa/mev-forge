# Documentation index

Start with the [README](../README.md), then the page for what you want to do.

## Using and understanding the code

| Page | What it covers |
|---|---|
| [architecture/OVERVIEW.md](architecture/OVERVIEW.md) | Components, data flow, strategy lifecycle, configuration |
| [SYSTEM.md](SYSTEM.md) | How the bot processes one block, goroutines, packages, safety model (detailed) |
| [architecture/RPC.md](architecture/RPC.md) | RPC pool, rate limiting, error classes, secret redaction |
| [architecture/SUPPORT_MATRIX.md](architecture/SUPPORT_MATRIX.md) | Networks and protocols per component and level (live / dry run / research) |
| [BASE_ORDERING.md](BASE_ORDERING.md) | Base transaction ordering: Flashblocks, validity transactions, what it means for liquidations |
| [development/GETTING_STARTED.md](development/GETTING_STARTED.md) | Setup, configuration, tests, dry runs, troubleshooting |
| [DEPLOY.md](DEPLOY.md) | Running the bot on a server with Docker Compose |
| [MEVSHARE_DASH.md](MEVSHARE_DASH.md), [MEVSHARE_LIVE.md](MEVSHARE_LIVE.md) | Ethereum MEV-Share backrun bot: dashboard and live procedure |
| [VALIDITY_E2E.md](VALIDITY_E2E.md) | End-to-end test of Base validity transactions |
| [../contracts/README.md](../contracts/README.md) | Solidity contracts and their tests |

## Engineering standards

| Page | What it covers |
|---|---|
| [ENGINEERING_GUIDELINES.md](ENGINEERING_GUIDELINES.md) | Latency, exact math, safety rules every change follows |
| [DEFI_CONTRACT_GUIDELINES.md](DEFI_CONTRACT_GUIDELINES.md) | Checklist for any contract or protocol integration |
| [QA_W5.md](QA_W5.md) | Test ladder, coverage of the money path, known gaps, ASSUMED numbers |
| [AUDIT_2026-11.md](AUDIT_2026-11.md) | Internal audit: contract, safety gates, sender, ops and keys (findings and fixes) |
| [../SECURITY.md](../SECURITY.md) | Threat model, key handling, vulnerability reporting |
| [../CONTRIBUTING.md](../CONTRIBUTING.md) | How to contribute |

## Research

| Page | What it covers |
|---|---|
| [research/README.md](research/README.md) | Methodology, evidence classes, study catalog, corrections, reproduction |
| [../results/README.md](../results/README.md) | Per-study table as recorded during the project (historical estimates, see corrections) |
| [STRATEGY.md](STRATEGY.md) | Decision rules used to pick strategies |
| [IDEAS.md](IDEAS.md) | Idea cards with scores (most measured and dropped) |
| [OSS_SCAN.md](OSS_SCAN.md) | Notes from reading open-source bots (ideas only, nothing copied) |
| [SCANNER_DESIGN.md](SCANNER_DESIGN.md), [PRELIQ_SCANNER.md](PRELIQ_SCANNER.md), [VALIDATION.md](VALIDATION.md) | Design of the historical scanner, pre-liquidation scanner and data validation |
| [research/DISCOVERY_REPORT.md](research/DISCOVERY_REPORT.md) | Early discovery report |

## Operations runbooks (used during the live period)

[W6_DAY1.md](W6_DAY1.md) · [W6_CHEATSHEET.html](W6_CHEATSHEET.html) · [TUNING.md](TUNING.md) ·
[W57_RUNBOOK.md](W57_RUNBOOK.md) · [KEYS.md](KEYS.md) · [ORACLE_A1.md](ORACLE_A1.md) · [ORACLE_MICRO.md](ORACLE_MICRO.md)

These describe one operator's setup (a free-tier cloud VM, tiny caps). They are kept as worked examples, not as
recommended production procedures.

## Project log (historical)

Planning notes written while the project ran. They contain goals, budgets and decisions **as they were at the
time**; later findings may contradict them (see [research corrections](research/README.md#5-corrections)).

[ROADMAP.md](ROADMAP.md) · [PLAN_NOV_DEC.md](PLAN_NOV_DEC.md) · [LONG_TERM.md](LONG_TERM.md) ·
[STATUS.md](STATUS.md) · [STARTUP.md](STARTUP.md) · [PHASE0.md](PHASE0.md) · [FABLE_WEEK.md](FABLE_WEEK.md) ·
[ARCHITECTURE.md](ARCHITECTURE.md) (early simulator design) · [old/](old/) ·
[CLAUDE_PROJECT_INSTRUCTIONS.md](CLAUDE_PROJECT_INSTRUCTIONS.md) and [../CLAUDE.md](../CLAUDE.md) (working brief
for the AI assistant used during development)
