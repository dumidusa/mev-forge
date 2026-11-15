# 65 · Race drill (`liqbot drill`) — 2026-11-15

Live code path (detector → M1 → validity sender incl. preemption + round roll → promote → settle → Runner)
replayed on an anvil fork of Base at block 56,493,240 (cbETH race, results/59). Stand-in sequencer enforces
predicates, the 60 s bound, lane balance, nonce and the +10 % replacement rule. Never mainnet keys (fork chain id
84530001: a tx signed here is invalid on 8453). Never sends.

| run | verdict | report |
|---|---|---|
| clean RPC (`-faults=false`) | PASS, all 8 stages (preempt fired once, 982 → 4948 priority) | drill_clean.md |
| faults: main 114×429 · 7×402 · 4 hangs; pool = node 15 blocks behind (78 OLD reads, 450 header-not-found) | PASS (preempt SKIP: no 1.5× plan) | drill_faults.md |

Real gas on the fork (OBSERVED): 449,141 / 393,544 vs plan 444,319 / 457,319 → -gas-base 175000 is within ±10 %.

⚠️ **rivals (OBSERVED, real chain):** the winners of our 2 positions paid **612 and 900 gwei** priority; we bid
23 gwei (cap). The pipeline works; **we lose on the fee**, not on speed or bugs. With cap 23 we would be ahead in 0 of 2.

Run: `PATH=$HOME/.foundry/bin:$PATH DRILL_FORK_URL=https://base-rpc.publicnode.com ./bin/liqbot drill [-faults=false]`
(mainnet.base.org rate-limits eth_getLogs → use publicnode or an archive URL in DRILL_FORK_URL; env only.)

Drill fixes found while running it (2026-11-15):
1. lagging node floor = the SETUP block, not the fork block (else it always says "lane not allowed")
2. fork cheats (evm_mine, eth_sendTransaction) use a no-retry client with a 11 min timeout: a retried evm_mine
   mined a 2nd block ("mined 49, expected 47")
