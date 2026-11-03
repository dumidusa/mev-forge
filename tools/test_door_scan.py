#!/usr/bin/env python3
"""Offline tests for door_scan.py (hand-made logs, no network)."""
import os
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import door_scan as ds  # noqa: E402

BOT, BOTC, USER = "0x" + "b" * 40, "0x" + "c" * 40, "0x" + "e" * 40
VAULT, POOL, USDC, TOK, WETH = "0x" + "1" * 40, "0x" + "2" * 40, "0x" + "3" * 40, "0x" + "4" * 40, "0x" + "5" * 40
PRICES = {USDC: (1.0, 6, "USDC"), WETH: (2000.0, 18, "WETH"), TOK: (0.5, 18, "TOK")}


def t(a):
    return "0x" + "0" * 24 + a[2:]


def transfer(token, frm, to, v):
    return {"address": token, "topic0": ds.T_TRANSFER, "topic1": t(frm), "topic2": t(to), "topic3": None, "data": "0x" + f"{v:064x}"}


def ev(addr, topic):
    return {"address": addr, "topic0": topic, "topic1": None, "topic2": None, "topic3": None, "data": "0x"}


def test_topics_keccak():
    try:
        from Crypto.Hash import keccak
    except ImportError:
        print("  (pycryptodome missing: keccak check skipped)")
        return
    k = lambda s: "0x" + keccak.new(digest_bits=256, data=s.encode()).hexdigest()
    assert ds.T_TRANSFER == k("Transfer(address,address,uint256)")
    assert ds.T_WETH_DEPOSIT == k("Deposit(address,uint256)") and ds.T_WETH_WITHDRAWAL == k("Withdrawal(address,uint256)")
    assert ds.T_MORPHO_LIQ == k("Liquidate(bytes32,address,address,uint256,uint256,uint256,uint256,uint256)")
    assert ds.T_AAVE_LIQ == k("LiquidationCall(address,address,address,uint256,uint256,address,bool)")
    for sig in ("Burn(address,int24,int24,uint128,uint256,uint256)", "Collect(address,address,int24,int24,uint128,uint128)",
                "DecreaseLiquidity(uint256,uint128,uint256,uint256)", "Collect(uint256,address,uint256,uint256)",
                "Burn(address,uint256,uint256,address)", "Burn(address,address,uint256,uint256)",
                "ModifyLiquidity(bytes32,address,int24,int24,int256,bytes32)", "Withdraw(address,address,address,uint256,uint256)",
                "Withdraw(address,address,address,uint256)", "Withdraw(bytes32,address,address,address,uint256,uint256)",
                "WithdrawCollateral(bytes32,address,address,address,uint256)", "Withdraw(address,address,uint256)",
                "WithdrawCollateral(address,address,address,uint256)", "DepositFinalized(address,address,address,address,uint256,bytes)",
                "ERC20BridgeFinalized(address,address,address,address,uint256,bytes)", "ETHBridgeFinalized(address,address,uint256,bytes)",
                "MintAndWithdraw(address,uint256,address)", "MintAndWithdraw(address,uint256,address,uint256)", "PoolBalanceChanged(bytes32,address,address[],int256[],uint256[])",
                "Withdrawn(address,uint256)", "Unstaked(address,uint256)", "RemoveLiquidity(address,uint256[],uint256[],uint256,uint256)",
                "RemoveLiquidityOne(address,uint256,uint256,uint256)", "RemoveLiquidityOne(address,int128,uint256,uint256,uint256)",
                "Supply(address,address,address,uint256,uint16)", "Mint(address,address,uint256,uint256,uint256)",
                "Deposit(address,address,uint256,uint256)", "Mint(address,uint256,uint256)",
                "Borrow(bytes32,address,address,address,uint256,uint256)",
                "Borrow(address,address,address,uint256,uint8,uint256,uint16)", "Borrow(address,uint256,uint256,uint256)"):
        assert k(sig) in ds.OWN_FUNDS, sig
    for sig in ("RewardPaid(address,uint256)", "RewardPaid(address,address,uint256)", "Harvest(address,uint256)",
                "Harvested(address,uint256)", "Claimed(address,uint256)", "Approval(address,address,uint256)",
                "Take(uint256,uint256,uint256,uint256,uint256,uint256,address,address)",
                "FlashLoan(address,address,address,uint256,uint8,uint256,uint16)", "FlashLoan(bytes32,address,address,uint256)",
                "Deposit(address,address,uint256,uint256)", "Withdraw(address,address,address,uint256,uint256)"):
        assert k(sig) in ds.EVENTS, sig
    assert ds.SEL_NAME == k("name()")[:10] and ds.SEL_SYMBOL == k("symbol()")[:10]


