# 60 · W6.6 step 1: where SVR keeps latestSecondaryRoundId (2026-11-12)

`tools/svr_slot_check.py` (read-only, public RPC; test: tools/test_svr_slot_check.py). Per SVR DualAggregator: its last
SecondaryRoundIdUpdated(r) at block B → storage slot 13 bits 80..111 must equal r at B and differ at B−1.

| aggregator | feed | block | round | result |
|---|---|---|---|---|
| 0x05c84a58… | ETH / USD | 56,550,995 | 13,443 | PASS 13,394 → 13,443 |
| 0x540e67a1… | ADA / USD | 56,493,287 | 3,935 | PASS 3,934 → 3,935 |
| 0xd175aa4e… | LTC / USD | 56,463,494 | 2,603 | PASS 2,481 → 2,603 |
| 0xe5ec87a3… | BTC / USD | 56,528,249 | 15,620 | PASS 15,618 → 15,620 |

4 / 4 PASS (OBSERVED, 160k-block window). Still to prove: the other SVR feeds (XRP ×2, SOL, DOGE, HYPE, ZEC): pass
their aggregator addresses with --addrs (the live bot's data/svr_feeds_base.json lists the ones it found) and a
window with an auction round on each.
