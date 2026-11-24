# VALIDITY E2E (W5.1b c): prove validity txs on the real Base Sepolia sequencer

```text
Flag contract (Sepolia):  flag = 0
1 PARK     wallet A: hit() IF storage[Flag][0] == 1        validity tx, waits in the sequencer
2 WAIT     3 blocks: A's nonce must not move               -> parked, no gas
3 TRIGGER  wallet B: set(1)                                normal tx
4 PROMOTE  A's hit() lands right after set(1)              -> the fast path works for real
5 EXPIRE   hit() IF flag == 2 (never), bound +5 blocks     -> expires unused, nonce reused
```

Test ETH only, test keys only. Nothing here touches mainnet (the command refuses any chain but 84532).

## 1. Two test wallets (outside the repo)

```bash
mkdir -p ~/mev-keys && chmod 700 ~/mev-keys
cast wallet new ~/mev-keys      # wallet A: asks a password, prints the address + file name
cast wallet new ~/mev-keys      # wallet B
ls ~/mev-keys                   # two keystore JSON files
```

## 2. Free Base Sepolia ETH

Send ~0.005 ETH (ASSUMED: plenty; one tx costs well under 0.0001) to **both** addresses from a Base Sepolia
faucet (for example the Coinbase Developer Platform faucet, or bridge Sepolia ETH via the Base bridge).

## 3. Deploy the Flag contract with wallet B

```bash
cd ~/Downloads/"mev-sim 7"/contracts
forge create src/e2e/Flag.sol:Flag --rpc-url https://sepolia.base.org --keystore ~/mev-keys/<B file> --broadcast
# copy "Deployed to: 0x..."
cd ..
```

## 4. Run the test

```bash
go build -o bin/liqbot ./cmd/liqbot
read -s -p "password A: " E2E_PW_A; export E2E_PW_A; echo
read -s -p "password B: " E2E_PW_B; export E2E_PW_B; echo
./bin/liqbot validity-e2e --flag 0x<Flag> --key-a ~/mev-keys/<A file> --key-b ~/mev-keys/<B file>
```

About 1 minute. Prints PASS / FAIL per step and saves `results/34-validity-e2e/validity_e2e_<utc>.txt`.

| step fails | what it means |
|---|---|
| 1 sequencer accepts | method / params format differ from our reading of the docs → fix `internal/validity` before W6 |
| 2 parked | the tx was included while the predicate was false → predicates are not enforced as we think |
| 4 promoted | not promoted, or several blocks late → the fast path is weaker than designed (BASE_ORDERING risk 1, 7) |
| 5 expired | the bound / nonce handling differs → fix the lane logic |

## Option C: no test ETH → the same test on Base MAINNET (~cents)

Use the two TEST wallets (never the owner key, never a wallet that holds funds; W6 day 1 uses the fresh BOT + LANE 1
wallets on purpose, docs/W6_DAY1.md step 5), each with a little real ETH **on Base** (e.g. one
Binance withdrawal on the "Base" network, then `cast send` a share to the other wallet).

```bash
cd contracts && forge create src/e2e/Flag.sol:Flag --rpc-url https://mainnet.base.org --keystore $KEY_B --broadcast; cd ..
./bin/liqbot validity-e2e -mainnet i-pay-real-gas --flag $FLAG --key-a $KEY_A --key-b $KEY_B
```

Cost: deploy + ~5 small txs, ESTIMATED a few cents of gas. The Flag contract guards nothing (anyone may set it).
A PASS here is the same proof as on Sepolia, on the exact sequencer the bot will use.

## Race test (2026-11-24): does a LOST validity tx cost $0? (`liqbot validity-race`, results/76 decision 1)

Decides the "now" path: send liquidatable-NOW hits (SVR leftovers) as validity txs with only the position "="
predicate. Safe only if the sequencer re-checks predicates at INCLUSION, so a tx whose position was taken a moment
earlier is dropped, not included and reverted. The docs do not say this for a tx that was already promoted.

```text
Race.sol   slot 0 pos (1 open / 0 taken) · slot 1 gate · take(): require(pos == 1 && gate == 1); pos = 0
A (us) parks take()  IF gate == 1 AND pos == 1   tip LOW  ┐ both promoted at the same moment when C opens the gate,
B (rival) parks the same                         tip HIGH ┘ like rivals parked on one price update; B goes first
C setGate(1)
PASS  A never included (nonce unchanged after its bound)            -> a lost race costs $0
FAIL  A included + reverted "taken"                                  -> a lost race pays gas: keep the path OFF
```

| trial | what it proves |
|---|---|
| LOSE × 3 | the case above (3 runs: one could be luck) |
| WIN | our higher tip lands right after the gate; the rival is not included |
| TAKEN | the rival took it with a normal tx BEFORE ours arrived: ours parks on a false predicate, never included |
| NOW | everything true on arrival: included at once (blocks / seconds after the send) |

Three TEST wallets (A, B, C), each with ~0.002 ETH. Never the bot, lane or owner wallets: the tool refuses a
wallet with more than `-max-wallet-eth 0.05`, and the live bot must not be using any of them.

```bash
cd contracts && forge test --match-contract RaceTest && forge create src/e2e/Race.sol:Race --rpc-url https://mainnet.base.org --keystore $KEY_C --broadcast; cd ..
```
```bash
read -s -p "pw A: " E2E_PW_A; export E2E_PW_A; echo; read -s -p "pw B: " E2E_PW_B; export E2E_PW_B; echo; read -s -p "pw C: " E2E_PW_C; export E2E_PW_C; echo
```
```bash
./bin/liqbot validity-race -mainnet i-pay-real-gas --race 0x<Race> --key-a $KEY_A --key-b $KEY_B --key-c $KEY_C
```

About 3-4 minutes (each race waits out its 20 s bound). Cost ESTIMATED < $0.10 (C's open/setGate txs + one take()
per race at Base's ~0.005 gwei base fee + 0.01 / 0.1 gwei tips). A FAIL costs one reverted take() (~30k gas, cents).
Base Sepolia works the same without `-mainnet` (Sepolia sequencer: may differ from mainnet, BASE_ORDERING risk 1).
Report: `results/34-validity-e2e/validity_e2e_race_<utc>.txt`. INVALID = no verdict (re-run), not a pass.
