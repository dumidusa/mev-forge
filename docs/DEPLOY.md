# DEPLOY (W5.6): pick a server region, run the bot in Docker

```text
rent 2-3 small servers (different regions) ──► liqbot latency on each ──► lowest score wins
        └─► keep the winner, delete the rest ──► docker compose up -d ──► W5.7: 1-week dry-run
```

Why: the home run spends **> 99 % of each block waiting on the RPC** (detect report 2026-10-28:
apply p95 1,669 ms vs our check 5 ms, OBSERVED). A server next to the RPC and sequencer cuts that.
Where Base's sequencer and Alchemy's Base nodes are hosted is **not assumed**: we measure it.

## 1. Candidate servers (ASSUMED: about $5-20/month each, 2 vCPU, 4 GB RAM, Ubuntu 24.04)

| try | region | why |
|---|---|---|
| A | US East (Virginia / Ashburn) | many RPC providers run there |
| B | US West (Oregon) or Central | second US option |
| C | EU (Frankfurt) | control |

Keep each one only a few hours (most providers bill hourly).

## 2. On each candidate

```bash
sudo apt-get update && sudo apt-get install -y docker.io docker-compose-v2 git
sudo usermod -aG docker $USER && newgrp docker
git clone https://github.com/dumidusa/mev-forge.git && cd mev-forge
cp .env.example .env && chmod 600 .env && nano .env      # ALCHEMY_KEY, ENVIO_API_TOKEN (never commit .env)
mkdir -p data results
docker compose build
docker compose run --rm liqbot latency --label <provider-region>   # e.g. --label hetzner-ash
```

It prints a table and appends rows to `results/33-latency/latency.csv`. Send me each table, or copy the CSVs.

| column | meaning |
|---|---|
| tcp p50 | network round trip to the endpoint's nearest edge |
| tls | first connection's TLS handshake (paid once; the bot keeps connections open) |
| **warm p50 / p95** | one call on an open connection = **what the bot pays per call** |
| score | warm p50 of Alchemy + sequencer: **lowest wins** |

A CDN edge can be close (low tcp) while the node behind it is far (high warm): judge by **warm**.

## 3. Deploy on the winner

```bash
docker compose up -d --build        # detect 168 h, M1 dry-run, /metrics on 127.0.0.1:9108
docker compose logs -f              # live output (NEW / GONE / LIQ / DECIDE / ALERT lines)
```

The compose service runs hardened: read-only image (only `data/`, `results/` and `/tmp` are writable), all Linux
capabilities dropped, `no-new-privileges`, 2 GB / 2 CPU / 256 PID limits, 24 MB distroless image as a non-root user.

| task | command |
|---|---|
| metrics from your Mac | `ssh -L 9108:127.0.0.1:9108 user@server` then `curl localhost:9108/metrics` |
| is it healthy? | `docker compose ps`: STATUS shows `(healthy)` once /metrics answers (`liqbot healthcheck`; the first start may stay `starting` up to 10 min while markets load) |
| update to the newest main | `git pull && docker compose up -d --build` |
| stop (report is written) | `docker compose down` (SIGTERM, 30 s grace) |
| reports | `results/10-detect-live/` on the server |
| restart is slow / you want a clean start | the bot resumes from `data/*_positions.json` (line `pos-cache ...` in the log says "resumed" or why not); delete those two files or add `-pos-cache=false` for the full snapshot (docs/SYSTEM.md §2) |
| reset a killed module | look at `data/modules_state_base.json` FIRST (why was it killed?), then remove its entry |

## 4. Safety on the server

- `.env` mode 600, never in git (`.gitignore`), never copied into the image (`.dockerignore`)
- no bot key on the server until W6 (`docs/KEYS.md`); the owner key **never** goes there
- firewall: only ssh in (`sudo ufw allow OpenSSH && sudo ufw enable`); `/metrics` is bound to 127.0.0.1
- the image runs as a non-root user, has no shell (distroless), and is about 20 MB
- Docker Hub rate limit on build? `docker compose build --build-arg GO_IMAGE=mirror.gcr.io/library/golang:1.27.5-bookworm`

