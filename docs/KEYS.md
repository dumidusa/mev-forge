# KEYS — 3 roles, where they live (W5.4)

```text
deployer ──deploys Liquidator once──► then holds nothing
owner    ◄──every profit, in the same tx── Liquidator ◄──calls── bot (server)
         can sweep / set allowances          OWNER, BOT = immutables, owner != bot
```

| Role | Where | Holds | If stolen |
|---|---|---|---|
| **owner** | hardware wallet or your Mac only — **never on the server** | all profit | real loss → protect most |
| **bot** | the server, key file outside the repo | gas money only (~$20–50 ETH on Base) | thief can only run our own liquidations (minProfit + deadline guards); profits already at the owner |
| **deployer** | your Mac, once | a little ETH for the deploy | nothing to steal after the deploy |

## Make them (on your Mac, when we reach W6 — not now)
```bash
# Foundry's cast makes an encrypted keystore (asks for a password; nothing is printed)
mkdir -p ~/mev-keys && chmod 700 ~/mev-keys
cast wallet new ~/mev-keys                 # run 3 times: bot, owner, deployer (rename the files)
```
The bot reads its key with `internal/signer`: keystore JSON + password from an env variable
(`BOT_KEY_PW`, flag `-bot-key-pw-env`; the day-1 steps are in docs/W6_DAY1.md), or a raw hex file with mode 600. It refuses a key file inside the repo folder,
a world-readable raw key, and never prints the key (only the address).

## Rules
- never paste a private key or password in chat, git, logs or config files
- owner != bot (the contract constructor refuses it)
- rotate the bot key if the server is ever suspected: deploy a new Liquidator with the new BOT (immutable)
- gas tip: the **owner keeps at least 1 unit** (1 wei-sized amount) of every profit token (USDC, WETH, …). A payout
  to an owner balance of exactly 0 writes a new storage slot (~22k gas); to a non-zero balance ~5k. Lower gas per
  liquidation = a higher tip per gas for the same profit in the validity-tx fee auction (QA_W5.md G9)
