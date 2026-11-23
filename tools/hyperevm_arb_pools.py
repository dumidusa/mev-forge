#!/usr/bin/env python3
"""
Idea F step 1 input: the HyperEVM pool list for `liqbot hyper-arb` (dry run), from the study's cache on disk.

  results/72-hyperevm-arb/_cache/pools.json (token0/1 + factory() of every pool that swapped, OBSERVED)
  + logs_*.json.gz (swap counts per pool in the study window)
  -> pairs with >= 2 pools on venues internal/clmm simulates EXACTLY:
       Uniswap V3 forks (slot0 / liquidity / fee / tickSpacing / tickBitmap / ticks, Swap topic 0xc42079f9)
       Uniswap V2 forks (getReserves, Sync(uint112,uint112), fee fixed in code)
  -> config/hyperevm_arb.json  (the bot re-verifies every pool on-chain at start: factory() + the factory lookup)

Venues NOT included (internal/clmm cannot simulate them exactly yet): Algebra (Nest, 0x5f95..: globalState + dynamic
fee), PancakeSwap-V3-style 0x2566.. (another Swap topic), V4-style / custom PMMs (no factory()).
Factory addresses + names: results/72 report (VERIFIED: the factory's own lookup returned the pool, OBSERVED
2026-11-23; names = on-chain name() of the venue's position NFT / LP token; "CL 0x07e6" / "V3 0x2dc0" have no name()).
Offline, no network. Run: python3 tools/hyperevm_arb_pools.py [--min-swaps 5] [--pairs 30]
"""
import argparse
import collections
import datetime as dt
import glob
import gzip
import json
import os

CACHE = "results/72-hyperevm-arb/_cache"
T_V3_SWAP = "0xc42079f94a6350d7e6235f29174924f928cc2ac818eb64fed8004e115fbcca67"
T_V2_SWAP = "0xd78ad95fa46c994b6551d0da85fc275fe613ce37657fb8d5e3d130840159d822"
# factory -> (name, kind, lookup that VERIFIED it in results/72, v2 fee bps)
VENUES = {
    "0xff7b3e8c00e57ea31477c32a5b52a58eea47b072": ("PRJX V3", "v3", "getPool(fee)", None),
    "0xb1c0fa0b789320044a6f623cfe5ebda9562602e3": ("HyperSwap V3", "v3", "getPool(fee)", None),
    "0xd883a0b7889475d362cea8fdf588266a3da554a1": ("UltraSolid CL", "v3", "getPool(fee)", None),
    "0x2dc0ec0f0db8baf250ecccf268d7dfbf59346e5e": ("V3 0x2dc0", "v3", "getPool(fee)", None),
    "0x07e60782535752be279929e2dffdd136db2e6b45": ("CL 0x07e6", "v3", "getPool(tickSpacing)", None),
    "0x32b9da73215255d50d84feb51540b75acc1324c2": ("Hybra CL", "v3", "getPool(tickSpacing)", None),
    # Uniswap V2 fork: 30 bps is the UniswapV2Pair code (ASSUMED until the bot's V2 fee check on real swaps says exact)
    "0x724412c00059bf7d6ee7d4a1d0d5cd4de3ea1c48": ("HyperSwap V2", "v2", "getPair", 30),
}


def swap_counts(cache):
    n = collections.Counter()
    for f in glob.glob(os.path.join(cache, "logs_*.json.gz")):
        with gzip.open(f, "rt") as fh:
            for lg in json.load(fh):
                if lg["topic0"] in (T_V3_SWAP, T_V2_SWAP):
                    n[lg["address"]] += 1
    return n


def select(pools, counts, min_swaps, max_pairs):
    """-> [(pair (t0, t1), [pool dicts])] pairs with >= 2 kept pools, busiest first"""
    by_pair = collections.defaultdict(list)
    for a, i in pools.items():
        v = VENUES.get(i.get("factory") or "")
        if not v or not i.get("t0") or not i.get("t1") or counts.get(a, 0) < min_swaps:
            continue
        if VENUES[i["factory"]][1] == "v3" and i.get("fee") is None:
            continue
        name, kind, how, fee = v
        by_pair[tuple(sorted([i["t0"], i["t1"]]))].append(dict(
            address=a, venue=name, kind=kind, factory=i["factory"], token0=i["t0"], token1=i["t1"],
            fee=i.get("fee") if kind == "v3" else None, tick_spacing=i.get("ts") if kind == "v3" else None,
            v2_fee_bps=fee, verified_by=how, swaps=counts.get(a, 0)))
    ranked = sorted(((sum(p["swaps"] for p in ps), k, ps) for k, ps in by_pair.items() if len(ps) >= 2), reverse=True)
    return [(k, sorted(ps, key=lambda p: -p["swaps"])) for _, k, ps in ranked[:max_pairs]]


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--cache", default=CACHE)
    ap.add_argument("--min-swaps", type=int, default=5, help="drop pools with fewer swaps in the study window")
    ap.add_argument("--pairs", type=int, default=30)
    ap.add_argument("--out", default="config/hyperevm_arb.json")
    a = ap.parse_args()
    with open(os.path.join(a.cache, "pools.json")) as f:
        pools = json.load(f)
    counts = swap_counts(a.cache)
    sel = select(pools, counts, a.min_swaps, a.pairs)
    out = {
        "chain": "hyperevm",
        "generated": dt.datetime.now(dt.timezone.utc).strftime("%Y-%m-%d %H:%M UTC"),
        "source": "tools/hyperevm_arb_pools.py from results/72-hyperevm-arb (1-day study cache)",
        "notes": ["every pool is re-verified on-chain by liqbot hyper-arb at start: factory() == the venue AND the "
                  "factory's lookup of (token0, token1, fee | tickSpacing) returns the pool; mismatches are skipped",
                  "Morpho Blue (flash, fee 0) = config/hyperevm.json morpho_blue; sizes are capped by its balance"],
        "venues": {f: dict(name=n, kind=k, verified_by=h, v2_fee_bps=fee) for f, (n, k, h, fee) in VENUES.items()},
        "pools": [p for _, ps in sel for p in ps],
    }
    with open(a.out, "w") as f:
        json.dump(out, f, indent=1)
        f.write("\n")
    print(f"{len(sel)} pairs · {len(out['pools'])} pools -> {a.out}")
    for (t0, t1), ps in sel[:10]:
        print(f"  {t0[:8]}/{t1[:8]}  {len(ps)} pools  {sum(p['swaps'] for p in ps):,} swaps")


if __name__ == "__main__":
    main()
