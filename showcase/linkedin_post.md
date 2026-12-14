Since early October I've been building an automated DeFi liquidation bot on Base (Ethereum L2) —
from research to a live system running 24/7. It didn't make money. Here's what I built and learned.

What I built
• A Go service that tracks ~20k lending positions (Morpho, Aave) in real time
• Exact on-chain math, a simulation before every action, and a Foundry-tested Solidity contract
• Pre-signed "validity" transactions that wait inside the Base sequencer for a price trigger
• Ops: Docker on Oracle Cloud Free Tier, Discord alerts, a live dashboard, automatic failover
  across 7 RPC providers, strict secret handling (no keys in code or logs)
• Safety first: daily loss caps, a kill switch, dry-runs and mainnet-fork tests before going live

What the data taught me
• Most liquidation value on Base goes to oracle auctions and to bots with far faster infrastructure
• A strategy that's "loss-free" on testnet can still cost gas on mainnet
• My safety limits worked exactly as designed: the bot stopped itself after small losses (~$30 total)
• Measuring before building saved weeks: I tested ~20 strategy ideas with data and dropped most

Biggest takeaway: good engineering + honest metrics + hard stop rules matter more than optimism.

Stack: Go · Solidity/Foundry · Python · Docker · Linux · Oracle Cloud · Ethereum/Base

Next I'm focusing on Linux & DevOps work (and building BLFS from source).
Happy to talk infra, Linux or on-chain systems.

#DevOps #Linux #Golang #Blockchain #Ethereum #Docker #BuildInPublic

---
SHORT VERSION (for a quick post or comment):

Built a 24/7 liquidation bot on Base over 10 weeks (Oct–Dec): Go engine, Solidity flash-loan contract,
Docker on Oracle Cloud, 7-provider RPC failover, Discord alerts, hard loss caps.
Result: $0 earned, ~$30 lost — the kill switch worked exactly as designed.
Lesson: measure before you build, and set stop rules before you go live.
#BuildInPublic #DevOps #Golang
