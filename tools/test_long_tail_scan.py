#!/usr/bin/env python3
"""Offline tests for long_tail_scan.py (R15): hand-made Stage 1 rows, no network."""
import csv
import os
import subprocess
import sys
import tempfile

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import long_tail_scan as lt  # noqa: E402

DAY = 86400
T0 = 1_760_000_000


def test_selectors():
    try:
        from Crypto.Hash import keccak
    except ImportError:
        print("  (pycryptodome missing: skipped)")
        return
    k = lambda s: "0x" + keccak.new(digest_bits=256, data=s.encode()).hexdigest()[:8]
    assert lt.SEL_PROVIDER == k("ADDRESSES_PROVIDER()")
    assert lt.SEL_MARKET_ID == k("getMarketId()")
    assert lt.SEL_COMPTROLLER == k("comptroller()")
    assert lt.SEL_SYMBOL == k("symbol()")


def row(chain, proto, venue, bot, usd, day):
    return dict(chain=chain, protocol=proto, venue=venue, bot=bot, bonus_usd=float(usd), ts=T0 + day * DAY,
                gas_usd="0.05")


def test_est_you_and_scaling():
    # one pool, 60 covered days: leader 'a' $600, bots b..k $100 each (10 bots after the leader, only 9 count)
    rs = [row("hyperevm", "aave", "0xpool", "a", 600, 0)] + \
         [row("hyperevm", "aave", "0xpool", b, 100, 60) for b in "bcdefghijk"]
    days = lt.chain_days(rs)
    assert days == {"hyperevm": 60.0}
    d = lt.summarize(rs, days, {}, {}, {})[0]
    # total 1,600 over 60 d -> $800/30d · est = avg(#2-#10) = 100 x 30/60 = $50 · leader 600/1600
    assert d["bonus_30d"] == 800.0 and d["est_you_30d"] == 50.0 and d["bots"] == 11
    assert d["leader_share"] == 0.375 and d["adapter"] == "SAME"
    # day 60 holds $1,000 of $1,600 = 62.5 % -> concentration flag
    assert d["best_month_share"] == 0.625 and d["verdict"] == "❌ < $500 · ⚠ one month > 50 %", d["verdict"]


def test_comptroller_grouping_and_tags():
    rs = [row("bsc", "compv2", "0xctoken1", "a", 3000, 0), row("bsc", "compv2", "0xctoken2", "b", 3000, 30),
          row("bsc", "compv2", "0xctoken2", "c", 3000, 30)]
    comp = {("bsc", "0xctoken1"): "0xcomp", ("bsc", "0xctoken2"): "0xcomp"}
    ds = lt.summarize(rs, lt.chain_days(rs), comp, {("bsc", "0xcomp"): "vUSDC,vBNB"}, {})
    assert len(ds) == 1 and ds[0]["deployment"] == "0xcomp" and ds[0]["liqs"] == 3
    # $9k over 30 d, est = avg(b, c) = $3k -> focus; NEW adapter (no compv2 adapter in the bot)
    assert ds[0]["est_you_30d"] == 3000.0 and ds[0]["adapter"] == "NEW" and ds[0]["verdict"].startswith("✅")
    assert ds[0]["big_name"] is False                      # "vUSDC" is not a big-name match
    assert lt.adapter_tag("base", "aave", "0xa", {"base": {"0xa"}}) == "OURS"
    assert lt.verdict(5000, 0.9, None, "SAME") == "❌ leader > 80 %"
    assert lt.verdict(800, 0.5, 0.7, "NEW") == "⚠️ add-on needs NEW adapter · ⚠ one month > 50 %"


def test_abi_decoding():
    s = "Aave Base Market".encode()
    enc = "0x" + f"{32:064x}" + f"{len(s):064x}" + s.hex().ljust(64, "0")
    assert lt.abi_string(enc) == "Aave Base Market"
    assert lt.abi_string("0x" + b"MKR".hex().ljust(64, "0")) == "MKR"     # bytes32-style symbol
    assert lt.word_addr("0x" + "0" * 24 + "ab" * 20) == "0x" + "ab" * 20
    assert lt.word_addr("0x") is None
    assert lt.BIG.search("Aave Ethereum Market") and not lt.BIG.search("HyperLend Core")


def test_end_to_end_offline():
    with tempfile.TemporaryDirectory() as d:
        os.makedirs(os.path.join(d, "s1", "x"))
        cols = ["chain", "protocol", "venue", "bot", "bonus_usd", "ts", "tx", "borrower", "block", "verified", "gas_usd"]
        with open(os.path.join(d, "s1", "x", "liqs.csv"), "w", newline="") as f:
            w = csv.DictWriter(f, fieldnames=cols)
            w.writeheader()
            for i in range(12):
                w.writerow(dict(chain="monad", protocol="aave", venue="0xp", bot=f"b{i % 4}", bonus_usd=200,
                                ts=T0 + i * 3 * DAY, tx=f"0x{i}", borrower="0xu", block=i, verified="True", gas_usd=0.01))
            w.writerow(dict(chain="monad", protocol="aave", venue="0xp", bot="x", bonus_usd=9e9, ts=T0, tx="0xbad",
                            borrower="0xu", block=99, verified="False", gas_usd=0))       # unverified: left out
        out = os.path.join(d, "out")
        here = os.path.dirname(os.path.abspath(__file__))
        p = subprocess.run([sys.executable, os.path.join(here, "long_tail_scan.py"), "--glob",
                            os.path.join(d, "s1", "**", "liqs.csv"), "--no-rpc", "--out-dir", out],
                           capture_output=True, text=True)
        assert p.returncode == 0, p.stderr
        rep = open(os.path.join(out, "report.txt")).read()
        assert "12 verified Stage 1 liquidations" in rep and "monad" in rep, rep
        # 12 x $200 = $2,400 over 33 d -> $2,182/30d; 4 bots x $600 -> est = $600 x 30/33 = $545 -> add-on
        rows = list(csv.DictReader(open(os.path.join(out, "deployments.csv"))))
        assert len(rows) == 1 and abs(float(rows[0]["est_you_30d"]) - 545.45) < 0.01, rows
        assert rows[0]["verdict"].startswith("⚠️ add-on"), rows[0]["verdict"]   # SAME adapter, not "needs NEW"
        assert "needs NEW" not in rows[0]["verdict"]


if __name__ == "__main__":
    for name, fn in list(globals().items()):
        if name.startswith("test_"):
            fn()
            print("ok", name)
