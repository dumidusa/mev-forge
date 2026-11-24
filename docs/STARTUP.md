# STARTUP — verified signing machine (talk 2026-11-24)

Goal (Dumidu): own company, no 9–5. Long game, never give up.
Status: 💡 idea only. No code before the Dec 11 checkpoint (CLAUDE.md RULE: finish open proofs first).

## 1. Problem

```text
ON-CHAIN = trustless ✅      OFF-CHAIN = "trust me" ❌
consensus, signatures,       node binary · RPC answers · web frontend JS ·
state root                   npm packages · hardware wallet shows only a hash
```

Big losses came from the off-chain layer, not the chain (OBSERVED, public reports):
Ledger Connect Kit 2023 (npm) · Bybit ~$1.5B Feb 2025 (Safe frontend JS swapped, signers blind-signed) ·
npm chalk/debug Sep 2025 (address swap).

## 2. Product

```text
raw tx ──► reproducible minimal Linux (LFS)  ──► light client: verify header
                                             ──► state proofs (eth_getProof) vs state root
                                             ──► revm local simulation (Rust)
                                             ──► human-readable diff: "DELEGATECALL, replaces wallet logic"
                                             ──► signer signs or refuses
```

| Version | What | Proof it works |
|---|---|---|
| v0 | Rust CLI: Safe tx → verified state → revm sim → diff | flags the real Bybit tx |
| v1 | runs inside a reproducible OS image (same hash for everyone) | 2 people rebuild → same hash |
| v2 | air-gapped (QR in/out) + post-quantum keys | — |
| v3 | quantum rescue: STARK proof "I know the seed behind this address" | research |
| v4 | verifier network: N independent nodes check each tx, stake, slashed if wrong (section 6) | only after stage 2 revenue |

Edge: verified OS + verified state + local simulation in ONE tool. Others do one part
(hardware wallets: no decode of complex txs · ERC-7730: trusts metadata · Blockaid: trusts their cloud).

## 3. Go to market

```text
PROOF (Bybit replay video + "hall of replays")  →  DEVELOPERS (open source, cargo install)
→  COMMUNITY (SEAL, ethresear.ch, Safe forum, HN, r/rust, Devcon talk)  →  COMPANIES (free 2-week pilot)
```

First users: Safe multisig signers at DAOs and funds (one group, not "everyone").
Companies decide via the security team. They need: open code · audit · other users · reproducible build.

## 4. Money (ESTIMATED / ASSUMED ranges)

| Stage | Model | Size |
|---|---|---|
| 1 tool | grants (EF ESP, Safe, Optimism RetroPGF, Gitcoin, OpenSats) | ~$10–100k per grant |
| 2 product | ready device / OS image (Trezor model) · team version (policies, approvals, audit log) | ~$500–5k / org / month |
| 3 infrastructure | every institutional tx passes our policy + signing → per-tx / support contracts | ~$20–200k / contract / year |
| 4 platform | custody, AI-agent wallets, company treasury | $1M/day level = ~1,000 orgs × $30k/month or 0.01% of ~$10B/day |

License: core CLI + OS = Apache-2.0 (trust, spread) · team server = paid (open core).
Real example of stage 1 → 4: Fireblocks (valued ~$8B in 2022, OBSERVED).

## 5. Checkpoints (continue only if the signal is real)

| When | Do | Signal to go on |
|---|---|---|
| after Dec 11 | v0 CLI, Bybit replay | it flags Bybit correctly |
| +2 months | write-up + video, 5 more replays, DM 20 signers | 100+ stars, 3 real users |
| +6 months | 2 grant applications | 1 grant |
| +6–12 months | find a co-founder (business/sales side) | 2–3 orgs say "we'll pay" |
| then | decide: leave the job, raise a seed ($1–3M) | revenue growing every month |

Bridge: keep the job (or MEV income) until the "we'll pay" signal. Quitting before that = the most common startup death.

## 6. v4 verifier network + token rule (talk 2026-11-24)

```text
tx to sign ──► N independent verifier nodes (different operators, OS builds, client code)
               each: light client + revm sim → signed verdict
               ──► k-of-N agree → signer gets a proven verdict (no single machine trusted, not even ours)
               ──► node signed a wrong verdict → loses its stake (slashed)
```

Why diversity: one poisoned build (xz 2024) or one swapped frontend (Bybit 2025) fools every copy of the same software.
Network runs as a contract on existing chains → NO own blockchain.

Token ONLY if all 4 are true:
1. the product works and earns WITHOUT a token first
2. a network exists that cannot run without incentives (the verifier network)
3. a lawyer says the structure is legal where we operate (US Howey / EU MiCA, rules still moving)
4. enterprise customers keep a no-token option (many cannot hold tokens)

Comparable: Chainlink (token needed for node pay + stake) ✅ · Fireblocks, Ledger, Trezor, Flashbots: no token ✅

## 7. Mistakes to avoid

token first · closed source · months of silent building · "for everyone" · a false "safe" verdict (say clearly what is NOT checked)
