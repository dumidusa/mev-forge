# Morpho pre-liquidation scanner

Read-only scanner. Answers one question: **is Morpho pre-liquidation worth building a bot for?**

```
mevsim preliq --chain base --rpc $BASE_RPC
mevsim preliq --chain ethereum --rpc $ETH_RPC --max-log-span 2000
```

Chains with presets: `ethereum`, `base`, `arbitrum`, `optimism`, `polygon`.
Other chains: `--chain custom --factory 0x.. --from-block N`.

## How it works

```
PreLiquidationFactory ──CreatePreLiquidation──▶ every pre-liq contract
        │                                          (market, preLLTV, LIF, LCF, oracle)
        ▼
Morpho ──SetAuthorization(borrower → contract)──▶ who opted in / opted out
        │
        ├──PreLiquidate events──────────────▶ history: count, volume, bonus, liquidators, gas
        ├──Liquidate on opted-in borrowers──▶ MISSED windows (fell to normal liquidation)
        ▼
snapshot @ block: position + market + oracle ──▶ zone + exact max quote per borrower
```

Zones (per position):

| Zone | Condition | Meaning |
|---|---|---|
| healthy | LTV ≤ preLLTV | nothing to do |
| **PRE-LIQ** | preLLTV < LTV ≤ LLTV | callable now |
| liquidatable | LTV > LLTV | pre-liq reverts, normal liquidation |

The quote copies `PreLiquidation.preLiquidate` integer math (rounding included):

```
quotient = (LTV − preLLTV) / (LLTV − preLLTV)
preLIF   = preLIF1 + quotient × (preLIF2 − preLIF1)    bonus multiplier
preLCF   = preLCF1 + quotient × (preLCF2 − preLCF1)    max share of debt
bonus    = seized × price / 1e36 − repaid               (loan-token units, gross)
```

No flash loan needed: `preLiquidate(..., data)` calls `onPreLiquidate` on your
contract after sending the collateral and before taking the loan token.

## Output

- Report on stdout (adoption, history, missed windows, snapshot).
- CSVs in `data/preliq/<chain>/`: `contracts.csv`, `events.csv`,
  `missed_liquidations.csv`, `positions.csv` (raw integers, for Python analysis).

## RPC notes

- `--event-prices` (default on) reads the oracle at each past event block → archive node.
- Free tiers limit `eth_getLogs` ranges: the scanner halves the range on limit
  errors automatically; set `--max-log-span 500` (Alchemy free) to avoid retries.

## Not modelled

- Interest accrued since a market's `lastUpdate` (debt slightly understated).
- Gas and DEX cost of selling seized collateral.
- Competition for the same window (see liquidator concentration in the report).

Note: Morpho's SDK marks pre-liquidation support as deprecated
(`morpho-org/sdks`, `addresses.ts`). Check the "events per 1M blocks" section
to see whether activity is still alive.
