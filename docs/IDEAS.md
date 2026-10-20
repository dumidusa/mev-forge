# IDEAS — how a new idea gets into the system (without breaking it)

```text
 1 CARD      write 5 lines below (2 min)                         anyone, any time
 2 SCORE     5 questions → score 0–10                            in chat, 5 min
 3 RESEARCH  one read-only script in tools/ → results/<NN>/      gets an R-number in ROADMAP
 4 GATE      est. NET ≥ $2k/month → build · $500–2k → cheap add-on only · < $500 → park (CLAUDE.md §6)
 5 MODULE    adapter behind an interface, OFF by default (flag)  never edits the running core
 6 DRY-RUN   1 week on the server: decides, does not send
 7 LIVE      small caps first; monthly review: < $500/month for 3 months → switch off (RULE 3)
```

**Kill early:** an idea that fails a step is moved to "Parked" with the reason (it may come back when rules change).

## Card template

```text
ID / name:
What:            one sentence
Why others miss it:
Money source:    liquidation bonus / arb gap / redemption / ...   flash loan? yes/no
Cheapest test:   which data, which script
```

## Score (2 points each, 0–10)

| Question | 0 | 1 | 2 |
|---|---|---|---|
| size: NET $/month if it works (ESTIMATED) | < $500 | $500–2k | > $2k |
| competition | crowded | some bots | few / none seen |
| reuse: same core / contract / adapters? | new stack | partly | yes |
| test cost | weeks / paid data | days | one script on data we have |
| risk (rules, capital, legality) | high | medium | low (no user harm, no sandwich / front-run) |

Score ≥ 6 → research now · 4–5 → queue · < 4 → park.

## Board

| ID | Idea | Score | Step | Result / reason |
|---|---|---|---|---|
| R9 | L2 arb with validity txs | – | 3 research | ⬜ |
| R10 | CEX–DEX on Base | – | 3 research | ⬜ |
| R11 | crash-day study (which chains) | – | 3 research | ⬜ |
| R12 | scheduled liquidations (timelocks) | – | 3 research | ⬜ |
| R13 | PT time-decay oracles | – | 3 research | ⬜ |
| R14 | Liquity redemptions | – | 3 research | ⬜ |
| R15 | long-tail forks | – | 3 research | ⬜ |
| R16 | Dutch-auction liquidations | – | 3 research | ⬜ |
| R17 | cross-chain borrowers | – | 3 research | ⬜ |
| R18 | bundled dust | – | 3 research | ⬜ |
| R19 | AI rule-watcher | – | 3 research | ⬜ |

## Parked

| Idea | Why | Re-check when |
|---|---|---|
| pre-liquidations | ~$0, dying (study) | Morpho changes pre-liq rules |
| backrun-only bot | ~$0 now → only as an add-on | — |
| L2 DEX arb (classic) | small pie, crowded, many bots lose after spam | R9 (validity txs) is positive |
