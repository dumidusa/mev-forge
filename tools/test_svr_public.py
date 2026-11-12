#!/usr/bin/env python3
"""offline tests for svr_public (H1b): hand-computed numbers, no network"""
import os
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import svr_public as s  # noqa: E402

WAD = 10 ** 18


def test_keccak():
    try:
        from Crypto.Hash import keccak
    except ImportError:
        print("  (pycryptodome missing: keccak check skipped)")
        return
    k = lambda sig: "0x" + keccak.new(digest_bits=256, data=sig.encode()).hexdigest()  # noqa: E731
    for sig, want in [("Liquidate(bytes32,address,address,uint256,uint256,uint256,uint256,uint256)", s.T_LIQUIDATE),
                      ("AnswerUpdated(int256,uint256,uint256)", s.T_ANSWER),
                      ("SecondaryRoundIdUpdated(uint32)", s.T_SECONDARY), ("CutoffTimeSet(uint32)", s.T_CUTOFF)]:
        assert k(sig) == want, sig
    for name, sig in [("idToMarketParams", "idToMarketParams(bytes32)"), ("position", "position(bytes32,address)"),
                      ("market", "market(bytes32)"), ("price", "price()"), ("BASE_FEED_1", "BASE_FEED_1()"),
                      ("BASE_FEED_2", "BASE_FEED_2()"), ("QUOTE_FEED_1", "QUOTE_FEED_1()"), ("QUOTE_FEED_2", "QUOTE_FEED_2()"),
                      ("aggregator", "aggregator()"), ("symbol", "symbol()"), ("decimals", "decimals()"),
                      ("description", "description()"), ("latestRoundData", "latestRoundData()")]:
        assert k(sig)[:10] == s.SEL[name], name


