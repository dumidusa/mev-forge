# W6 day 1: from dry-run to the first live tx (budget ~$50)

Only after the W5.7 week passed (docs/W57_RUNBOOK.md §4). Every step is small, and you see its result before
the next one. Keys live in `~/mev-keys/` (outside the repo, `chmod 700`); never paste a key or password in a chat.

```text
 1 wallets ──► 2 fund ──► 3 deploy ──► 4 roles + approvals ──► 5 validity e2e ──► 6 alerts ──► 7 go live ──► 8 watch
```

## Budget (ESTIMATED, ETH ≈ $2.4k)

| Wallet | Holds | Why |
|---|---|---|
| **OWNER** (your Mac only, never on the server) | ~$3 of ETH | deploy (~$1) + setBot + approvals; **all profit arrives here** (as tokens) |
| **BOT** (server) | **0.005 ETH ≈ $12** | the live gate needs ≥ `-min-gas-eth 0.005`; pays gas + tip of landed txs |
| **LANE 1** (server) | **≥ 0.019 ETH ≈ $46** (AUDIT A4-4, was 0.012) | the validity lane. The sequencer only takes a tx if the wallet holds **gas limit × max fee** = 900k × 20.02 gwei = **0.01802 ETH** (EXACT at the 20 gwei cap; 0.01397 at the 15.5 floor), even though a win pays less (~$22 at the floor × 600k ASSUMED gas, ESTIMATED). Below that every park is refused; the live gate now checks it. **After each win refill it back above 0.019** (`LOW_GAS` now watches LANE 1). Cheaper: `bid_cap_gwei` 15.5 → 0.015 ETH ≈ $36 is enough |
| buffer | ~$20 | refills / a bad day |

The tip is paid in ETH from BOT / LANE, and the profit arrives as USDC / WETH in OWNER. So refill BOT / LANE from
the profit when the `LOW_GAS` alert fires.

## 1. Three wallets (Mac)

```bash
mkdir -p ~/mev-keys && chmod 700 ~/mev-keys
cast wallet new ~/mev-keys      # run 3x: owner, bot, lane1 (it asks a password, prints the address)
```

Write down the 3 addresses (addresses are public; the files + passwords are secret).

## 2. Fund (Base mainnet)

Send ETH on the **Base** network (e.g. a Binance withdrawal, network "Base"): ~$3 to OWNER, 0.005 ETH to BOT,
0.019 ETH to LANE 1 (it pays the winning tips; less than 0.01802 ETH = the gate refuses to start). Check: `cast balance <addr> --rpc-url https://mainnet.base.org --ether`

## 3. Deploy the Liquidator (OWNER pays, ~$1)

```bash
cd contracts && forge test                     # all green first (cloud session: tools/forge_cloud.sh)
forge create src/Liquidator.sol:Liquidator --rpc-url https://mainnet.base.org --keystore ~/mev-keys/<owner file> \
  --broadcast --constructor-args 0xBBBBBbbBBb9cC5e90e3b3Af64bdAF62C37EEFFCb 0xA238Dd80C259a72e81d7e4664a9801593F98d1c5 \
  <OWNER address> <BOT address>
# constructor(morpho_blue, aave_v3_pool, owner, bot): addresses from config/base.json. Copy "Deployed to: 0x..."
```

Put that address into `config/base.json` → `contracts.liquidator.address` (with the tx hash as `source`).

## 4. Roles + approvals (OWNER)

```bash
L=0x<Liquidator>; M=0xBBBBBbbBBb9cC5e90e3b3Af64bdAF62C37EEFFCb; RPC=https://mainnet.base.org; K=~/mev-keys/<owner file>
cast send $L "setBot(address,bool)" <LANE1 address> true --rpc-url $RPC --keystore $K
# Morpho pulls the repaid loan token from the contract: allow it once per loan token (USDC, WETH)
cast send $L "approveSpender(address,address,uint256)" 0x833589fcd6edb6e08f4c7c32d4f71b54bda02913 $M \
  115792089237316195423570985008687907853269984665640564039457584007913129639935 --rpc-url $RPC --keystore $K
cast send $L "approveSpender(address,address,uint256)" 0x4200000000000000000000000000000000000006 $M \
  115792089237316195423570985008687907853269984665640564039457584007913129639935 --rpc-url $RPC --keystore $K
cast call $L "isBot(address)(bool)" <LANE1 address> --rpc-url $RPC   # -> true
```

Only USDC + WETH loan markets are approved here. M1 reads the allowance itself and **skips** a market whose loan
token is not approved (AUDIT A1-1, `cmd/liqbot/loangate.go`): no revert, but no profit either. To add one later (EURC, cbBTC, …):
the same `approveSpender` line with that token; the bot picks it up within 5 minutes, no restart.

