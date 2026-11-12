# 60 · W6.6 step 1: where SVR keeps latestSecondaryRoundId (2026-11-12)

`tools/svr_slot_check.py` (read-only, public RPC; test: tools/test_svr_slot_check.py). Per SVR DualAggregator: its last
SecondaryRoundIdUpdated(r) at block B → storage slot 13 (`s_hotVars`) bits 80..111 must equal r at B and differ at B−1.

Run: `--blocks 600000 --addrs <the 12 of data/svr_feeds_base.json>` (blocks 56,023,520..56,623,520 ≈ 33 h, OBSERVED):

| aggregator | feed | block | round | result |
|---|---|---|---|---|
| 0x05c84a58… | ETH / USD | 56,550,995 | 13,443 | ✅ PASS 13,394 → 13,443 |
| 0x13723399… | BTC / USD | 56,527,254 | 102,702 | ✅ PASS |
| 0xe5ec87a3… | BTC / USD | 56,528,249 | 15,620 | ✅ PASS |
| 0x243d5582… | DOGE / USD | 56,526,761 | 2,674 | ✅ PASS |
| 0x43151d66… | SOL / USD | 56,515,401 | 5,923 | ✅ PASS |
| 0x57b82354… | SOL / USD | 56,493,304 | 2,242 | ✅ PASS |
| 0x540e67a1… | ADA / USD | 56,493,287 | 3,935 | ✅ PASS |
| 0xb00e68fb… | ZEC / USD | 56,586,417 | 6,434 | ✅ PASS |
| 0xd175aa4e… | LTC / USD | 56,463,494 | 2,603 | ✅ PASS |
| 0xfa9ebd1f… | XRP / USD | 56,532,462 | 2,529 | ✅ PASS |
| 0x440a3800… | XRP / USD | — | — | ⏳ no secondary update in 33 h |
| 0xaa768940… | HYPE / USD | — | — | ⏳ no secondary update in 33 h |

**10 PASS, 0 FAIL.** W6.6 may watch (slot 13, mask bits 80..111) on the 10 proven aggregators; the 2 unproven ones
stay OFF until a run sees an update on them (allowlist, never assumed).

Design finding: the primary transmit writes round r (the new price) to storage BEFORE the auction; the winner's tx only
sets latestSecondaryRoundId = r. So a parked tx can wait on `slot13[80..111] == r` with the price already known:
an exact round-id predicate, no price-crossing math.
