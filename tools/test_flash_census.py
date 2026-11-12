#!/usr/bin/env python3
"""Offline tests for flash_census.py (hand-made logs + hand-computed numbers, no network).
Run: python3 tools/test_flash_census.py"""
import os
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import flash_census as fc  # noqa: E402


# ---------------------------------------------------------------- keccak-256 (own code: the check never gets skipped)
def keccak256(data):
    rc = [0x0000000000000001, 0x0000000000008082, 0x800000000000808A, 0x8000000080008000, 0x000000000000808B, 0x0000000080000001,
          0x8000000080008081, 0x8000000000008009, 0x000000000000008A, 0x0000000000000088, 0x0000000080008009, 0x000000008000000A,
          0x000000008000808B, 0x800000000000008B, 0x8000000000008089, 0x8000000000008003, 0x8000000000008002, 0x8000000000000080,
          0x000000000000800A, 0x800000008000000A, 0x8000000080008081, 0x8000000000008080, 0x0000000080000001, 0x8000000080008008]
    rot = [[0, 36, 3, 41, 18], [1, 44, 10, 45, 2], [62, 6, 43, 15, 61], [28, 55, 25, 21, 56], [27, 20, 39, 8, 14]]
    mask = (1 << 64) - 1

    def rol(v, n):
        return ((v << n) | (v >> (64 - n))) & mask if n else v

    rate = 136
    p = bytearray(data)
    p.append(0x01)
    while len(p) % rate:
        p.append(0)
    p[-1] |= 0x80
    A = [[0] * 5 for _ in range(5)]
    for off in range(0, len(p), rate):
        for i in range(rate // 8):
            A[i % 5][i // 5] ^= int.from_bytes(p[off + 8 * i: off + 8 * i + 8], "little")
        for c in rc:
            C = [A[x][0] ^ A[x][1] ^ A[x][2] ^ A[x][3] ^ A[x][4] for x in range(5)]
            D = [C[(x - 1) % 5] ^ rol(C[(x + 1) % 5], 1) for x in range(5)]
            A = [[A[x][y] ^ D[x] for y in range(5)] for x in range(5)]
            B = [[0] * 5 for _ in range(5)]
            for x in range(5):
                for y in range(5):
                    B[y][(2 * x + 3 * y) % 5] = rol(A[x][y], rot[x][y])
            A = [[B[x][y] ^ ((~B[(x + 1) % 5][y]) & B[(x + 2) % 5][y]) for y in range(5)] for x in range(5)]
            A[0][0] ^= c
    return b"".join(A[i % 5][i // 5].to_bytes(8, "little") for i in range(4))


def k(sig):
    return "0x" + keccak256(sig.encode()).hex()


def test_keccak_itself():
    # known answers: keccak256("") and the ERC-20 Transfer topic; a 136-byte input crosses the block boundary
    assert k("") == "0xc5d2460186f7233c927e7db2dcc703c0e500b653ca82273b7bfad8045d85a470"
    assert k("Transfer(address,address,uint256)") == "0xddf252ad1be2c89b69c2b068fc378daa952ba7f163c4a11628f55a4df523b3ef"
    assert len({k("a" * n) for n in (135, 136, 137, 272)}) == 4


def test_every_topic_is_the_keccak_of_its_signature():
    for topic, (name, sig) in fc.EVENTS.items():
        assert topic == k(sig), f"{name}: {sig} -> {k(sig)}, the table says {topic}"
    assert len(fc.EVENTS) == len(fc.T)                      # no name used twice
    # the 5 flash sources (docs/FABLE_WEEK.md H8) and what they mean
    assert fc.FLASH_SRC == {fc.T["FLASH_AAVE3"]: "aave3", fc.T["FLASH_AAVE2"]: "aave2", fc.T["FLASH_BAL2"]: "bal2",
                            fc.T["FLASH_MORPHO"]: "morpho", fc.T["FLASH_UNI3"]: "uni3"}
    assert fc.T["FLASH_MORPHO"].startswith("0xc76f1b4f") and fc.T["FLASH_AAVE3"].startswith("0xefefaba5")
    assert not set(fc.EVENTS) & set(fc.la.SWAPS)            # a swap topic is never also a tag


def test_tags():
    assert fc.tag_of("LIQ_MORPHO") == "liq" and fc.tag_of("AAVE_BORROW") == "position" and fc.tag_of("MORPHO_SUPPLY_COLL") == "position"
    assert fc.tag_of("MORPHO_SUPPLY") == "vault" and fc.tag_of("V4626_DEPOSIT") == "vault"      # the lender side = vaults
    assert fc.tag_of("V3_BURN") == "lp" and fc.tag_of("V4_MODIFY") == "lp"
    for noise in ("TRANSFER", "APPROVAL", "V2_SYNC", "AERO_SYNC", "AERO_FEES", "WETH_DEPOSIT", "AAVE_RESERVE_UPDATED",
                  "MORPHO_ACCRUE", "FLASH_MORPHO"):
        assert fc.tag_of(noise) == "", noise


# ---------------------------------------------------------------- hand-made receipts
FROM, BOT, OWNER, POOL1, POOL2 = "0x" + "a" * 40, "0x" + "b" * 40, "0x" + "c" * 40, "0x" + "1" * 40, "0x" + "2" * 40
MORPHO, PM4, USDC, WETH, ATOKEN = "0x" + "9" * 40, "0x" + "8" * 40, "0x" + "3" * 40, "0x" + "5" * 40, "0x" + "7" * 40
INFRA = {MORPHO, PM4}


def w(v):
    return f"{v:064x}"


def transfer(token, frm, to, v):
    return {"address": token, "topics": [fc.T["TRANSFER"], fc.pad(frm), fc.pad(to)], "data": "0x" + w(v)}


def ev(addr, topic, extra_topics=()):
    return {"address": addr, "topics": [topic, *extra_topics], "data": "0x"}


def receipt(logs, to=BOT, gas=300_000, price=10 ** 8, l1=10 ** 12):
    return {"transactionHash": "0x" + "f" * 64, "blockNumber": hex(1000), "from": FROM, "to": to, "status": "0x1",
            "gasUsed": hex(gas), "effectiveGasPrice": hex(price), "l1Fee": hex(l1), "logs": logs}


V3SWAP = next(t for t, kind in fc.la.SWAPS.items() if kind == "v3")
LOAN = [dict(src="morpho", lender=MORPHO, token=USDC, amount=1_000_000_000, who={BOT})]


def arb_receipt():
    """flash 1,000 USDC -> pool1: 1,000 USDC for 0.5 WETH -> pool2: 0.5 WETH for 1,003 USDC -> repay 1,000 ->
    3 USDC profit to the bot's own EOA wallet (OWNER, does nothing else in the tx)"""
    return receipt([
        ev(MORPHO, fc.T["FLASH_MORPHO"], (fc.pad(BOT), fc.pad(USDC))),
        transfer(USDC, MORPHO, BOT, 1_000_000_000),
        transfer(USDC, BOT, POOL1, 1_000_000_000), transfer(WETH, POOL1, BOT, 5 * 10 ** 17), ev(POOL1, V3SWAP),
        transfer(WETH, BOT, POOL2, 5 * 10 ** 17), transfer(USDC, POOL2, BOT, 1_003_000_000), ev(POOL2, V3SWAP),
        transfer(USDC, BOT, OWNER, 3_000_000),
        transfer(USDC, BOT, MORPHO, 1_000_000_000),
    ])


PX = {(USDC, 3600): 1e-6, (WETH, 3600): 2000 / 1e18}      # USD per RAW unit: USDC $1 (6 dec), WETH $2,000 (18 dec)


def test_arb_flow_gas_and_wallet():
    row = fc.parse_receipt(arb_receipt(), LOAN, INFRA)
    # C = {FROM, BOT}: USDC +1,000 (loan) -1,000 (pool1) +1,003 (pool2) -3 (to OWNER) -1,000 (repay) = 0; WETH +0.5 -0.5 = 0.
    # The profit left C towards OWNER: it shows up only as a passive receiver (cand)
    assert row["net"] == {}, row["net"]
    assert row["cand"] == {OWNER: {USDC: 3_000_000}}          # pools sent tokens / emitted logs: never a wallet
    assert row["swaps"] == 2 and row["pools"] == 2 and row["tags"] == {} and row["who"] == [BOT]
    assert fc.classify(row["tags"], row["swaps"], row["pools"]) == "DEX arb"
    # OWNER is an EOA -> the 3 USDC count as the bot's profit. gas = (300,000 x 0.1 gwei + 0.000001 ETH L1) x $2,000
    v = fc.value(row, 3600, PX, WETH, {OWNER: True})
    assert not v["unpriced"] and abs(v["gross"] - 3.0) < 1e-9 and abs(v["sink"] - 3.0) < 1e-9
    assert abs(v["gas"] - (300_000 * 10 ** 8 + 10 ** 12) * 2000 / 1e18) < 1e-12 and abs(v["gas"] - 0.062) < 1e-9
    assert abs(v["net"] - (3.0 - 0.062)) < 1e-9 and abs(v["loan"] - 1000.0) < 1e-9
    assert fc.resolve_kind("DEX arb", v["gross"], v["loan"]) == "DEX arb"     # 0.3 % of the loan: a profit
    # the same receiver as a CONTRACT (e.g. an aToken taking a repayment) is not the bot's wallet: GROSS 0, NET = -gas
    v = fc.value(row, 3600, PX, WETH, {OWNER: False})
    assert v["gross"] == 0 and v["sink"] == 0 and abs(v["net"] + 0.062) < 1e-9


def test_weth_wrap_and_unwrap_count():
    """WETH9 has no Transfer on wrap / unwrap: Deposit(dst) = mint to dst, Withdrawal(src) = burn from src"""
    def wlog(topic, who, v):
        return {"address": WETH, "topics": [topic, fc.pad(who)], "data": "0x" + w(v)}

    # the bot wraps 1 ETH (Deposit) and pays 1 WETH to a pool: no loss (before the fix: -1 WETH)
    row = fc.parse_receipt(receipt([wlog(fc.T["WETH_DEPOSIT"], BOT, 10 ** 18), transfer(WETH, BOT, POOL1, 10 ** 18)]), LOAN, INFRA, WETH)
    assert row["net"] == {}, row["net"]
    # the bot gets 2 WETH and unwraps 0.5 to pay the builder in ETH: the 0.5 is a cost (before the fix: invisible)
    row = fc.parse_receipt(receipt([transfer(WETH, POOL1, BOT, 2 * 10 ** 18), wlog(fc.T["WETH_WITHDRAWAL"], BOT, 5 * 10 ** 17)]), LOAN, INFRA, WETH)
    assert row["net"] == {WETH: 15 * 10 ** 17} and row["cand"] == {}
    # only the chain's wrapped token: another contract's Deposit(address,uint256) is not money
    row = fc.parse_receipt(receipt([{"address": USDC, "topics": [fc.T["WETH_DEPOSIT"], fc.pad(BOT)], "data": "0x" + w(9)}]), LOAN, INFRA, WETH)
    assert row["net"] == {}
    # without `wrapped` (old call) nothing changes
    row = fc.parse_receipt(receipt([wlog(fc.T["WETH_DEPOSIT"], BOT, 10 ** 18)]), LOAN, INFRA)
    assert row["net"] == {}


def test_unpriced_token_leaves_the_tx_out():
    row = fc.parse_receipt(arb_receipt(), LOAN, INFRA)
    assert fc.value(row, 3600, {(WETH, 3600): 2000 / 1e18}, WETH, {OWNER: True}) == dict(unpriced=True)   # no USDC price
    assert fc.value(row, 3600, {(USDC, 3600): 1e-6}, WETH, {OWNER: True}) == dict(unpriced=True)          # no gas-token price
    assert fc.value(row, 7200, PX, WETH, {OWNER: True}) == dict(unpriced=True)                            # another hour


def test_kinds():
    liq = fc.parse_receipt(receipt([ev(MORPHO, fc.T["LIQ_MORPHO"]), ev(POOL1, V3SWAP), ev(POOL2, V3SWAP)]), LOAN, INFRA)
    assert fc.classify(liq["tags"], liq["swaps"], liq["pools"]) == "liquidation"          # wins over 2 swaps
    lev = fc.parse_receipt(receipt([ev(MORPHO, fc.T["MORPHO_SUPPLY_COLL"]), ev(MORPHO, fc.T["MORPHO_BORROW"]), ev(POOL1, V3SWAP)]), LOAN, INFRA)
    assert fc.classify(lev["tags"], lev["swaps"], lev["pools"]) == "own position"
    lp = fc.parse_receipt(receipt([ev(POOL1, fc.T["V3_BURN"]), ev(POOL1, fc.T["V3_COLLECT"])]), LOAN, INFRA)
    assert fc.classify(lp["tags"], lp["swaps"], lp["pools"]) == "LP management"
    vault = fc.parse_receipt(receipt([ev(ATOKEN, fc.T["V4626_DEPOSIT"]), ev(POOL1, V3SWAP)]), LOAN, INFRA)
    assert fc.classify(vault["tags"], vault["swaps"], vault["pools"]) == "vault mint / redeem"
    one = fc.parse_receipt(receipt([ev(POOL1, V3SWAP), ev(POOL1, V3SWAP), ev(POOL2, "0x" + "ab" * 32)]), LOAN, INFRA)
    assert one["pools"] == 1 and one["swaps"] == 2 and one["unknown"] == [("0x" + "ab" * 32, 1)]
    assert fc.classify(one["tags"], one["swaps"], one["pools"]) == "other (<= 1 known swap)"
    # V4: one PoolManager, many pools -> the pool id (topic 1) tells them apart
    v4 = next(t for t, kind in fc.la.SWAPS.items() if kind == "v4")
    two = fc.parse_receipt(receipt([ev(PM4, v4, ("0x" + "01" * 32,)), ev(PM4, v4, ("0x" + "02" * 32,))]), LOAN, INFRA)
    assert two["pools"] == 2
    # a "profit" above 20 % of the loan is not a profit (own funds, or the loan came back through a contract outside C)
    assert fc.resolve_kind("DEX arb", -7010.74, 7011.0) == "unresolved" and fc.resolve_kind("DEX arb", 8.45, 8.0) == "unresolved"
    assert fc.resolve_kind("other (<= 1 known swap)", 0.38, 4084.0) == "other (<= 1 known swap)"
    assert fc.resolve_kind("liquidation", 900.0, 1000.0) == "liquidation" and fc.resolve_kind("DEX arb", 5.0, 0.0) == "DEX arb"


def test_caller_set():
    # tx.to = the lender itself / a zero address never joins C; an ERC-721 Transfer (4 topics) is not money
    nft = {"address": USDC, "topics": [fc.T["TRANSFER"], fc.pad(POOL1), fc.pad(BOT), "0x" + w(7)], "data": "0x"}
    row = fc.parse_receipt(receipt([transfer(USDC, MORPHO, BOT, 5), transfer(USDC, BOT, MORPHO, 5), nft], to=MORPHO), LOAN, INFRA)
    assert row["net"] == {} and row["cand"] == {}
    # an ERC-721 moved to / from C = a position NFT (a Fluid vault on Ethereum, 2026-11-12) -> own funds, not a profit
    pos = {"address": POOL2, "topics": [fc.T["TRANSFER"], fc.pad(fc.ZERO), fc.pad(FROM), "0x" + w(42)], "data": "0x"}
    row = fc.parse_receipt(receipt([pos, transfer(USDC, BOT, FROM, 43_019), ev(POOL1, V3SWAP), ev(POOL2, V3SWAP)]), LOAN, INFRA)
    assert row["tags"] == {"position": 1} and fc.classify(row["tags"], row["swaps"], row["pools"]) == "own position"
    # burn (to 0x0) = an outflow, never a wallet; a transfer inside C does not count
    row = fc.parse_receipt(receipt([transfer(WETH, BOT, fc.ZERO, 10), transfer(USDC, FROM, BOT, 99)]), LOAN, INFRA)
    assert row["net"] == {WETH: -10} and row["cand"] == {}


def test_decode_flash():
    lenders = {MORPHO: "morpho"}
    l = fc.decode_flash({"address": MORPHO, "topics": [fc.T["FLASH_MORPHO"], fc.pad(BOT), fc.pad(USDC)], "data": "0x" + w(123)}, lenders)
    assert l == dict(src="morpho", lender=MORPHO, token=USDC, amount=123, who={BOT})
    # Aave V3: target idx, asset idx, referral idx | initiator, amount, mode, premium
    l = fc.decode_flash({"address": ATOKEN, "topics": [fc.T["FLASH_AAVE3"], fc.pad(BOT), fc.pad(WETH), "0x" + w(0)],
                         "data": "0x" + w(int(FROM, 16)) + w(777) + w(0) + w(1)}, lenders)
    assert l["src"] == "aave3 (fork?)" and l["token"] == WETH and l["amount"] == 777 and l["who"] == {BOT, FROM}
    # Balancer V2: recipient idx, token idx | amount, fee
    l = fc.decode_flash({"address": fc.BAL2, "topics": [fc.T["FLASH_BAL2"], fc.pad(BOT), fc.pad(USDC)], "data": "0x" + w(55) + w(0)}, {fc.BAL2: "bal2"})
    assert (l["src"], l["token"], l["amount"]) == ("bal2", USDC, 55)
    # Uniswap V3: the event has no token -> taken from the pool's Transfer of the same amount in the receipt
    l = fc.decode_flash({"address": POOL1, "topics": [fc.T["FLASH_UNI3"], fc.pad(BOT), fc.pad(BOT)], "data": "0x" + w(0) + w(900) + w(0) + w(901)}, lenders)
    assert l["token"] is None and l["amount"] == 900
    row = fc.parse_receipt(receipt([transfer(WETH, POOL1, BOT, 900), transfer(WETH, BOT, POOL1, 901)]), [l], INFRA)
    assert row["loans"] == [("uni3 (fork?)", POOL1, WETH, 900)] and row["net"] == {WETH: -1}     # the 1 = the pool's fee
    assert fc.decode_flash({"address": MORPHO, "topics": [fc.T["TRANSFER"], fc.pad(BOT), fc.pad(USDC)], "data": "0x"}, lenders) is None


def test_vault_flash_needs_the_exact_amount_back():
    def lg(tx, token, frm, to, v):
        return dict(transfer(token, frm, to, v), transactionHash=tx, blockNumber=hex(5))

    out = [lg("0xA", USDC, PM4, BOT, 100), lg("0xB", USDC, PM4, BOT, 100), lg("0xC", WETH, PM4, BOT, 7), lg("0xC", WETH, PM4, POOL1, 3)]
    inn = [lg("0xA", USDC, BOT, PM4, 100),          # A: 100 out, 100 back -> a flash loan
           lg("0xB", USDC, BOT, PM4, 104),          # B: 100 out, 104 back -> a swap route, not a loan
           lg("0xC", WETH, POOL2, PM4, 10)]         # C: 7 + 3 out, 10 back (from another address) -> a flash loan
    loans, blk = fc.vault_flashes(out, inn, {PM4: "v4"})
    assert set(loans) == {"0xa", "0xc"} and blk["0xa"] == 5
    assert loans["0xa"] == [dict(src="v4", lender=PM4, token=USDC, amount=100, who={BOT})]
    assert loans["0xc"][0]["amount"] == 10 and loans["0xc"][0]["who"] == {BOT, POOL1}


def test_receipts_by_block_fallback():
    class FakeRpc:
        calls = []

        def batch(self, method, params_list):
            self.calls.append((method, [p[0] for p in params_list]))
            book = {"0xa": [{"transactionHash": "0xAA"}, {"transactionHash": "0xbb"}], "0xb": None}   # block 11 does not answer
            return [book.get(p[0]) for p in params_list]

    rpc = FakeRpc()
    got = fc.receipts_by_block(rpc, ["0xaa", "0xcc"], {"0xaa": 10, "0xcc": 11}, 50)
    assert [r["transactionHash"] for r in got] == ["0xAA"]            # only the wanted tx, other txs of the block dropped
    assert rpc.calls == [("eth_getBlockReceipts", ["0xa", "0xb"])]    # one call per block, batched


def test_batch_splits_on_a_node_limit():
    class Node(fc.Rpc):
        sizes = []

        def _post(self, payload, timeout):
            self.sizes.append(len(payload))
            if len(payload) > 20:   # HyperEVM's answer (OBSERVED 2026-11-12)
                return {"jsonrpc": "2.0", "id": None, "error": {"code": -32010, "message": "The batch request was too large"}}
            return [{"id": x["id"], "result": x["params"][0]} for x in payload]

    n = Node("http://x", rps=1e9)
    assert n.batch("m", [[i] for i in range(50)]) == list(range(50))
    assert n.max_batch <= 20                                      # learned the limit (it tried 50, then 25, then fits)
    n.sizes.clear()
    assert n.batch("m", [[i] for i in range(45)]) == list(range(45)) and max(n.sizes) <= 20


def test_block_time_and_percentiles():
    anchors = [(100, 1000), (200, 1200), (300, 2200)]
    assert fc.block_time(anchors, 100) == 1000 and fc.block_time(anchors, 150) == 1100       # 2 s blocks
    assert fc.block_time(anchors, 250) == 1700 and fc.block_time(anchors, 999) == 2200       # 10 s blocks, clamp
    xs = [5, 1, 3, 2, 4]
    assert fc.pct(xs, 0.5) == 3 and fc.pct(xs, 0.9) == 5 and fc.pct(xs, 0.1) == 1 and fc.pct([7], 0.9) == 7


def test_cluster_stats_and_flags():
    def r(bot, frm, net, gross=None, loan=1000.0):
        return dict(bot=bot, frm=frm, net=net, gross=net + 0.1 if gross is None else gross, gas=0.1, loan=loan, sink=0.0)

    # 1-day window: bot A +60, +20 · bot B +20 · bot C -10 -> NET 90/day = 2,700/30 d; leader A = 80 / (80 + 20) = 80 %
    rows = [r("A", "a1", 60), r("A", "a2", 20), r("B", "b1", 20), r("C", "c1", -10)]
    st = fc.cluster_stats(rows, 1.0)
    assert st["txs"] == 4 and st["bots"] == 3 and st["senders"] == 4 and abs(st["net30"] - 2700) < 1e-9
    assert st["leader"] == "A" and abs(st["leader_share"] - 0.8) < 1e-9
    assert st["median"] == 20 and st["p90"] == 60 and st["p10"] == -10 and abs(st["top_tx_share"] - 60 / 90) < 1e-9
    assert abs(st["loan30"] - 4 * 1000 * 30) < 1e-9 and not st["users"]
    assert fc.flag("DEX arb", st) == "❌ leader 80 %"
    # half a day of data scales x60; three even bots -> a candidate
    st = fc.cluster_stats([r("A", "a", 10), r("B", "b", 10), r("C", "c", 10)], 0.5)
    assert abs(st["net30"] - 1800) < 1e-9 and abs(st["leader_share"] - 1 / 3) < 1e-9
    assert fc.flag("liquidation", st) == "✅ candidate"
    assert fc.flag("own position", st).startswith("own funds") and fc.flag("unresolved", st).startswith("not a profit")
    assert fc.flag("vault mint / redeem", st).startswith("check") and fc.flag("outlier", st).startswith("⚠ CHECK")
    # small money, losses, one whale tx, one sender per tx
    assert fc.flag("DEX arb", fc.cluster_stats([r("A", "a", 1.0)], 30.0)) == "❌ < $500 / 30 d"
    lose = fc.cluster_stats([r("A", "a", -5), r("B", "b", -1)], 1.0)
    assert lose["leader_share"] is None and lose["top_tx_share"] is None and fc.flag("DEX arb", lose) == "❌ < $500 / 30 d"
    # one crash day = most of the money: flagged (CLAUDE.md §9: one month / day > 50 % -> say so)
    wave = [dict(r("A", "a", 10), hour=0), dict(r("B", "b", 10), hour=86400), dict(r("C", "c", 70), hour=2 * 86400),
            dict(r("D", "d", 5), hour=2 * 86400), dict(r("E", "e", 5), hour=3 * 86400)]
    st = fc.cluster_stats(wave, 4.0)
    assert abs(st["best_day_share"] - 0.75) < 1e-9 and fc.flag("liquidation", st) == "✅ candidate ⚠ top tx > 50 % ⚠ one day > 50 %"
    whale = fc.cluster_stats([r("A", "a", 95), r("B", "b", 5), r("C", "c", 5), r("D", "d", 40), r("E", "e", 40)], 1.0)
    assert fc.flag("DEX arb", whale) == "✅ candidate ⚠ top tx > 50 %"            # 95 of 185
    users = fc.cluster_stats([r("X", f"u{i}", 100) for i in range(10)], 1.0)       # one contract, ten senders
    assert users["users"] and fc.flag("other (<= 1 known swap)", users) == "users? (shared contract)"


def test_tables_and_outliers():
    base = dict(frm="f", sink=0.0, gas=0.1, loan=10_000_000.0, unknown=[("0x" + "ab" * 32, 2)], src="morpho", tx="0x1")
    rows = [dict(base, chain="base", kind="DEX arb", bot="A", net=5.0, gross=5.1),
            dict(base, chain="base", kind="DEX arb", bot="A", net=250_000.0, gross=250_000.1, tx="0xbig"),
            dict(base, chain="base", kind="own position", bot="U", net=900_000.0, gross=900_000.0)]
    clusters, bots = fc.build_tables(rows, [dict(chain="base", days=1.0)])
    kinds = {c["kind"]: c for c in clusters}
    assert set(kinds) == {"DEX arb", "outlier", "own position"}                   # the $250k tx is its own row
    assert kinds["DEX arb"]["txs"] == 1 and abs(kinds["DEX arb"]["net30"] - 150) < 1e-9
    assert kinds["outlier"]["flag"].startswith("⚠ CHECK") and kinds["own position"]["flag"].startswith("own funds")
    assert [b["bot"] for b in bots] == ["A"] and bots[0]["txs"] == 2 and bots[0]["sample"] == "0xbig"   # own funds: no bot row


def test_chain_table():
    for name, c in fc.CHAINS.items():
        assert name in fc.m.PUBLIC_RPC and name in fc.m.CHAIN_ID, name
        for a in list(c["lenders"]) + list(c["vaults"]) + c["tokens"] + [c["wrapped"]]:
            assert a == a.lower() and len(a) == 42 and a.startswith("0x"), (name, a)
        assert len(c["tokens"]) <= 10                    # publicnode: at most ~10 addresses per getLogs (OBSERVED)
        assert not set(c["lenders"]) & set(c["vaults"])
    assert fc.usd(1234567) == "$1.23M" and fc.usd(-87500) == "-$87.5k" and fc.usd(0.3) == "$0.30" and fc.usd(None) == "—"


if __name__ == "__main__":
    tests = [(n, f) for n, f in sorted(globals().items()) if n.startswith("test_") and callable(f)]
    for n, f in tests:
        f()
        print(f"ok  {n}")
    print(f"\n{len(tests)} tests passed")
