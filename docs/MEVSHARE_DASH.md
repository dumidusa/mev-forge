# MEV-Share dashboard (track #3, Ethereum)

Read-only page served by the `mevshare-dry` process itself (dry run and `-live`). It never sends, signs or changes
anything. Code: `cmd/liqbot/mevshare_dash.go` (state + server) · `mevshare_dash.html` (the page) · tests in
`mevshare_dash_test.go`.

```text
mevshare-dry main loop ──(1 s)──► msDashState (counters only, main goroutine) ──► atomic pointer
                                                                                    │
browser ◄── /dash (HTML, embedded) · /state (JSON, every 5 s) ◄── HTTP goroutine ◄──┘
A1: container :9118 ──► -p 127.0.0.1:9118 (server's localhost only) ──► ssh -L 9119:127.0.0.1:9118 a1 ──► Mac :9119
```

## Open it

On A1 (once, after `git pull`): restart the bot so the new flags apply — `./tools/mevshare.sh stop` then `dry` or `start`.
`./tools/mevshare.sh dash` checks it is up and prints the tunnel line.

```bash
ssh -L 9119:127.0.0.1:9118 a1
```

Then open <http://localhost:9119/dash> on the Mac. M1's dashboard has a small "MEV-Share ↗" link (same host, port 9119).

## Design direction (why it looks like this)

| Choice | Why |
|---|---|
| **"Ledger instrument"**: warm graphite (dark) / warm paper (light), hairline rules, no cards, serif section titles, mono tabular figures | M1 is cool blue-black with blue/violet cards → you know which bot you look at in one glance |
| **One accent = money / win** (teal) · **one warning = risk** (orange) · everything else neutral | colour means something; checked with the dataviz CVD validator: ΔE ≥ 11.5 for deutan / protan / tritan, both themes |
| Hierarchy: money hero (92 px) → funnel (full width) → health + competition (smaller, 2 columns) → table (12 rows, "show all 50") | priority order you asked for; secondary stuff is smaller and quieter |
| Status = shape + word: ○ ok · △ warn · ■✕ bad · ● won · ◐ pending · — refused | colour-blind safe, never colour alone |

## Wireframe (desktop; phone stacks the same blocks, funnel rows become 3 lines)

```text
┌ ▯■ MEV·SHARE  backrun bot · Ethereum  [● LIVE · SENDING]   block 26,312,480 · base 0.124 gwei · updated 2 s ago  M1 ↗  ◐ ┐
├ △ banner — only when a human must act: KILLED · kill file SET · no hint 2 min · balance < floor · replay drift ──────────┤
│ WETH KEPT · ALL TIME  OBSERVED                         TODAY UTC          WON                                              │
│ 0.0173 WETH          (the one loud number)             0.0061 WETH        4  of 61 sent · 6.6 %                            │
│ ≈ $29.37 ESTIMATED · after bids … · gas …              ─────────────────────────────────────                               │
│                                                        LAST WIN  23 min ago · USDC/WETH · +0.0040 · block · tx ↗          │
├ Where the hints go                                                                                    counts OBSERVED ─────┤
│ hints       318,440  ██████████████████████████                                                                           │
│ swap hints  121,907  ████████████████████████        −62 %   not a swap 196,533                                           │
│ our pools     9,842  ███████████████████             −92 %   amounts hidden 63,118 · other DEX 31,402 · not watched 17,545 │
│ gap found       938  ██████████████                  −90 %   no gap ≥ $0.50 8,904                                          │
│ would send      214  ███████████                     −77 %   NET < $0.10 after gas + bid 724                               │
│ sent             61  ████████                        −71 %   not a WETH pair 97 · size above cap 31 · unverified 19        │
│ won               4  ███ (teal)                      −93 %   [LARGEST DROP] not included 56 · relay error 1               │
├ Health & safety (quiet)                 │ Competition                                                                    │
│ ○ Bot           running · sending      │ Rivals backran 131 of 163 landed hints we wanted (80 %)                        │
│ ○ Kill file     not set                │ 1 0x1f2f10d1…f387  ▬▬▬ 40 %   … top 5 + others                                 │
│ ○ Last hint     0.6 s ago (>30 s △)    │ OUR BID VS PREDICTED PROFIT (log–log scatter, 90 % rule line)                  │
│ ○ Gas today     0.0011 / 0.0060 ▬▬──   │   ● won  ○ not included  · pending  △ error                                     │
│ ○ Bot balance   0.0081 ETH ▬▬▬▬|──     │                                                                                │
│ ○ Relay · Decision p50/p90 · Feed      │                                                                                │
├ Recent bundles                                                                             [All] [Sent only] ─────────────┤
│ TIME      PAIR        SIZE   PRED. NET   BID     STATUS                                   TX                               │
│ 16:08:17  DAI/WETH    $757   $0.94       $8.45   ● won                                    0x0000…6493 ↗   (teal row)        │
│ 16:14:54  wstETH/WETH $291   $0.17       $1.57   ○ not included · rival 0x1f2f…f387 backran it                             │
└ LABELS legend · "read-only, no external files, no keys, no URLs" ─────────────────────────────────────────────────────────┘
```

## What each number is

| Block | Source | Label |
|---|---|---|
| WETH kept (since this process started; a restart resets it — the CSV in results/75 keeps every row) / today / won / last win | our contract's `Backrun` event in the landed receipt (falls back to the prediction if no event) | OBSERVED; $ = ESTIMATED (ETH price from our pools) |
| funnel counts | the bot's own counters (`stats`, `live.sent/won`) | OBSERVED |
| funnel "why" | hints → swap: not a swap · → our pools: amounts hidden / other DEX / pool not watched · → gap: no gap ≥ `-min-usd` · → would send: NET < `-min-net` · → sent: guard refusals (grouped) · → won: not included / waiting / relay error / reverted | OBSERVED |
| rivals | for every WOULD SEND hint whose user tx landed: the next tx touched the pair → its `to` | OBSERVED |
| bid vs profit | predicted GROSS (EXACT on the clone, $ ESTIMATED) vs the bid we offered (`-bid-share`, ASSUMED) | ESTIMATED |
| gas today / bot balance / kill file / relay errors | `mevshare.Guard.Status()` (the same guard that blocks sends) | OBSERVED |
| decision time | hint received → decided, last 4,096 hints on known pools | OBSERVED |

Status of a row: `would send` (dry run) · `refused` (+ grouped reason) · `pending` (sent, its last block not passed) ·
`won` · `not included` (+ "rival 0x… backran it" when we saw it) · `relay error` · `reverted` (must stay 0).

## Safety

- GET only (POST → 405). Headers: `Content-Security-Policy: default-src 'none'` (only inline style/script + `/state`),
  `no-store`, `no-referrer`, `frame-ancestors 'none'`. No CDN, font or tracker; Etherscan links open only on click.
- `/state` carries no URL, key, password, webhook or file path. Relay error text is never shown (it can hold the relay
  URL). Test: `TestMsDashNoSecrets` sets every secret-looking setting and checks both `/state` and `/dash`.
- The snapshot is built on the main loop once a second from counters (+ a sort of ≤ 4,096 decision times): the hint
  path never waits on the page. A failed listen prints `dash: not served` and the bot keeps running.
- Docker: listen `0.0.0.0:9118` inside the container, published as `127.0.0.1:9118` on the host → not on the internet.

## Screenshots for design work

```bash
MSDASH_FIXTURES=/tmp/fx go test ./cmd/liqbot -run MsDashFixtures   # FAKE states: live-rich, live-empty, live-risk, dry-rich, dry-empty, starting
```
