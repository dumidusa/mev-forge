# MEV-Share live runbook (track #3, Ethereum)

```text
A1 server ── mevshare-dry -live on ──► relay.flashbots.net (mev_sendBundle: [user hint, our tx])
                │                                   │ lands? builder includes the whole bundle, or nothing
                │ hints (SSE, mev-share.flashbots.net)
                ▼                                   ▼
        EthBackrun.sol (Ethereum)  ── Morpho flash (fee 0) → swap → swap → repay → bid to coinbase → rest to OWNER
```

## Keys (3 different wallets, DEFI_CONTRACT_GUIDELINES §11)

| Wallet | Holds | Where | Used for |
|---|---|---|---|
| deployer | ~0.003 ETH once | your Mac (`cast wallet new`) | deploys EthBackrun, then empty |
| owner | receives the profit (WETH) | your Mac / hardware wallet, **never on the server** | `sweep`, receives every win |
| bot | ~0.01 ETH gas money | A1 `~/mev-keys/eth-bot` (keystore, password typed at start) | the only key that may call `backrun()` |

The Flashbots auth key is a fresh in-memory key per run (it only names us to the relay, holds nothing).

## How much ETH (2026-11-24 prices; ESTIMATED)

| Item | Gas | At base 0.124 gwei (p50 of 300 blocks, OBSERVED) | At 1 gwei | At 5 gwei (busy day) |
|---|---|---|---|---|
| deploy EthBackrun (deployer) | 1,468,314 (estimate on a mainnet fork) | 0.0003 ETH ≈ $0.5 | 0.0015 ETH ≈ $2.5 | 0.0073 ETH ≈ $12 |
| one WON backrun (bot pays, owner's WETH pays it back ×1.3) | ~330–500k (fork test 308k–474k + 21k) | 0.00005 ETH ≈ $0.09 | 0.0004 ETH | 0.002 ETH |
| bot balance so a tx is valid | 600k limit × 2 × base | 0.00015 ETH | 0.0012 ETH | 0.006 ETH |
| a bundle that does NOT land | — | **$0** | $0 | $0 |

ETH = $1,694 (DefiLlama, OBSERVED 2026-11-24). **Fund: deployer 0.003 ETH + bot 0.01 ETH ≈ 0.013 ETH ≈ $22** (leftover deployer ETH can go to the bot).
No capital: the backrun borrows from Morpho (holds 17,678 WETH, OBSERVED). The bot stops at 0.002 ETH (`MIN_BOT_ETH`).

## Steps (A1 = server, Mac = your laptop) — every command tested 2026-11-26 on a mainnet fork (Foundry 1.7.1)

**Step 0 · Mac: update + run the tests**

```bash
foundryup
cd ~/mev-forge && git pull && cd contracts
[ -d lib/forge-std ] || forge install foundry-rs/forge-std --no-git
forge test --match-contract EthBackrun
ETH_FORK_RPC=https://ethereum-rpc.publicnode.com forge test --match-contract EthBackrunFork -vv
```

Expect 22 + 3 passed. Stop if anything fails.

**Step 1 · Mac: Slither** (static analysis; guidelines §10)

```bash
pipx install slither-analyzer && pipx install solc-select
solc-select install 0.8.28 && solc-select use 0.8.28
cd ~/mev-forge/contracts && slither src/EthBackrun.sol --filter-paths "lib|test"
```

Expected and OK: `arbitrary-send-eth` (the bid to `block.coinbase`), `low-level-calls`, `reentrancy-events`. Anything
else → paste it to Claude before deploying.

**Step 2 · Mac: wallets** (each asks a password; the keystore file is encrypted with it)

```bash
mkdir -p ~/mev-keys && chmod 700 ~/mev-keys
cast wallet new ~/mev-keys deployer
cast wallet new ~/mev-keys eth-bot
```

OWNER (receives every profit): best an address you already control (MetaMask / hardware wallet). Never a key on the
server. Write down the three addresses (public, safe to share):

```bash
cast wallet address --keystore ~/mev-keys/deployer
cast wallet address --keystore ~/mev-keys/eth-bot
```

**Step 3 · fund on ETHEREUM mainnet** (not Base!): deployer **0.003 ETH**, bot **0.01 ETH**. Check:

```bash
cast balance <DEPLOYER> --ether --rpc-url https://ethereum-rpc.publicnode.com
cast balance <BOT> --ether --rpc-url https://ethereum-rpc.publicnode.com
```

**Step 4 · Mac: deploy** (fork test: gas limit 1,468,314 → max cost at the 1 gwei cap 0.0015 ETH; at today's base fee ~0.0003)

```bash
cd ~/mev-forge/contracts
forge create src/EthBackrun.sol:EthBackrun --rpc-url https://ethereum-rpc.publicnode.com \
  --keystore ~/mev-keys/deployer --broadcast --gas-price 1gwei --priority-gas-price 0.05gwei \
  --constructor-args 0xBBBBBbbBBb9cC5e90e3b3Af64bdAF62C37EEFFCb 0xC02aaA39b223FE8D0A0e5C4F27eAD9083C756Cc2 <OWNER> <BOT>
```

`--gas-price 1gwei` is a CAP: if the base fee is above it the tx waits (it never overpays). It prints `Deployed to: 0x…`.

**Step 5 · Mac: verify on-chain** (each must print what you passed)

```bash
A=<DEPLOYED ADDRESS>; R=https://ethereum-rpc.publicnode.com
cast call $A "BOT()(address)" --rpc-url $R
cast call $A "OWNER()(address)" --rpc-url $R
cast call $A "WETH()(address)" --rpc-url $R
cast call $A "MORPHO()(address)" --rpc-url $R
```

**Step 6 · record it**: send Claude the deployed address (public) → it writes `deployments/ethereum.json`, checks it
on-chain, pushes. (Format the start script reads: `{ "ethbackrun": "0x…", "commit": "…", "solc": "0.8.28" }`.)

**Step 7 · A1: the bot key only** (never copy deployer / owner):

```bash
scp ~/mev-keys/eth-bot ubuntu@<A1>:~/mev-keys/eth-bot
ssh ubuntu@<A1> 'chmod 600 ~/mev-keys/eth-bot'
```

**Step 8 · A1: start with small caps** (`ALERT_WEBHOOK=` in `.env` for phone alerts)

```bash
cd ~/mev-forge && git pull
CAP_SIZE_USD=1000 CAP_GAS_ETH_DAY=0.003 ./tools/mevshare.sh start
./tools/mevshare.sh status
```

The start refuses unless: chain id 1 · contract has code · `BOT()` = our key · `WETH()` = config WETH · `OWNER()` ≠ bot
(all proven on an anvil fork). Optional: leftover deployer ETH → bot
(`cast send <BOT> --value 0.002ether --keystore ~/mev-keys/deployer --rpc-url https://ethereum-rpc.publicnode.com`).

## Dashboard (read-only, docs/MEVSHARE_DASH.md)

The bot serves its own page on the server's localhost (`127.0.0.1:9118`). On the Mac:

```bash
ssh -L 9119:127.0.0.1:9118 a1
```

then open http://localhost:9119/dash (money · funnel · health · rivals · last 50 bundles; refresh 5 s).

## Daily

| Command | What |
|---|---|
| `./tools/mevshare.sh status` | would send / sent / WON / relay errors / KILLED |
| `./tools/mevshare.sh report` | last 10-min report (incl. the `LIVE:` line: kept WETH, bids, gas) |
| `./tools/mevshare.sh kill` | stop sending NOW (kill file); `resume` to undo |
| `./tools/mevshare.sh dash` | dashboard up? + the tunnel command |

## Safety model (what can go wrong, what stops it)

| Risk | Guard |
|---|---|
| unprofitable / stale state | contract: profit ≥ bid + minProfit else revert → `canRevert:false` → bundle dropped, $0 |
| a builder lands our tx reverted (should never happen) | 1 reverted landing → KILLED (needs restart) + alert |
| gas estimate wrong | minProfit = gas × base × 1.125 × 1.3; daily gas cap `CAP_GAS_ETH_DAY` (0.006 ETH) |
| bot key stolen | it can only call `backrun()`; profit always goes to OWNER; it holds ≤ 0.01 ETH |
| fee-on-transfer / honeypot token | swap or K check reverts → bundle dropped; unverified (*) tokens are not sent unless `LIVE_UNVERIFIED=1` |
| relay errors | 10 in a row → 5 min pause; alert |
| anything else | `./tools/mevshare.sh kill` |

Not done yet (before more money than gas): Slither (blocked in the cloud session: run `slither contracts/src/EthBackrun.sol`
on the Mac) and a fresh-eyes review of EthBackrun.sol (guidelines §10).
