1/
I spent 10 weeks (Oct–Dec) building a DeFi liquidation bot on @base — research to live, 24/7.
It made $0 and lost ~$30.
Here's what I built and what the data taught me 🧵

2/
The idea: lending protocols (Morpho, Aave) let anyone liquidate unhealthy loans for a bonus.
My bot tracked ~20k positions in real time and tried to be first.

3/
Stack:
• Go core engine (exact 256-bit math)
• Solidity + Foundry flash-loan contract (no trading capital)
• Python for ~20 data studies
• Docker on Oracle Cloud Free Tier, Discord alerts, live dashboard

4/
Coolest part: "validity transactions" — I pre-sign a liquidation and park it in the Base
sequencer. It only executes when the on-chain price trigger is hit.

5/
What the data said:
• ~83% of liquidation value on Base goes to oracle (OEV) auctions
• the rest is a speed race against co-located bots
• free RPC endpoints can't win that race

6/
The painful lesson: a path I proved "loss-free" on testnet still reverted on mainnet.
Testnet ≠ mainnet.

7/
What saved me: hard rules set BEFORE going live —
daily loss cap, automatic kill switch, total stop line.
The bot stopped itself exactly as designed.

8/
Takeaways:
• measure before you build (most ideas died in a 1-day study)
• honest metrics > optimism
• stop rules protect you from yourself

Full write-up + architecture: <link to your showcase repo / blog>
#BuildInPublic #DevOps #Golang
