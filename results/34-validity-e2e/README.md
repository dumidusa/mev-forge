# 34 · validity tx end-to-end on Base Sepolia (W5.1b c)

`liqbot validity-e2e` (steps: docs/VALIDITY_E2E.md). Closes docs/BASE_ORDERING.md risk #1
("deployed sequencer may differ"). Every run saves `validity_e2e_<utc>.txt` here.

## Runs

| date | result | promoted where (OBSERVED) | note |
|---|---|---|---|
| 2026-11-11 19:40 UTC, MAINNET, tip 0.001 gwei | 5 PASS, 1 FAIL | step 4: parked tx NOT mined in 30 s after the trigger (expired) | accepted + parked fine; a promoted tx at 0.001 gwei was never picked |
| 2026-11-11 19:46 UTC, MAINNET, tip 1 gwei | **6 PASS, 0 FAIL** | trigger block 56,179,981 idx 2 · parked tx **same block idx 3, right after**, status 1 | validity txs WORK on Base mainnet (OBSERVED); a near-zero tip can leave a promoted tx unpicked → live floor 15.5 gwei is far above |