def tx(logs, frm=BOT, to=BOTC, gas=100_000, price=10**7, l1=0):
    callers = {frm, to}
    fin, fout, paid = ds.tx_flows(logs, callers)
    return dict(block=1, hash="0xh", frm=frm, to=to, kind=ds.classify(logs), gas=gas, price=price, l1=l1,
                sent=sorted(ds.sent_to(logs, callers)), n_logs=len(logs),
                **{"in": dict(fin), "out": dict(fout), "paid": dict(paid),
                   "events": {p: ds.payer_event(logs, p) for (p, _) in paid}})


def test_harvest_door():
    # vault pays the bot contract 12 USDC for calling harvest(); the bot pays nothing; gas 1e5 x 1e7 wei = 1e12 wei
    logs = [ev(VAULT, "0xc9695243a805adb74c91f28311176c65b417e842d5699893cef56d18bfa48cba"),
            transfer(USDC, VAULT, BOTC, 12_000_000)]
    r = ds.evaluate(tx(logs), PRICES, 2000.0)
    assert r and r["kind"] == "door?" and r["payer"] == VAULT and r["event"] == "Harvest", r
    assert abs(r["gross_usd"] - 12.0) < 1e-9 and abs(r["cost_usd"] - 1e12 / 1e18 * 2000) < 1e-12


def test_user_swap_dropped_and_wrap_ignored():
    # user pays 100 USDC, gets 0.0499 WETH (= $99.8): net < 0 -> not a gain
    logs = [transfer(USDC, USER, POOL, 100_000_000), transfer(WETH, POOL, USER, 49_900_000_000_000_000)]
    assert ds.evaluate(tx(logs, frm=USER, to=POOL), PRICES, 2000.0) is None
    # WETH Deposit (ETH -> WETH, no Transfer) is not an inflow
    fin, fout, _ = ds.tx_flows([ev(WETH, ds.T_WETH_DEPOSIT)], {USER})
    assert not fin and not fout


def test_native_eth_paid_in():
    # buying 10 TOK ($5) with 0.003 ETH ($6) of msg.value: the ETH is an outflow -> a loss, not a $5 door
    t = tx([transfer(TOK, POOL, BOT, 10 * 10**18)])
    t["out"][WETH] = t["out"].get(WETH, 0) + 3 * 10**15
    assert ds.evaluate(t, PRICES, 2000.0) is None


def test_issuance_and_wallet_transfer():
    usdc_base = "0x833589fcd6edb6e08f4c7c32d4f71b54bda02913"
    pr = dict(PRICES, **{usdc_base: (1.0, 6, "USDC")})
    r = ds.evaluate(tx([transfer(usdc_base, ds.ZERO, BOT, 50_000_000)]), pr, 2000.0)     # Circle mint: issuance
    assert r["kind"] == "own funds" and r["payer"] == "mint:" + usdc_base
    r = ds.evaluate(tx([transfer(USDC, VAULT, BOT, 9_000_000)], to=USDC), PRICES, 2000.0)  # BOT calls USDC.transferFrom
    assert r["kind"] == "wallet transfer"


def test_issuance_other_chains():
    # 2026-11-03: Ethereum / Arbitrum stablecoin mints are issuance too (the first scan only knew Base USDC)
    for tok in ("0xaf88d065e77c8cc2239327c5edb3a432268e5831", "0x4c9edd5852cd905f086c759e8383e09bff1e68b3"):
        pr = dict(PRICES, **{tok: (1.0, 6, "USD")})
        r = ds.evaluate(tx([transfer(tok, ds.ZERO, BOT, 7_000_000)]), pr, 2000.0)
        assert r["kind"] == "own funds", (tok, r["kind"])
    assert ds.EXPLORER["arbitrum"] == "arbiscan.io" and ds.EXPLORER["ethereum"] == "etherscan.io"


def test_unknown_dex_and_bare_payout():
    # the bot pays 5 USDC to an unknown venue and gets 0.003 WETH ($6) back: a trade, not a door
    logs = [transfer(USDC, BOTC, VAULT, 5_000_000), transfer(WETH, VAULT, BOTC, 3 * 10**15),
            ev(VAULT, "0x" + "ab" * 32)]
    assert ds.evaluate(tx(logs), PRICES, 2000.0)["kind"] == "trade (unknown DEX)"
    # one bare Transfer of $60k from a contract with no event: a custody payout
    assert ds.evaluate(tx([transfer(USDC, VAULT, BOT, 60_000 * 10**6)]), PRICES, 2000.0)["kind"] == "wallet transfer"


def test_mint_payer_and_unpriced():
    logs = [transfer(TOK, ds.ZERO, BOT, 10 * 10**18)]            # a reward token minted to the caller: $5
    r = ds.evaluate(tx(logs), PRICES, 2000.0)
    assert r["payer"] == "mint:" + TOK and abs(r["gross_usd"] - 5.0) < 1e-9
    other = "0x" + "9" * 40                                       # no DefiLlama price -> left out
    assert ds.evaluate(tx([transfer(other, VAULT, BOT, 1)]), PRICES, 2000.0) is None


