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
