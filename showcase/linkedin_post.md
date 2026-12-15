I spent 10 weeks building a 24/7 crypto liquidation bot.
It sent 61 transactions, won 0, and lost $29.67 — best engineering course I've ever taken.

Since early October I built an automated liquidation bot on Base (an Ethereum L2):
research → code → live on mainnet → a dashboard to watch it.

🛠️ What I built
→ Go engine tracking ~77,000 borrowers in 4,500+ lending markets (Morpho, Aave)
→ Keeps up with Base's 5 blocks/second, ~0.3 s behind the chain head
→ Solidity contract (Foundry-tested) with flash loans, so no trading capital needed
→ Pre-signed txs that wait inside the Base sequencer for a price trigger
→ Live dashboard built from scratch: block stream, races, money, health
→ Safety: daily loss caps, kill switch, dry runs, mainnet-fork tests

🌐 The RPC layer (the real DevOps problem)
Free RPC plans can't feed a bot at 5 blocks/s: Alchemy's monthly free quota ran out in 3.5 days.
So I built a pool:
→ 9 providers (Alchemy, Chainstack, dRPC, QuickNode, Ankr…), round-robin, 3 req/s each
→ Urgent calls (prices, quotes) jump the queue ahead of bulk scans
→ 429 → endpoint benched briefly · quota gone (402/403) → benched 30 min, tried last
→ Optional hedged reads: no answer in 300 ms → ask a 2nd provider, first answer wins (never for sends)
→ Daily budget per provider: over budget, it leaves the fast lane by itself
→ One ranged eth_getLogs per 20 blocks instead of 10 calls every second
→ API keys live in URLs, so URLs are stripped from every error, log and dashboard
Result: 20–24 ms answers, 0 throttled calls in the run on the screenshots.

📊 What the data showed
→ ~83% of liquidation value on Base goes through oracle auctions, not speed races
→ 61 txs: 58 lost the race and cost $0 (by design), 3 reverted and cost gas
→ ~20 strategy ideas tested on real on-chain data; most dropped before building
→ At −$29.67 the bot crossed my −$25 stop line, and the kill switch keeps it off

💡 Lessons
1. Measure before you build.
2. Write stop rules before going live.
3. A clear "no" backed by data is a real result.

Stack: Go · Solidity · Foundry · Python · Docker · Linux · Oracle Cloud

Next: Linux & DevOps work (building Linux From Scratch / BLFS right now).
Open to freelance Linux, Docker and infrastructure projects. DMs open.

Write-up in the comments 👇

#DevOps #Golang #Ethereum #Docker #BuildInPublic
