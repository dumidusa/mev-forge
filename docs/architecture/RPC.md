# RPC layer (`internal/eth`)

Base produces 5 blocks per second (OBSERVED 2026-11-07: 17,880 blocks in 3,576 s). Following that with one call
per block costs about 10 requests/s before any state read, which exhausts free RPC plans quickly (Alchemy's free
monthly quota lasted 3.5 days, OBSERVED 2026-11-04). The RPC layer exists to keep a correct, current view of the
chain on free or cheap endpoints, and to fail safely when they misbehave.

```text
 caller (urgent: head, quote, send)  ─┐
 caller (bulk: snapshot, discovery)  ─┤
                                      ▼
                         ┌───────────────────────────┐
                         │ limiter (per client)      │  two queues: urgent first, then bulk
                         │ -rps N requests/second    │  a caller that gives up leaves the queue
                         └─────────────┬─────────────┘
                                       ▼
                         ┌───────────────────────────┐
                         │ endpoint order            │  main URL, or pool rotated round-robin,
                         │ benched endpoints last    │  then RPC2 (fallback)
                         └─────────────┬─────────────┘
                     ┌─────────────────┼──────────────────┐
                     ▼                 ▼                  ▼
                endpoint A        endpoint B          endpoint C       (labels only, URLs never logged)
```

## Behaviour by error class

| Error | Classifier | What happens |
|---|---|---|
| HTTP 429 / provider "capacity" error | `IsThrottle` | wait and retry (bounded, `MaxThrottleRetries`); **all** workers of that client pause, not just the caller; endpoint benched briefly |
| HTTP 402 / 403 / non-JSON page | bench logic | treated as "free quota gone": endpoint benched for 30 min, still tried last so a client never runs out of endpoints |
| transport error, HTTP 5xx | — | retry with backoff (bounded, `MaxRetries`) |
| node not synced / pruned / internal | `IsNodeLag` | another endpoint may have it: retried elsewhere |
| log range or result too large | `IsLogLimit` | caller splits the range (never treated as throttling) |
| revert, bad params | `RPCError` | returned at once: the same call would fail on any node |

## Features

| Feature | Flag | Default | Notes |
|---|---|---|---|
| Rate limit per client | `-rps` | 0 (off) | set below the plan's cap; live setup used `-rps 3` per provider |
| Pool | `<CHAIN>_RPC_POOL` env | overflow-only | the main RPC takes every call it can, the pool what it refuses; `-rpc-pool-overflow=false` = round-robin over all |
| Fallback RPC | `-rpc2-env` (`RPC2_URL`) | unset | throttled / failed calls move there at once |
| Hedged reads | `-hedge-ms` | 0 (off) | a read with no answer after N ms also goes to RPC2; first good answer wins; **never applied to sends** |
| Ranged log following | `-range-blocks`, `-range-whole` | 100 / off | one `eth_getLogs` per head poll for many blocks; `-range-whole` filters locally for providers with an address cap |
| Daily budget per provider | `RPC_DAILY_BUDGET` env | per-provider free tier (ASSUMED values) | a provider over budget leaves the fast lane |

## Secret handling

Provider API keys live inside URLs (`/v2/<key>`, `?dkey=`, or the host name). Therefore:

- `hideURL` strips the URL from every `net/http` error once, at the source, so callers cannot print it
  (errors still unwrap for `errors.Is`).
- Statistics and the dashboard use a provider **label** (`ProviderOf`), never the host or path.
- `internal/eth/secret_test.go` asserts that a transport error never carries the URL.

## Tests

`internal/eth` has 28 test functions (2026-12-15), including fallback, hedging, pool rotation, urgent-queue
ordering and secret redaction. `internal/faultrpc` is a JSON-RPC proxy that fails on purpose (429, 402 quota pages, timeouts) for
`liqbot drill` fire drills against a local node; `internal/eth/ethtest` is an in-process fake JSON-RPC server.