def test_lif_and_gross():
    # LLTV 86 %: 1 / (1 - 0.3 x 0.14) = 1 / 0.958 = 1.043841336116910229... (floor, like the contract)
    assert s.lif(86 * WAD // 100) == 1043841336116910229
    # LLTV 38.5 %: 1 / (1 - 0.3 x 0.615) = 1.2262 -> capped at 1.15
    assert s.lif(385 * WAD // 1000) == 115 * WAD // 100
    # 1,000 USDC repaid (6 decimals) at LLTV 86 % -> bonus 43.841336 USDC
    assert s.gross_loan(1_000_000_000, 86 * WAD // 100) == 43_841_336


def test_is_healthy():
    # market: 1,000,000 assets borrowed, 1e12 shares. position: 5e11 shares -> ceil(5e11 x 1,000,001 / 1,000,001,000,000) = 500,000
    # collateral 1e18 (1 token); price P x 1e18 -> collateral worth P loan units; LLTV 86 %
    args = (5 * 10 ** 11, 10 ** 18, 1_000_000, 10 ** 12)
    lltv = 86 * WAD // 100
    assert s.is_healthy(*args, 600_000 * WAD, lltv)            # max borrow 516,000 >= 500,000
    assert s.is_healthy(*args, 581_396 * WAD, lltv)            # 581,396 x 0.86 = 500,000.56 -> 500,000: still healthy (edge)
    assert not s.is_healthy(*args, 581_395 * WAD, lltv)        # 581,395 x 0.86 = 499,999.7 -> 499,999 < 500,000
    assert s.is_healthy(0, 0, 1_000_000, 10 ** 12, 1, lltv)    # no debt


def test_fallback_block():
    # 2 s blocks, cutoff 10 s (before 2026-11-04): update at block 100, t = 1000 -> first block with t > 1010 is 106 (t = 1012)
    assert s.fallback_block(100, 1000, 1_000_000, 10, 2000) == 106
    # 2 s blocks, cutoff 30 s: t > 1030 -> block 116 (t = 1032); block 115 has t = 1030, not later
    assert s.fallback_block(100, 1000, 1_000_000, 30, 2000) == 116
    # 200 ms blocks, cutoff 30 s: the update is the 5th block of its second (ms 800) -> second 1031 starts 30.2 s later = 151 blocks
    assert s.fallback_block(100, 1000, 1_000_800, 30, 200) == 251
    # ... the 1st block of its second (ms 0) -> 31.0 s later = 155 blocks
    assert s.fallback_block(100, 1000, 1_000_000, 30, 200) == 255


def feed():
    f = s.Feed(30)
    f.add_round(10, block=100, ts=1000, ms=1_000_000, txi=1, li=5, answer=50_000)
    f.add_sec(round=10, block=100, txi=1, li=6, tx="0xauction10")
    f.add_round(11, block=200, ts=1200, ms=1_200_000, txi=0, li=0, answer=49_000)
    f.add_sec(round=11, block=203, txi=2, li=3, tx="0xaaa")
    f.add_round(12, block=300, ts=1400, ms=1_400_000, txi=0, li=0, answer=48_000)   # nobody writes the secondary round
    return f


def test_visible_rule():
    f = feed()
    assert f.visible(202, 0, 1204) == (10, "secondary")     # round 11 is 4 s old: hidden, the old secondary round counts
    assert f.visible(203, 4, 1206) == (11, "secondary")     # after the secondary update inside block 203
    assert f.visible(315, 0, 1430) == (11, "secondary")     # 1400 + 30 < 1430 is false: still hidden
    assert f.visible(316, 0, 1432) == (12, "fallback")      # 1400 + 30 < 1432: the primary round counts, no event
    f.add_sec(round=12, block=330, txi=0, li=0, tx="0xlate")
    assert f.visible(340, 0, 1480) == (12, "secondary")


def test_classify():
    f = [feed()]
    liq = lambda block, txi, li, ts, tx: dict(block=block, txi=txi, li=li, ts=ts, tx=tx)  # noqa: E731
    assert s.classify(liq(203, 2, 7, 1206, "0xaaa"), f, 2000)[0] == "AUCTION"          # update + liquidation in one tx
    cls, det = s.classify(liq(203, 5, 20, 1206, "0xbbb"), f, 2000)                      # another tx, same block, 3 txs later
    assert cls == "A" and det["gap_txs"] == 3 and det["upd_tx"] == "0xaaa" and det["round"] == 11
    assert s.classify(liq(203, 1, 1, 1206, "0xccc"), f, 2000)[0] == "SVR_OTHER"        # BEFORE the update tx: not (a)
    assert s.classify(liq(315, 0, 1, 1430, "0xddd"), f, 2000)[0] == "SVR_OTHER"        # one block too early for the fallback
    cls, det = s.classify(liq(316, 0, 1, 1432, "0xeee"), f, 2000)
    assert cls == "B" and det == dict(round=12, p_block=300, v_block=316, late_blocks=0, wait_s=32)
    cls, det = s.classify(liq(320, 0, 1, 1440, "0xfff"), f, 2000)
    assert cls == "B_LATE" and det["late_blocks"] == 4 and det["v_block"] == 316


def test_cutoff_change():
    # CutoffTimeSet inside the window (2026-11-04: 10 s -> 30 s): the old value is unknown from logs (None) until main()
    # reads it from archive storage; rounds before / after the change use their own cutoff
    f = s.Feed(30)
    f.set_cutoffs([(250, 3, 30)], 30)
    assert f.cutoff_at(100) is None and f.cutoff_at(250) == 30
    f.cutoffs[0] = (0, 0, 10)
    assert f.cutoff_at(249) == 10 and f.cutoff_at(251) == 30
    f.add_round(1, block=100, ts=1000, ms=1_000_000, txi=0, li=0, answer=1)
    assert f.visible(105, 0, 1010) == (0, "secondary")      # 1000 + 10 < 1010 false
    assert f.visible(106, 0, 1012) == (1, "fallback")


def test_build_feeds_and_decode():
    agg = "0x" + "ab" * 20
    pad = lambda n: "0x" + hex(n)[2:].rjust(64, "0")  # noqa: E731
    base = dict(address=agg, transactionHash="0xT", blockTimestamp=hex(1000), blockTimestampMs=hex(1_000_400))
    logs = [dict(base, topics=[s.T_ANSWER, pad(2 ** 256 - 5), pad(7)], data=pad(1000), blockNumber=hex(50), transactionIndex="0x1", logIndex="0x2"),
            dict(base, topics=[s.T_SECONDARY, pad(7)], data="0x", blockNumber=hex(51), transactionIndex="0x0", logIndex="0x0"),
            dict(base, topics=[s.T_CUTOFF], data=pad(30), blockNumber=hex(60), transactionIndex="0x0", logIndex="0x1")]
    f = s.build_feeds(logs, {agg: 30})[agg]
    assert f.rounds[7] == dict(answer=-5, block=50, ts=1000, ms=1_000_400, txi=1, li=2)     # int256 answer, ms kept
    assert f.sec == [dict(round=7, block=51, txi=0, li=0, tx="0xt")]
    assert f.cutoffs == [(0, 0, None), (60, 1, 30)]
    lg = dict(address=s.MORPHO, topics=[s.T_LIQUIDATE, "0x" + "11" * 32, pad(0xCA11E4), pad(0xB0440)],
              data="0x" + "".join(pad(v)[2:] for v in (1_000_000, 5, 2_000, 0, 0)),
              blockNumber=hex(77), transactionIndex="0x3", logIndex="0x9", transactionHash="0xABC", blockTimestamp=hex(1234))
    q = s.decode_liq(lg)
    assert (q["block"], q["txi"], q["li"], q["tx"], q["ts"], q["ms"]) == (77, 3, 9, "0xabc", 1234, 1_234_000)
    assert q["repaid"] == 1_000_000 and q["seized"] == 2_000 and q["borrower"].endswith("b0440") and q["market"] == "0x" + "11" * 32


def test_parse_state():
    w = lambda n: hex(n)[2:].rjust(64, "0")  # noqa: E731
    pos = "0x" + w(0) + w(5 * 10 ** 11) + w(10 ** 18)                       # supplyShares, borrowShares, collateral
    mkt = "0x" + w(0) + w(0) + w(1_000_000) + w(10 ** 12) + w(0) + w(0)     # ..., totalBorrowAssets, totalBorrowShares, ...
    lltv = 86 * WAD // 100
    assert s.parse_state([pos, mkt, "0x" + w(600_000 * WAD)], lltv) == dict(price=600_000 * WAD, healthy=True)
    assert s.parse_state([pos, mkt, "0x" + w(581_395 * WAD)], lltv)["healthy"] is False
    assert s.parse_state([pos, s.RPCError("missing trie node"), "0x1"], lltv) is None


def test_bid_sweep_and_stats():
    rows = [dict(gross_usd=100.0, prio_gwei=15.0, base_fee_gwei=0.01, day="d", gas_per_liq=400_000, tx="0x1", winner="0xa"),
            dict(gross_usd=20.0, prio_gwei=1.0, base_fee_gwei=0.01, day="d", gas_per_liq=100_000, tx="0x2", winner="0xa"),
            dict(gross_usd=500.0, prio_gwei=16.0, base_fee_gwei=0.01, day="e", gas_per_liq=300_000, tx="0x3", winner="0xb")]
    eth = lambda d: 2_000.0  # noqa: E731
    lo, hi = s.bid_sweep(rows, [15.5, 17.0], eth, keep=0.82, our_gas=750_000)
    # 15.5 gwei beats 15.0 and 1.0 (not 16.0). Our cost = 750,000 x 15.51 gwei x $2,000 = $23.265
    #   $100 x 0.82 - 23.265 = 58.735 (pays) · $20 x 0.82 - 23.265 < 0 (does not pay)
    assert lo["beat_n"] == 2 and abs(lo["beat_gross_share"] - 120 / 620) < 1e-12 and lo["pay_n"] == 1
    assert abs(lo["net_upper"] - 58.735) < 1e-9
    # 17 gwei beats all 3. Cost = 750,000 x 17.01 gwei x $2,000 = $25.515 -> 56.485 + 384.485 = 440.97
    assert hi["beat_n"] == 3 and hi["pay_n"] == 2 and abs(hi["net_upper"] - 440.97) < 1e-9
    # concentration of that $440.97: 2 rival txs · rival 0xb (= day "e") holds 384.485 of it
    assert hi["rival_txs"] == 2 and abs(hi["top_rival"] - 384.485 / 440.97) < 1e-12 and hi["top_day"] == hi["top_rival"]
    assert lo["rival_txs"] == 1 and lo["top_rival"] == 1.0
    # tips: 15 x 400k = 0.006 ETH = $12 · 1 x 100k = $0.2 · 16 x 300k = $9.6 -> 21.8 / 620
    assert abs(s.tip_share(rows, eth) - 21.8 / 620) < 1e-12
    st = s.group_stats(rows)
    assert st["n"] == 3 and st["gross"] == 620.0 and st["p50"] == 100.0 and st["top10"] == 1.0
    w = s.winners([dict(r, winner="0xa" if i < 2 else "0xb", sender=f"0x{i}", batch=1) for i, r in enumerate(rows)])
    assert [x["winner"] for x in w] == ["0xb", "0xa"] and abs(w[0]["share"] - 500 / 620) < 1e-12 and w[1]["eoas"] == 2
    assert s.updaters({"0x1", "0x2", "0x3"}, {"0x1": dict(winner="0xu", liqs=3), "0x2": dict(winner="0xu", liqs=0), "0x3": None}) == [("0xu", 2, 1)]


def test_rpc_batch_bounded_retries():
    """real RPC behaviour: a rate-limited batch is retried (bounded), a per-item revert comes back as RPCError"""
    rpc = s.RPC("https://example.invalid", 1000)
    sleeps = []
    real_sleep, s.time.sleep = s.time.sleep, lambda x: sleeps.append(x)
    try:
        answers = [{"error": {"code": -32011, "message": "request limit reached"}},                  # whole batch refused once
                   [{"id": 0, "result": "0x1"}, {"id": 1, "error": {"code": 3, "message": "execution reverted"}}]]
        rpc._post = lambda body: answers.pop(0)
        out = rpc.batch([("eth_call", []), ("eth_call", [])])
        assert out[0] == "0x1" and isinstance(out[1], s.RPCError) and len(sleeps) >= 1 and not answers
        calls = []

        def always_limited(body):
            calls.append(1)
            return {"error": "rate limit"}
        rpc._post = always_limited
        try:
            rpc.batch([("eth_blockNumber", [])], retries=3)
            raise AssertionError("must give up")
        except RuntimeError as e:
            assert "after 3 tries" in str(e) and len(calls) == 3
    finally:
        s.time.sleep = real_sleep


if __name__ == "__main__":
    for name, fn in list(globals().items()):
        if name.startswith("test_"):
            fn()
            print("ok", name)
