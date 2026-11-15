# liqbot drill 20261115-135216 UTC · fork block 56493240 · faults false · round roll ON

| stage | verdict | what happened |
|---|---|---|
| fork | PASS | anvil fork of base at block 56493240 (2026-11-12 13:10:23 UTC, hash = the real chain's, OBSERVED) in 1s · fork chain id 84530001: a tx signed here is invalid on chain 8453 · race block 56493241: 39 liquidations in 1 market(s) |
| setup | PASS | 3 test wallets made in memory (bot + 2 lanes, 0.0356 fork ETH each lane) · BOT immutable swapped in the fork's code (3 copies) · the owner's setBot(lane) txs mined in block 56493241 · stand-in sequencer + 3 RPC proxies on 127.0.0.1 |
| gates | PASS | all 6 live gates passed on the fork with config/base_modules_w6.json [config/base_modules_w6.json]: live true · caps size $2000 gas/day $40 loss/day $10 · contract has code · BOT + 2 lanes allowed · balances >= one park (gas limit 1125000 x max fee at the 23.0 gwei cap) |
| plan | PASS | detector found 23 of the 39 race positions near their trigger (23 handed) · M1: 23 simulated, 3 sent, 20 dropped · -gas-base 175000: v:0x0ca101…29196a size $1254.22 NET $60.62 gas 371219 (limit 556828) tip 23.00 gwei · v:0x0ca101…fba2a5 size $1999.72 NET $101.93 gas 444319 (limit 666478) tip 23.00 gwei (NET at the drill's DefiLlama prices, ESTIMATED) |
| park | PASS | 2 of 2 lanes parked, the first in block 56493247 (6 blocks after the bot started; this machine: 52.4s wall incl. faults, OBSERVED) · predicates false -> waiting, lane nonces unchanged · 9 plans queued behind the lanes |
| preempt | PASS | 1 better plan(s) replaced a parked tx on the same lane + nonce; the sequencer took each one (tip and max fee >= 1.1 x the old ones) · validity: v:0x0ca10126f6c94cbd9cf0a48cc9516ae5e3dec5aa68303e6d988ee37c5149bf0d:0x761fffabd313559d71334e8f816be85ce9fba2a5 replaced v:0x0ca10126f6c94cbd9cf0a48cc9516ae5e3dec5aa68303e6d988ee37c5149bf0d:0x2555a868e322fd307998e5d37112b18fe8b8b2c8 on lane 2 (priority 4948 vs 982, tip 18.32 -> 23.00 gwei) |
| roll | PASS | a round with the SAME answer was written (no log: the detector cannot see it) · 100 blocks later every lane's tx waits for the NEXT round and the sequencer holds it (expired at its bound -> settle -> rollPassed -> re-parked) |
| promote | PASS | the REAL update tx 0xc1bd31e6… replayed as tx #0 of block 56493362 · 2 of our txs promoted right behind it, highest tip first, each liquidated: v:0x0ca101…b1f824 tx #1 (tip 23.00 gwei), v:0x0ca101…fba2a5 tx #2 (tip 23.00 gwei) · real gas: v:0x0ca101…b1f824 used 449141 of plan 457319, v:0x0ca101…fba2a5 used 393544 of plan 444319 (OBSERVED on the fork) |
| book | PASS | 109 blocks after the race the live tick settled the lanes (nonce moved = included), read the receipts and the Runner booked 2 landed, NET $232.80 today (drill prices, ESTIMATED) · RESULT M1 0x7bda9a3e42fb… landed · NET $112.99 · gas $18.27 (tip $18.27) 131.328 of 0x833589fc ; RESULT M1 0xfcca6a3ebf05… landed · NET $119.81 · gas $20.85 (tip $20.85) 140.73 of 0x833589fc |
| seq-rules | PASS | every tx the live sender sent passed the stand-in's rules (predicates, bound <= 60 s ahead, balance >= gas limit x max fee, nonce, +10 % replacement): accepted 5, replaced 1, promoted 2, expired unused 2, refused 0 · 0 park(s) on a lane AFTER its win used the new nonce |
| faults | SKIP | -faults=false: a clean RPC |
| rivals | INFO | NOT in the drill's block. The real winners' priority fee for our 2 position(s) (OBSERVED): 0xe436…f824: winner 900.00 gwei vs ours 23.00 · 0x761f…a2a5: winner 611.83 gwei vs ours 23.00 -> our tx would be ahead in 0 of 2 |

verdict: PASS
