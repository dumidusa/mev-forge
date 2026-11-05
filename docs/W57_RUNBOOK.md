# W5.7 runbook: the 1-week dry-run on the server (nothing is ever sent)

Goal: one week of the real bot on the real chain, **deciding** every trade and **sending none**.
At the end we know which new features (X-series) earn their place, and whether W6 (tiny real money) can start.

```text
 day 0: start ──► day 1: first look (10 min) ──► day 7: read the report together ──► turn on what proved itself ──► W6
```

## 1. Before you start (once)

| Step | Command / action | Why |
|---|---|---|
| server | `docs/DEPLOY.md` §1–2: pick the region from `liqbot latency` | lowest latency to the Base sequencer |
| keys in env | `ALCHEMY_KEY` (and `ENVIO_API_TOKEN`) | never in a file in the repo |
| backup RPC | `RPC2_URL=https://mainnet.base.org` | X14 failover + X8 hedging need a 2nd RPC |
| update | `git pull` (main has all X work, PR #71) | |
| quick check | `go build -o bin/liqbot ./cmd/liqbot && ./bin/liqbot doctor` | all ✅ before a week-long run |
| DEX maths proof on THIS server | `./bin/liqbot clmm-check --follow 10m --max-pools 25 --logs-rpc https://base-rpc.publicnode.com` | must end `✅`; if not, leave `-local-dex` off |

## 2. Start (two runs side by side = a fair A/B)

Run **A** (baseline, as before) and **B** (new features ON) at the same time, on the same server:

```bash
# A: baseline
./bin/liqbot detect -modules m1 -duration 168h -out-dir results/10-detect-live/A
# B: new features (all dry-run)
./bin/liqbot detect -modules m1 -duration 168h -out-dir results/10-detect-live/B \
   -local-dex -spec-dex -hedge-ms 300 -cex binance -m1-lane-model first-passage -m1-wait-batch
```

**C + D (added 2026-11-02, also dry-run, same server):**

```bash
# C: chain #2 HyperEVM (Morpho + HyperLend; no validity / Flashblocks on this chain): tests the drift fix and
#    counts the pull-oracle liquidations we would MISS (= the real size of idea 2 / I4, results/50)
./bin/liqbot detect -config config/hyperevm.json -duration 168h -out-dir results/10-detect-live/C
# D: M3 arb gaps on Base, long-tail pools included (results/46): one week instead of 10 minutes
./bin/liqbot m3-detect -duration 168h -discover 300 -out-dir results/46-m3-backrun/w57
```

C needs `doctor -config config/hyperevm.json` all ✅ first (it was on the Mac, 2026-11-02). C uses the Alchemy free tier
on 1 s blocks: many 429s are expected (results/10 HyperEVM note); it still reports MISSED / SEEN.
E (Mantle) only after `config/mantle.json` exists and doctor passes (not yet).

(With docker: put the same flags in the compose `command:` of two services.) Both read only; the RPC load of B is
**lower** than A (X5 answers quotes locally).

## 2b. Validity E2E (W5.1b c): once, any day of the week, on the Mac

W5.7 proves the bot DECIDES right; this proves the Base sequencer really parks our validity tx and promotes it
after the trigger (the core of W6). Option C = Base MAINNET with 2 small TEST wallets (docs/VALIDITY_E2E.md):
~$5 of ETH on Base, of which only cents are spent (ESTIMATED); the rest stays and can fund W6 later.

```bash
mkdir -p ~/mev-keys && chmod 700 ~/mev-keys
cast wallet new ~/mev-keys
cast wallet new ~/mev-keys
```
Binance: USDT → ETH (Convert), then Withdraw ETH, **network Base**, to wallet B. Then:
```bash
cast balance <B> --rpc-url https://mainnet.base.org --ether
cast send <A> --value 0.0005ether --rpc-url https://mainnet.base.org --keystore ~/mev-keys/<B file>
cd contracts && forge create src/e2e/Flag.sol:Flag --rpc-url https://mainnet.base.org --keystore ~/mev-keys/<B file> --broadcast && cd ..
go build -o bin/liqbot ./cmd/liqbot
read -s "E2E_PW_A?password A: "; export E2E_PW_A; echo
read -s "E2E_PW_B?password B: "; export E2E_PW_B; echo
./bin/liqbot validity-e2e -mainnet i-pay-real-gas --flag 0x<Flag> --key-a ~/mev-keys/<A file> --key-b ~/mev-keys/<B file>
```
Needs no Alchemy (public Base RPC + sequencer). Report: `results/34-validity-e2e/validity_e2e_<utc>.txt`.

## 3. Day 1: 10-minute look

| Look at | Healthy | If not |
|---|---|---|
| alerts (`*_alerts.csv`, webhook) | no `NO_BLOCK` / `RPC_ERRORS` storms | check RPC keys / limits, `RPC2_URL` |
| B report `local dex (X5)` | local ≫ to RPC; `failed` ≈ 0 | turn `-local-dex` off in B, tell me the line |
| B report `spec dex (X9)` | pending logs > 0 | the provider may not stream pendingLogs: drop `-spec-dex` |
| metrics `hedged` / `hedge_wins` | a few % hedged | if > 30 %: raise `-hedge-ms` to 500 |
| `seen → decided` p95 | < 1 s (QA_W5 §9 target) | server too far: re-check the region |

## 4. Day 7: what we decide together

| Question | Where | Decision |
|---|---|---|
| does B plan more / better than A? | `DECIDE` lines, `modules (W5.0c)` report line of A vs B | keep each flag that helped, drop the rest |
| does X10b work? | M1 `dropped` reasons: `size … above cap` | should be ~0 now |
| is the X1 bid right? | `bid audit (W6.1, G4)` line, `make research-races` | tune `bid_waiting_share_bps` (docs/TUNING.md) |
| X4 lanes: closeness or first-passage? | `make research-lanes` | set `-m1-lane-model` |
| does the sequencer obey our validity tx? | §2b `validity-e2e` report | **all 5 steps PASS** (a FAIL = fix `internal/validity` before any live tx) |
| ready for W6? | QA_W5 §9 table filled, 7 days without a crash, **E2E PASS** | yes → **docs/W6_DAY1.md** (wallets, deploy, go live) |

**Before W6:** raise `max_gas_day_usd` in `config/base_modules_w6.json`. It counts the planned tips, and
X1's 10 % bid needs room. This is your decision: the code ceiling is $20 per day.

## 5. What to paste to Claude at the end

Also the E2E report (`results/34-validity-e2e/validity_e2e_*.txt`, all 5 lines). Also for C and D: the C report (`results/10-detect-live/C/*_report.txt`: drift lines, `real liquidations` line, IRM line) and the D final report (`gaps`, `who took it`, `lived through`).


```bash
tail -60 results/10-detect-live/A/detect_*_report.txt
tail -60 results/10-detect-live/B/detect_*_report.txt
make research-races research-lanes      # one log each in results/_runs/
```
