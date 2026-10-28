# 33 · server latency (W5.6)

`liqbot latency --label <provider-region>` on each candidate server (docs/DEPLOY.md).
Every run writes `latency_<label>_<utc>.txt` here and appends to `latency.csv` (CSV not in git).

| endpoint | why it matters |
|---|---|
| sequencer `mainnet-sequencer.base.org` | our validity txs go here (W5.1b) |
| alchemy | every block's logs + oracle polls (detect: > 99 % of the delay) |
| rpc2 | backup RPC (`RPC2_URL`, W5.5) |
| public `mainnet.base.org` | free fallback / comparison |

Decision rule: lowest **score** (= warm p50 Alchemy + sequencer) wins; ties → cheaper / closer to you.

## Runs

| label | date | score | sequencer warm p50 | alchemy warm p50 | note |
|---|---|---|---|---|---|
| (none yet) | | | | | the cloud sandbox runs behind a proxy: its numbers are not a server's |
