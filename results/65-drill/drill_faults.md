# liqbot drill 20261115-135322 UTC · fork block 56493240 · faults true · round roll ON

| stage | verdict | what happened |
|---|---|---|
| fork | PASS | anvil fork of base at block 56493240 (2026-11-12 13:10:23 UTC, hash = the real chain's, OBSERVED) in 1s · fork chain id 84530001: a tx signed here is invalid on chain 8453 · race block 56493241: 39 liquidations in 1 market(s) |
| setup | PASS | 3 test wallets made in memory (bot + 2 lanes, 0.0356 fork ETH each lane) · BOT immutable swapped in the fork's code (3 copies) · the owner's setBot(lane) txs mined in block 56493241 · stand-in sequencer + 3 RPC proxies on 127.0.0.1 |
| gates | PASS | all 6 live gates passed on the fork with config/base_modules_w6.json [config/base_modules_w6.json]: live true · caps size $2000 gas/day $40 loss/day $10 · contract has code · BOT + 2 lanes allowed · balances >= one park (gas limit 1125000 x max fee at the 23.0 gwei cap) |
| plan | PASS | detector found 23 of the 39 race positions near their trigger (23 handed) · M1: 23 simulated, 2 sent, 21 dropped · -gas-base 175000: v:0x0ca101…b2d327 size $718.73 NET $27.72 gas 371221 (limit 556831) tip 23.00 gwei · v:0x0ca101…29196a size $1254.22 NET $60.62 gas 371219 (limit 556828) tip 23.00 gwei (NET at the drill's DefiLlama prices, ESTIMATED) |
| park | PASS | 2 of 2 lanes parked, the first in block 56493247 (6 blocks after the bot started; this machine: 1.4s wall incl. faults, OBSERVED) · predicates false -> waiting, lane nonces unchanged · 10 plans queued behind the lanes |
| preempt | SKIP | no plan was clearly better (1.5 x) than a parked one in this race: nothing to replace |
| roll | PASS | a round with the SAME answer was written (no log: the detector cannot see it) · 90 blocks later every lane's tx waits for the NEXT round and the sequencer holds it (expired at its bound -> settle -> rollPassed -> re-parked) |
| promote | PASS | the REAL update tx 0xc1bd31e6… replayed as tx #0 of block 56493352 · 2 of our txs promoted right behind it, highest tip first, each liquidated: v:0x0ca101…fba2a5 tx #1 (tip 23.00 gwei), v:0x0ca101…b1f824 tx #2 (tip 23.00 gwei) · real gas: v:0x0ca101…fba2a5 used 449141 of plan 444319, v:0x0ca101…b1f824 used 393544 of plan 457319 (OBSERVED on the fork) |
| book | PASS | 109 blocks after the race the live tick settled the lanes (nonce moved = included), read the receipts and the Runner booked 2 landed, NET $232.80 today (drill prices, ESTIMATED) · RESULT M1 0x6c1484621e88… landed · NET $112.99 · gas $18.27 (tip $18.27) 131.329 of 0x833589fc ; RESULT M1 0x552c6f2a869f… landed · NET $119.81 · gas $20.85 (tip $20.85) 140.729 of 0x833589fc |
| seq-rules | PASS | every tx the live sender sent passed the stand-in's rules (predicates, bound <= 60 s ahead, balance >= gas limit x max fee, nonce, +10 % replacement): accepted 4, replaced 0, promoted 2, expired unused 2, refused 0 · 0 park(s) on a lane AFTER its win used the new nonce |
| faults | PASS | injected on the main RPC: 114 x 429, 7 x 402 text, 4 x hang (3s) of 464 requests · pool (overflow): lagging node (15 blocks behind) answered 78 reads with OLD state and 450 x 'header not found'; clean node 189 requests, 21 x 429, 1 x hang · bot clients moved 584 calls to another endpoint |
| rivals | INFO | NOT in the drill's block. The real winners' priority fee for our 2 position(s) (OBSERVED): 0x761f…a2a5: winner 611.83 gwei vs ours 23.00 · 0xe436…f824: winner 900.00 gwei vs ours 23.00 -> our tx would be ahead in 0 of 2 |

verdict: PASS
