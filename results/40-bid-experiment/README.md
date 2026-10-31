# 40 — X2 randomized bid experiment (Discovery Report D12)

Turn on in the modules config: `"bid_waiting_levels_bps": [100, 300, 600, 1000]` (2..8 levels). Each borrower gets one
level by hash (FNV-1a of the address mod n, Go `liquidation.ArmOf` = Python `bid_experiment.arm_of`), so the levels
are assigned like a coin flip and the win-rate difference is caused by the bid.

```bash
make research-bidx     # offline: win rate + 95 % Wilson interval + NET per level (live: our landed txs; dry-run: tip vs winner fee)
```
Keep the list fixed until every level has >= 30 races. **RESULT:** ⏳ needs W5.7 (dry-run) or W6 (live) races.
