# W6 day 1: from dry-run to the first live tx (budget ~$50)

Only after the W5.7 week passed (docs/W57_RUNBOOK.md §4). Every step is small, and you see its result before
the next one. Keys live in `~/mev-keys/` (outside the repo, `chmod 700`); never paste a key or password in a chat.

**Dress rehearsal 2026-11-11** (local anvil fork of Base, throwaway keys, stand-in sequencer; nothing on mainnet):
steps 1–5 and 7–8 ran end to end; a planted cbETH/USDC borrower was parked by LANE 1, fired one block after the feed
moved and paid OWNER 96.79 USDC (gas used 473,554 × 15.5 gwei = 0.00734 ETH, OBSERVED on the fork; NET $81.70 in
`liqbot pnl`). After that one win LANE 1 held 0.0147 ETH < 0.0192: **no more parks until the refill**, and `LOW_GAS`
reads the balance every 5 min, so the alert can come up to 5 min after the win. What the fork can NOT prove: the real
sequencer's validity RPC (step 5 on mainnet), real rivals, the L1 data fee, free-RPC limits.

```text
 1 wallets ──► 2 fund ──► 3 deploy ──► 4 roles + approvals ──► 5 validity e2e ──► 6 alerts ──► 7 go live ──► 8 watch
```

## Budget (ESTIMATED, ETH ≈ $2.4k)

| Wallet | Holds | Why |
|---|---|---|
| **OWNER** (your Mac only, never on the server) | ~$3 of ETH | deploy (~$1) + setBot + approvals; **all profit arrives here** (as tokens) |
| **BOT** (server) | **0.006 ETH ≈ $13** | the live gate needs ≥ `-min-gas-eth 0.005` **at start**; step 5 spends a little BOT gas first, so exactly 0.005 is refused (fork rehearsal 2026-11-11, OBSERVED: 0.00499995 left → gate failed); pays gas + tip of landed txs |
| **LANE 1** (server) | **0.022 ETH ≈ $47** (ETH $2,125 OBSERVED 2026-11-10) | the validity lane. The sequencer only takes a tx if the wallet holds **gas limit × max fee** (EXACT, EIP-1559): 1.125M (750k measured gas × 1.5) × (17 gwei cap + 4 × base fee) ≈ **0.0192 ETH**; the live gate checks it at start (AUDIT A3-3 / A4-4 / R-GAS). A win pays ~0.012 ETH of tip at the floor (750k × 15.5 gwei, ESTIMATED) → **refill after each win** (`LOW_GAS` watches LANE 1). This balance is also the most the bot can ever lose |
| buffer | ~$20 | refills / a bad day |

The tip is paid in ETH from BOT / LANE, and the profit arrives as USDC / WETH in OWNER. So refill BOT / LANE from
the profit when the `LOW_GAS` alert fires.

## 1. Three wallets (Mac)

```bash
mkdir -p ~/mev-keys && chmod 700 ~/mev-keys
cast wallet new ~/mev-keys      # run 3x: owner, bot, lane1 (it asks a password, prints the address)
```

Write down the 3 addresses (addresses are public; the files + passwords are secret).

**To the server: only the BOT and LANE 1 files, never the OWNER file** (AUDIT A8: step 7 mounts the whole
`~/mev-keys` folder into the container, so whatever is in it is on the server):

```bash
ssh <server> 'mkdir -p ~/mev-keys && chmod 700 ~/mev-keys'
scp ~/mev-keys/<bot file> ~/mev-keys/<lane1 file> <server>:mev-keys/      # two files, by name (no -r, no *)
ssh <server> 'chmod 600 ~/mev-keys/* && ls -l ~/mev-keys'                 # 2 files, -rw-------
```

## 2. Fund (Base mainnet)

Send ETH on the **Base** network (e.g. a Binance withdrawal, network "Base"): ~$3 to OWNER, 0.006 ETH to BOT (0.005 gate + room for step 5),
0.022 ETH to LANE 1 (it pays the winning tips; below ~0.0192 ETH the gate refuses to start). Check: `cast balance <addr> --rpc-url https://mainnet.base.org --ether`

## 3. Deploy the Liquidator (OWNER pays, ~$1)

```bash
cd contracts && forge test                     # all green first (cloud session: tools/forge_cloud.sh)
#   fresh clone: `forge install foundry-rs/forge-std --no-git` once (contracts/lib is not in git)
forge create src/Liquidator.sol:Liquidator --rpc-url https://mainnet.base.org --keystore ~/mev-keys/<owner file> \
  --broadcast --constructor-args 0xBBBBBbbBBb9cC5e90e3b3Af64bdAF62C37EEFFCb 0xA238Dd80C259a72e81d7e4664a9801593F98d1c5 \
  <OWNER address> <BOT address>
# constructor(morpho_blue, aave_v3_pool, owner, bot): addresses from config/base.json. Copy "Deployed to: 0x..."
```

Add it to `config/base.json` inside `"contracts"` (the entry does not exist yet; without it the live gate says
"no contracts.liquidator in the chain config"):

```json
"liquidator": { "address": "0x<Deployed to>", "source": "deploy tx 0x<Transaction hash>, <date>" }
```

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

