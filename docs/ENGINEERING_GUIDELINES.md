# mev-forge — Engineering guidelines (always apply, even if not asked)

Claude: follow every rule here in every answer and every line of code, even when Dumidu does not mention it.
If a rule cannot be followed, say so and explain why. When in doubt: **correct first, then fast, then simple**.

---

## 1. Speed / low latency (the race is won in milliseconds)

**Design rules**
- **Nothing slow in the hot path.** Hot path = oracle update arrives → decision → signed tx sent. No database
  writes, no blocking logs, no `eth_estimateGas`, no new connections, no JSON pretty-printing in it.
- **Pre-compute everything possible before the event:** each position's liquidation price, the calldata
  template, gas limit, the collateral sale route, approvals already set.
- **State in memory**, updated from events. RPC reads only for (re)sync, never per decision.
- **Check only what moved:** index positions by oracle/price feed and by distance to liquidation;
  on an update, re-check only the nearby ones (sorted structure, not a full scan).
- **Local nonce manager** (no `eth_getTransactionCount` per send); resync only after errors.
- **Pre-signed or fast-signed txs:** keep the key loaded, build raw tx bytes directly, `eth_sendRawTransaction`.
- **Warm, persistent connections:** websocket for subscriptions, keep-alive HTTP/2 for sends; reconnect in the
  background; never open a connection when an opportunity appears.
- **Send to more than one endpoint in parallel** (primary RPC + backup / sequencer endpoint) when safe.
- **Simulation only when needed:** skip or shorten when the margin is large; use one `eth_call`, later local
  EVM state (revm) if measurements show simulation is the bottleneck.
- **Servers close to the sequencer / RPC** (measure region latency before choosing).

**Go-specific**
- Avoid allocations in the hot path (reuse buffers, `sync.Pool`), no reflection-based ABI encoding there
  (hand-encode calldata from a template), `math/big` only where needed (prefer `uint256` libraries).
- No global locks on the hot path: shard maps or use single-writer goroutines + channels.
- Async logging (buffered channel → writer goroutine). Never `fmt.Println` in the hot path.
- `context` timeouts on every network call; never wait forever.
- Profile, don't guess: `go test -bench`, `pprof` (CPU + allocations), latency histograms.

**Measure always**
- Timestamp every stage (`seen`, `decided`, `simulated`, `signed`, `sent`, `included`) in every log line.
- Track p50 / p95 / p99 latency per stage in Prometheus; any change that makes p95 worse needs a reason.
- Compare our timing with the winning bot's tx (block, tx index) after every lost race.

## 2. Correctness (wrong math loses money silently)
- **Integer math only** for on-chain values (no float for amounts). Use the protocol's exact rounding direction.
- **Decimals:** always read token decimals; never assume 18 (USDC = 6, WBTC = 8).
- **Shares vs assets:** Morpho and Aave store shares / scaled balances; convert with the current index.
- **Oracle scales:** Morpho 1e36, Chainlink usually 8 decimals, Aave base currency unit; read, don't assume.
- **Accrued interest:** debt grows every block; compute with the latest index or call the view function.
- **Close factor / max repay / bad debt** rules per protocol; partial liquidations are normal.
- **Fee-on-transfer, rebasing, pausable tokens** and ERC-4626 vault tokens behave differently: detect and handle or skip.
- **Every event topic and function selector is keccak-verified** before use.
- Hand-computed unit test for every formula, plus a replay test against real past events.

## 3. Chain reality (L2 / Base specifics)
- **Reorgs:** track block hashes; on a reorg, roll back state built from dropped blocks.
- **Base gas = L2 execution + L1 data fee**; include both in profit math.
- **Tx ordering on Base:** verify the current rules (sequencer, priority fee, Flashblocks) from official docs
  before designing the gas-bid strategy; re-check when Base announces changes.
- **Sequencer downtime / RPC lag:** detect stale data (block timestamp vs wall clock) and pause.
- **RPC limits:** respect rate limits, back off on 429, have a second provider.
- Websocket messages can be dropped: periodically resync from RPC / HyperSync.

## 4. Money safety
- **No real money before the dry-run gate passes** (see the roadmap).
- Every tx has `minProfit` and a deadline; the contract reverts instead of losing.
- Hard limits in config, enforced in code: max size per liquidation, max gas per day, max loss per day.
- **Kill switch:** auto-stop after N reverts in a row or a daily loss limit; alert immediately.
- Hot wallet holds gas money only; profits swept to the owner wallet automatically.
- Start every new market / chain in dry-run first.

## 5. Security
- Keys only from env or a key file outside the repo; never in git, logs, error messages, chat.
- Never print an RPC URL that contains a key.
- Contract: only the bot wallet can call it, only the owner can withdraw, callbacks only from the real
  protocol / flash-loan contracts, no funds stored between txs, no `delegatecall` to user input.
- Pin dependency versions; review any new library before adding it.
- The repo is private: never suggest publishing strategy, markets, numbers or bot addresses.

## 6. Reliability and operations
- Every component restarts cleanly and rebuilds state from DB + chain.
- Graceful shutdown (finish or cancel in-flight work, flush logs).
- Health checks + alerts: no new block in X seconds, RPC errors, low gas balance, reverts, missed liquidations.
- Config per chain (`config/base.yaml`), no addresses hard-coded in Go.
- Docker + simple deploy; metrics in Prometheus/Grafana.

## 7. Code quality
- Small packages with one job (`chain`, `protocols/morpho`, `positions`, `strategy`, `exec`).
- Interfaces between parts so each part can be tested alone and replaced (e.g. a faster simulator).
- `go vet`, `gofmt`, tests in CI before any merge.
- Clear names over comments; comments explain *why*, not *what*.

## 8. Research numbers
- Label every number: OBSERVED / EXACT / ESTIMATED / ASSUMED.
- Never invent a number, address or interface; look it up in the contract source or official docs.
- Cross-check prices (DefiLlama) and exclude what doesn't match.

## 9. How to work with Dumidu
- Short answers, simple English, tables and diagrams over long text.
- Hands-on: small step → he runs it → look at the output together → next step.
- Explain each new DeFi / EVM idea at the moment the code needs it, with a small diagram.
- Commit / push only when he asks. Ask before anything that costs money or cannot be undone.

---

## Checklist before any code is "done"
- [ ] Hot path has no slow calls; stage timestamps logged
- [ ] Integer math, decimals and rounding checked; unit test with hand-computed numbers
- [ ] Topics / selectors keccak-verified
- [ ] Limits, minProfit, deadline in place (if it can send a tx)
- [ ] No secrets in code or logs
- [ ] Tests pass (`go test ./...`, `forge test`)
- [ ] Benchmarked if it touches the hot path (before / after numbers)
