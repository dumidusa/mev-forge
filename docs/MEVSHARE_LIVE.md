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
| deployer | ~0.002 ETH once | your Mac (`cast wallet new`) | deploys EthBackrun, then empty |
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

ETH = $1,694 (DefiLlama, OBSERVED 2026-11-24). **Fund: deployer 0.002 ETH + bot 0.01 ETH ≈ 0.012 ETH ≈ $20.**
No capital: the backrun borrows from Morpho (holds 17,678 WETH, OBSERVED). The bot stops at 0.002 ETH (`MIN_BOT_ETH`).

## Steps (A1 = server, Mac = your laptop)

1. **Mac**: three new wallets (write down addresses only; keystores stay on the Mac except the bot's).

```bash
cast wallet new ~/mev-keys   # run 3 times (deployer, owner, bot); it asks a password for each keystore file
```

2. **Mac**: send 0.002 ETH to the deployer, 0.01 ETH to the bot (from an exchange / your wallet).
3. **Mac**: deploy (constructor: Morpho, WETH, OWNER, BOT):

```bash
cd contracts && forge create src/EthBackrun.sol:EthBackrun --rpc-url https://ethereum-rpc.publicnode.com \
  --keystore ~/mev-keys/<deployer file> --broadcast \
  --constructor-args 0xBBBBBbbBBb9cC5e90e3b3Af64bdAF62C37EEFFCb 0xC02aaA39b223FE8D0A0e5C4F27eAD9083C756Cc2 <OWNER> <BOT>
```

4. **Mac**: write `deployments/ethereum.json` (address + commit + compiler), commit it (no keys in it):

```json
{ "ethbackrun": "0x<deployed address>", "commit": "<git hash>", "solc": "0.8.28", "evm": "cancun", "optimizer_runs": 1000000 }
```

5. **A1**: copy ONLY the bot keystore to `~/mev-keys/eth-bot` (chmod 600), put `ALERT_WEBHOOK=` in `.env`, then:

```bash
./tools/mevshare.sh start
```

The start refuses unless: chain id 1 · contract has code · `BOT()` = our key · `WETH()` = config WETH · `OWNER()` ≠ bot.

## Daily

| Command | What |
|---|---|
| `./tools/mevshare.sh status` | would send / sent / WON / relay errors / KILLED |
| `./tools/mevshare.sh report` | last 10-min report (incl. the `LIVE:` line: kept WETH, bids, gas) |
| `./tools/mevshare.sh kill` | stop sending NOW (kill file); `resume` to undo |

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