docs/VALIDITY_E2E.md **Option C** with BOT as wallet A and LANE 1 as wallet B (on purpose: the exact wallets of
step 7; they hold only gas money. The program's "never the bot key" warning is for wallets with funds). It must
print `6 PASS, 0 FAIL` (park → trigger → promote → expire) before step 7 uses `-validity-live`.

```bash
cd contracts && forge create src/e2e/Flag.sol:Flag --rpc-url https://mainnet.base.org --keystore ~/mev-keys/<lane1 file> --broadcast; cd ..
read -s "E2E_PW_A?BOT password: "; export E2E_PW_A; echo        # this command reads E2E_PW_A / E2E_PW_B, not BOT_KEY_PW
read -s "E2E_PW_B?LANE1 password: "; export E2E_PW_B; echo
./bin/liqbot validity-e2e -mainnet i-pay-real-gas --flag 0x<Flag> --key-a ~/mev-keys/<bot file> --key-b ~/mev-keys/<lane1 file>
unset E2E_PW_A E2E_PW_B
cast balance <BOT address> --rpc-url https://mainnet.base.org --ether     # must still be >= 0.005, else top up before step 7
```

Rehearsed 2026-11-11 on a local fork with a stand-in sequencer: 6 PASS (proves the bot's flow and these commands,
NOT the real sequencer: only this step on mainnet does). A `note  settle: … BlockOutOfRange / header not found`
line between step 4 and 5 is harmless (it asks for a block that does not exist yet).

## 6. Alerts to your phone

Make a Discord channel → Integrations → Webhook → copy the URL. On the server put it into **`.env`**
(`nano .env` → `ALERT_WEBHOOK=<url>`; `chmod 600 .env`). Not `export`: step 7's container only gets `.env` +
`BOT_KEY_PW`, so an exported URL never reaches it and the bot runs with **no Discord alerts, without saying so**
(AUDIT A8 N2); `export` also leaves the URL in the shell history. Prove it from inside the same image + env:

```bash
docker run --rm --env-file .env liqbot:latest alert-test     # "✅ sent to discord.com" + a message in the channel
```

The bot then sends `NO_BLOCK`, `RPC_ERRORS`, `M1_KILLED`, `LOW_GAS` to Discord. The webhook URL is a secret
(anyone who has it can post in the channel): never paste it in a chat.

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
  --log-opt max-size=50m --log-opt max-file=5 \
  -v $PWD/results:/app/results -v $PWD/data:/app/data -v $HOME/mev-keys:/keys:ro liqbot:latest \
  detect -modules m1 -modules-config config/base_modules_w6.json -m1-wait-batch \
  -live -confirm-live base -bot-key /keys/<bot file> -bot-address <BOT address> \
  -validity-live -lane-keys /keys/<lane1 file> \
  -flashblocks=false -rps 3 -poll 2s -range-whole -range-blocks 20 -m1-wait-max 10 -duration 168h \
  -out-dir results/10-detect-live/w6
unset BOT_KEY_PW
docker logs -f w6-live     # Ctrl-C stops only the log view
```
No `--restart`: a live bot that crashed is looked at before it runs again. Stop: `docker stop -t 60 w6-live`,
then **`docker rm w6-live`** (needed before the next `docker run` with that name anyway).
`--log-opt`: the same limits as docker-compose.yml; a plain `docker run` keeps its log without any limit and a full
disk stops the kill-switch state from being saved.

⚠️ **`docker inspect w6-live` prints every env value in clear text: `BOT_KEY_PW`, the RPC keys, the webhook**
(AUDIT A8 N1). Docker also keeps them in a root-only file until `docker rm`. Never paste `docker inspect` output
in a chat. `docker logs` no longer carries RPC keys in error lines (AUDIT A8-1); still skim a log before sharing it.

Without Docker (Mac / a server with Go):

```bash
git pull && go build -o bin/liqbot ./cmd/liqbot
set -a; source .env; set +a                  # BASE_RPC_URL (or ALCHEMY_KEY) + ENVIO_API_TOKEN: detect stops without them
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

⚠️ **`-m1-wait-batch` needs more ETH in LANE 1** (AUDIT A4-4): each extra borrower adds 225k gas limit = +0.0038 ETH up
front (EXACT at the 17 gwei cap + 4 × 0.005 gwei base fee: 1 borrower 0.0192, 2 = 0.0230, 3 = 0.0268 ETH; the old
0.0225 / 0.027 used a 20 gwei cap). **With the 0.022 ETH of step 2 the lane affords batches of 1** (fork rehearsal,
OBSERVED: "batches up to 1 borrower(s)"): the flag is harmless but does nothing until LANE 1 holds ≥ 0.024 ETH. The `live` start line prints how many borrowers the lane can afford; a
bigger batch is refused by the sequencer and those positions wait for the next re-price. With 0.019 ETH: drop the flag.

It refuses to start if any gate fails, and lists which one. **Check the printed `modules` line:** `validity-only true`,
max size $2000, gas/day $40, loss/day $10, 2 reverts, `revert gas 200000`, `floor 15.50 cap 17.00 gwei` (the line prints all of them since 2026-11-11; before it showed neither validity-only nor the bid floor) — revert_gas 200k (a lost race, 187k measured, priced at the gas a revert burns, contracts/test/LostRace.t.sol), bid floor 15.5 gwei (Dumidu 2026-11-09, was $5 gas). Without `-validity-live` the W6 config sends nothing (validity-only).

## 8. Watch (daily, docs/TUNING.md)

`./bin/liqbot pnl --days 7` · the `RESULT` lines · the Discord alerts. **One knob a day.** Scale only from profit
(ROADMAP W6.5).

**Stop at once:** Ctrl-C (nothing is left open: every tx has a deadline and the contract holds nothing).
To take a lane's rights away: `cast send $L "setBot(address,bool)" <LANE1> false ...`.