def test_internal_moves_and_nft_ignored():
    # bot EOA -> its own contract: inside the caller set, not a gain; an ERC-721 Transfer (no data) is skipped
    logs = [transfer(USDC, BOT, BOTC, 5_000_000),
            {"address": TOK, "topic0": ds.T_TRANSFER, "topic1": t(VAULT), "topic2": t(BOT), "topic3": "0x01", "data": "0x"}]
    fin, fout, _ = ds.tx_flows(logs, {BOT, BOTC})
    assert not fin and not fout


def test_classify():
    assert ds.classify([ev(POOL, ds.T_MORPHO_LIQ)]) == "liquidation"
    # an LP taking its liquidity back (V3 Burn + Collect) = own funds, even with a token coming in
    assert ds.classify([ev(POOL, "0x0c396cd989a39f4459b5fa1aed6a9a8dcdbc45908acfd67e028cd568da98982c")]) == "own funds"
    import l2_arb_scan as la
    assert ds.classify([ev(POOL, la.T_V3_SWAP), ev(VAULT, la.T_V3_SWAP)]) == "DEX arb"
    assert ds.classify([ev(POOL, la.T_V3_SWAP)]) == "1-swap trade"
    assert ds.classify([ev(VAULT, "0xc9695243a805adb74c91f28311176c65b417e842d5699893cef56d18bfa48cba")]) == "door?"


def test_doors_hints():
    def row(caller, payer, g, kind="door?"):
        return dict(kind=kind, payer=payer, event="Harvest", caller=caller, gross_usd=g, net_usd=g - 0.1)
    rows = [row(BOT, VAULT, 4.0), row(BOT, VAULT, 6.0), row(USER, VAULT, 2.0)]          # 3 txs, 2 callers -> door
    rows += [row("0x" + f"{i:040x}", POOL, 1.0) for i in range(6)]                        # 6 txs, 6 callers -> users
    rows += [row(BOT, TOK, 9.0, kind="DEX arb")] * 3                                      # known kind: never a door
    # a relayer paying for many user wallets: 2 senders, 4 txs, 4 different recipients (tx.to) -> users, not a door
    relayed = [dict(row(BOT if i % 2 else USER, WETH, 2.0), to="0x" + f"{i + 7:040x}") for i in range(4)]
    rows += relayed
    d = {x["payer"]: x for x in ds.doors(rows, scale=48)}
    assert d[WETH]["hint"].startswith("users") and d[WETH]["recipients"] == 4 and d[WETH]["callers"] == 2
    assert d[VAULT]["hint"].startswith("⭐") and d[VAULT]["callers"] == 2 and d[VAULT]["gross_day"] == 12 * 48
    assert abs(d[VAULT]["top_caller_share"] - 10 / 12) < 1e-9 and d[VAULT]["median_usd"] == 4.0
    assert d[POOL]["hint"].startswith("users")
    assert not d[TOK]["hint"].startswith("⭐")


def test_merge():
    import csv
    import tempfile
    d = tempfile.mkdtemp()
    for name, rows in (("w1", [(VAULT, "door?", 100, "⭐ door candidate"), (POOL, "DEX arb", 900, "")]),
                       ("w2", [(VAULT, "door?", 300, ""), (TOK, "door?", 50, "⭐ door candidate")])):
        os.makedirs(os.path.join(d, name))
        with open(os.path.join(d, name, "doors_1.csv"), "w", newline="") as f:
            w = csv.writer(f)
            w.writerow(["kind", "payer", "gross_day", "txs", "callers", "hint"])
            for p, k, g, h in rows:
                w.writerow([k, p, g, 3, 2, h])
    L = ds.merge([os.path.join(d, "w1"), os.path.join(d, "w2")], lambda *_: None)
    assert L[2].startswith(VAULT) and " 2 " in L[2] and L[2].rstrip().endswith("· 1"), L   # in both windows, first
    assert L[3].startswith(TOK) and len(L) == 4                                              # DEX arb: not a door row


def test_abi_str():
    s = "Yearn USDC"
    b = (32).to_bytes(32, "big") + len(s).to_bytes(32, "big") + s.encode().ljust(32, b"\0")
    assert ds.abi_str(b) == s
    assert ds.abi_str(b"MKR".ljust(32, b"\0")) == "MKR"      # old bytes32 symbol
    assert ds.abi_str(b"") == ""


if __name__ == "__main__":
    for name, fn in list(globals().items()):
        if name.startswith("test_"):
            fn()
            print("ok", name)