## 5. Going live (W6, only after the W5.7 dry-run week)

`detect -live` connects signer → sender → receipt watcher → Runner limits. It **refuses to start** unless ALL gates pass
(each failed gate is listed; nothing is sent):

| gate | how to pass it |
|---|---|
| `-live -confirm-live base` | typed on purpose |
| the modules file says `"live": true` | `-modules-config config/base_modules_w6.json` (tiny caps: size $2k, gas/day $40, loss/day $10, stop at the 2nd revert in a row; Dumidu 2026-11-09, was $5 gas) |
| caps inside the W6 ceilings (size $5k, gas/day $20, loss/day $50) | raise them in code only after 2+ clean weeks (W6.4) |
| Liquidator deployed | `contracts.liquidator` in `config/base.json` has code on chain |
| bot key loads, outside the repo, and the contract knows it | `-bot-key ~/mev-keys/bot.json` + env `BOT_KEY_PW`; the contract's `BOT()` = that address |
| bot wallet has gas | ≥ `-min-gas-eth` (0.005 ETH) |

```bash
read -s "BOT_KEY_PW?bot key password: "; export BOT_KEY_PW; echo
./bin/liqbot detect -modules m1 -modules-config config/base_modules_w6.json \
  -live -confirm-live base -bot-key ~/mev-keys/bot.json -bot-address 0x<bot>
```

Normal txs go to Alchemy + the Base sequencer (+ RPC2). Waiting (validity) plans stay dry-run until
`-validity-live -lane-keys <files>`, and only after the W5.1b(c) end-to-end test passed. Every result prints a
`RESULT` line (landed / reverted / not-included, NET, gas, tip) and feeds the kill switch.

**Safety on top of the caps (O5):** a position whose tx reverted is skipped for 10 min
(`cooldown_after_revert_sec`, doubles per further revert of the same position, max 6 h); the other borrowers of a
batch still go. A lost race (not included, no gas) does not cool.

**Money per day (W6.3):** every finished tx is a row in `data/pnl_base.csv` (append-only). Read it any time,
offline, also while the bot runs:
```bash
./bin/liqbot pnl            # NET per UTC day x market: profit - gas (tip + L1 fee), won / reverted / lost
./bin/liqbot pnl --days 7   # last week only
```
How to tune from these numbers (one knob a day, safe ranges, the log): [`docs/TUNING.md`](TUNING.md).
The last line counts **clean days** (a landed or reverted tx and NET ≥ 0). W6.4: raise the caps one step only after
14 clean days in a row; a person decides, the bot never raises its own caps.

## 6. RPC providers (2026-11-04: Alchemy's free 30M CU/month ran out in 3.5 days)

The bot is no longer Alchemy-only. Put any provider's own URLs in `.env` (keys stay in the URL, the file stays mode 600):

| env | used for | empty |
|---|---|---|
| `BASE_RPC_URL` | every HTTP call on Base | Alchemy (`ALCHEMY_KEY`) |
| `BASE_WS_URL` | new heads + Flashblocks pending logs | HTTP polling only (no Flashblocks preview) |
| `HYPEREVM_RPC_URL` / `HYPEREVM_WS_URL` | the same for chain #2 (its own names: a Base URL can never reach it) | Alchemy |
| `RPC2_URL` | backup for throttled / failed calls | one RPC |

At start detect checks `eth_chainId` of the RPC and RPC2: a wrong chain stops it; an endpoint that does not answer
(out of credits) is only a warning, the fallback carries the bot. The report shows **`rpc usage (who burns the budget)`**:
calls per method, per minute, and an Alchemy-CU-per-day estimate. Read it after a 10-minute run before choosing a plan.