## 5. Validity e2e on mainnet (QA gap G1, ~cents)

docs/VALIDITY_E2E.md **Option C** with BOT as wallet A and LANE 1 as wallet B. It must print PASS (park →
trigger → promote → expire) before step 7 uses `-validity-live`.

## 6. Alerts to your phone

Make a Discord channel → Integrations → Webhook → copy the URL. On the server: `export ALERT_WEBHOOK=<url>`
(env only). The bot then sends `NO_BLOCK`, `RPC_ERRORS`, `M1_KILLED`, `LOW_GAS` to Discord.

## 7. Go live (server)

⚠️ **One password for all keys:** the BOT key and every lane key are unlocked with the SAME env variable
(`BOT_KEY_PW`, cmd/liqbot/live.go). If LANE1's keystore has another password, re-encrypt it with the BOT one
before day 1 (Mac: `cast wallet import` the same key again with the BOT password), or W6 refuses to start.

**Docker (Oracle):** keys mounted read-only from `~/mev-keys` (outside the repo), the password passed by name
(`-e BOT_KEY_PW` copies it from your shell: it is never typed into the command line or shown by `docker ps`):

```bash
cd ~/mev-forge && git pull && docker compose build
read -s -p "bot key password: " BOT_KEY_PW; export BOT_KEY_PW; echo
docker run -d --name w6-live --env-file .env -e BOT_KEY_PW -u $(id -u):$(id -g) \
  -v $PWD/results:/app/results -v $PWD/data:/app/data -v $HOME/mev-keys:/keys:ro liqbot:latest \
  detect -modules m1 -modules-config config/base_modules_w6.json -m1-wait-batch \
  -live -confirm-live base -bot-key /keys/<bot file> -bot-address <BOT address> \
  -validity-live -lane-keys /keys/<lane1 file> \
  -flashblocks=false -rps 3 -poll 2s -range-whole -range-blocks 20 -m1-wait-max 10 -duration 168h \
  -out-dir results/10-detect-live/w6
unset BOT_KEY_PW
docker logs -f w6-live     # Ctrl-C stops only the log view
```
No `--restart`: a live bot that crashed is looked at before it runs again. Stop: `docker stop -t 60 w6-live`.

Without Docker (Mac / a server with Go):

```bash
git pull && go build -o bin/liqbot ./cmd/liqbot
export RPC2_URL=https://mainnet.base.org
read -s "BOT_KEY_PW?bot key password: "; export BOT_KEY_PW; echo
./bin/liqbot detect -modules m1 -modules-config config/base_modules_w6.json -m1-wait-batch \
  -live -confirm-live base -bot-key ~/mev-keys/<bot file> -bot-address <BOT address> \
  -validity-live -lane-keys ~/mev-keys/<lane1 file> \
  -flashblocks=false -rps 3 -poll 2s -range-whole -range-blocks 20 -m1-wait-max 10
```
**Same flags as the W5.7 dry run (w57-oracle, 2026-11-09)**: no `-local-dex` (untested after the fixes),
`-m1-wait-max 10` (20 timed out 88 %), `-m1-wait-batch`. Live = exactly what was tested.
The last line = the free-RPC setup the Oracle dry run proved (2026-11-08: 0 pauses in 7 h): dRPC free main +
Chainstack free as `RANGE_RPC_URL` in `.env` (CLAUDE.md LESSONS). Same flags as the dry run, so live = what was tested.

⚠️ **`-m1-wait-batch` needs more ETH in LANE 1** (AUDIT A4-4): each extra borrower adds 225k gas limit = +0.0045 ETH up
front (2 borrowers 0.0225 ETH, 3 = 0.027). The `live` start line prints how many borrowers the lane can afford; a
bigger batch is refused by the sequencer and those positions wait for the next re-price. With 0.019 ETH: drop the flag.

It refuses to start if any gate fails, and lists which one. **Check the printed `modules` line:** `validity_only`,
size $2,000, gas $40/day, loss $10/day, 2 reverts, revert_gas 200k (a lost race, 187k measured, priced at the gas a revert burns, contracts/test/LostRace.t.sol), bid floor 15.5 gwei (Dumidu 2026-11-09, was $5 gas). Without `-validity-live` the W6 config sends nothing (validity-only).

## 8. Watch (daily, docs/TUNING.md)

`./bin/liqbot pnl --days 7` · the `RESULT` lines · the Discord alerts. **One knob a day.** Scale only from profit
(ROADMAP W6.5).

**Stop at once:** Ctrl-C (nothing is left open: every tx has a deadline and the contract holds nothing).
To take a lane's rights away: `cast send $L "setBot(address,bool)" <LANE1> false ...`.
