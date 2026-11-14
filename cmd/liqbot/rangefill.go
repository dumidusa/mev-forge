package main

// Range following (2026-11-07). Base makes a block every 200 ms (5 per second, OBSERVED: 17,880 blocks in 3,576 s;
// five blocks share each unix second). One header + one eth_getLogs per block = 10 calls/s, more than a free RPC
// allows (dRPC free at -rps 8: 59-79 % throttled, 0 blocks followed in 15 min, OBSERVED). Here ONE ranged
// eth_getLogs with our addresses gives the logs AND what we need of the headers (blockHash + blockTimestamp of
// each log) for up to N blocks. Steady state = ~2 calls/s (this + the 1 s head poll) whatever the block time.
//
// Which shapes work (tools/rpc_limits.py, OBSERVED 2026-11-07): dRPC free 1,100 addresses x 100 blocks in 0.14 s
// (10 KB), 1,000 blocks = HTTP 400; whole blocks x 20 = 1.95 MB. publicnode: <= 10 addresses -> not usable here.
//
// Blocks with none of OUR logs: a node answers for a contiguous chain, so a block BEFORE the newest block that has
// a log IN THE SAME ANSWER was there too (empty for us = really empty). Blocks AFTER it may simply not be on that
// node yet (dRPC balances between nodes): they are left for the next poll. USDC + WETH are added as beacons: they
// log in 995 of 1,000 Base blocks (OBSERVED), so the newest covered block is almost always the head.
// AUDIT A5-1 (2026-11-11): that proof holds per ANSWER only. A catch-up of several calls can get an earlier call
// from a node that is behind and a later one from a node at the head; the later logs prove nothing about the
// earlier call's blocks. So the blocks after an answer's newest log are asked AGAIN with the next call, and a
// call that comes back with nothing at all stops the round (the same answer in a later round is believed).
//
// Safety: block hashes come from the logs; the link to the polled head is checked (head.Parent); a block without
// our logs in the middle gets a placeholder (its state does not change), head-1 gets head.Parent (real). A hash
// that disagrees with the head = a reorg -> the caller retries, then restarts (state rebuilt from scratch).
// AUDIT A5-2: logs carry no parent hash, so the link from OUR tip to the first new block was never checked
// (only the top two blocks were). Each round now starts AT the tip block: its logs must still carry our hash.

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/eth"
)

// beacons log in almost every Base block (USDC 978/1,000, + WETH 995/1,000 blocks, OBSERVED 2026-11-07)
var rangeBeacons = map[uint64][]string{
	8453: {"0x833589fcd6edb6e08f4c7c32d4f71b54bda02913", "0x4200000000000000000000000000000000000006"},
}

var errRangeReorg = errors.New("range: block hash differs from the head's chain (reorg?)")

type rangeStats struct {
	Calls, Blocks, Empty, Deferred, Split, Reorgs, Fails, Lagging, Retried, Fallback int
	NoTimestamp                                                                      bool // the node did not send blockTimestamp on some log
	// Chunk: the range size that works with this provider, learned (0 = start at the flag). A refused range
	// halves it; every 20 good calls it tries double again, never above the flag.
	Chunk, good int
	// A5-1: Reasked = calls whose newest blocks had no log and were asked again with the next call;
	// Unproven = calls (not the last of a round) that came back with nothing: their blocks waited for the next poll
	Reasked, Unproven  int
	emptyFrom, emptyTo uint64 // blocks one such call already covered: a later round's same answer is believed
}

// getLogsRange: one ranged eth_getLogs with an address list (a var: tests replace it)
type getLogsRange func(ctx context.Context, from, to uint64, addrs []string) ([]eth.Log, error)

// placeholder hash of a block that has none of our logs (never sent to an RPC: its logs are stored as empty)
func placeholderHash(n uint64) string { return fmt.Sprintf("0x%064x", n) }

// notYet: the node that answered does not have the newest blocks yet (2026-11-08 Oracle, dRPC: "rpc error -32000:
// unsupported block number" every few polls, OBSERVED). Not a failure: ask for fewer blocks.
func notYet(err error) bool {
	s := strings.ToLower(err.Error())
	for _, k := range []string{"unsupported block number", "block not found", "header not found", "unknown block",
		"after last accepted", "block range extends beyond", "beyond current head"} {
		if strings.Contains(s, k) {
			return true
		}
	}
	return false
}

// tooBig: the provider refused the RANGE (dRPC: HTTP 400 at 1,000 blocks; others: "range", "more than N results").
// Only this halves the range: run 6 (2026-11-07) halved on 429s / timeouts too and fell to 1 block per call,
// slower than Base makes blocks (4,330 of ~7,400 blocks followed in 15 min, OBSERVED).
func tooBig(err error) bool {
	s := strings.ToLower(err.Error())
	if strings.Contains(s, "429") || strings.Contains(s, "rate limit") || strings.Contains(s, "too many requests") ||
		strings.Contains(s, "deadline") || strings.Contains(s, "timeout") {
		return false
	}
	// A5-3: a throttle worded as a JSON-RPC error (mainnet.base.org -32011 "request limit reached"; the eth
	// client's own "still rate-limited after 0 waits"; Alchemy "exceeded its compute units") has "limit" /
	// "exceed" in it: the same keys as eth.IsThrottle, never a refused range
	if eth.IsThrottle(err) {
		return false
	}
	// census 2026-11-14: "block range extends beyond current head block: requested N, head N" has "range" in it,
	// but the node is only a few blocks BEHIND (notYet). Halving (11 -> 5, 9 -> 4, 12 -> 6 per call) made every
	// poll cost 2-3 calls for the next 20 answers; the lagging-node path asks without the newest blocks instead
	if notYet(err) {
		return false
	}
	for _, k := range []string{"rate-limited", "request limit reached", "compute units", "capacity", "throughput"} {
		if strings.Contains(s, k) {
			return false
		}
	}
	for _, k := range []string{"400", "range", "exceed", "too large", "too big", "more than", "results", "limit"} {
		if strings.Contains(s, k) {
			return true
		}
	}
	return false
}

// rangeFollow returns the headers tip+1 .. up to head (fewer when the newest blocks are not covered yet) and
// stores each one's logs (ours + beacons) in b.ahead. Logs with no blockTimestamp -> an error (the caller
// switches range mode off: guessing a timestamp is never allowed; Morpho interest depends on it).
func (b *blockLogs) rangeFollow(ctx context.Context, tip, head chain.Header, chunk int, beacons []string, get getLogsRange,
	st *rangeStats) ([]chain.Header, error) {
	if head.Number <= tip.Number || tip.Hash == "" {
		return nil, nil
	}
	if chunk < 1 {
		chunk = 1
	}
	maxChunk := chunk
	if st.Chunk > 0 && st.Chunk < chunk {
		chunk = st.Chunk
	}
	defer func() { st.Chunk = chunk }()
	var addrs []string
	for _, f := range b.addrs {
		addrs = append(addrs, f()...)
	}
	set := addrSet(addrs)
	q := append([]string{}, addrs...)
	for _, a := range beacons {
		if !set[a] {
			q = append(q, a)
		}
	}

	from, to := tip.Number+1, head.Number
	byBlock := map[uint64][]eth.Log{}
	lag, retried := 0, false
	a := tip.Number // A5-2: the tip block again: a reorg of OUR tip shows as another hash on its logs
	if chunk == 1 {
		a = from // a provider that takes 1 block per call: no call to spare for the check
	}
	for a <= to {
		z := min(a+uint64(chunk)-1, to)
		// run 7 (2026-11-07): some 100-block calls hung until 15 s and held up the loop (22 blocks over 1 s);
		// a live poll asks for ~5 blocks, so it gets 4 s; a failed call is retried at the next poll anyway
		wait := 15 * time.Second
		if z-a < 20 {
			wait = 4 * time.Second
		}
		c, cancel := context.WithTimeout(ctx, wait)
		logs, err := get(c, a, z, q)
		cancel()
		st.Calls++
		if err != nil {
			if z > a && ctx.Err() == nil && tooBig(err) { // the range was refused: half it
				chunk = max(1, int(z-a+1)/2)
				st.Split++
				if st.Split <= 5 && b.logf != nil {
					b.logf("range: %d blocks refused (%v): now %d per call", z-a+1, err, chunk)
				}
				continue
			}
			if notYet(err) && z > a && ctx.Err() == nil && lag < 3 { // a node a few blocks behind (dRPC balances)
				lag++
				st.Lagging++
				to = z - min(z-a, 2) // ask again without the newest blocks: they come with the next poll
				continue
			}
			if !retried && ctx.Err() == nil { // one more try at once: a slow / throttled dRPC node, likely another one now
				retried = true
				st.Retried++
				continue
			}
			if st.Fails++; st.Fails <= 5 && b.logf != nil {
				b.logf("range: call %d..%d failed (%v): the rest at the next poll", a, z, err)
			}
			if a > from { // keep what we have: the rest comes with the next poll
				to = a - 1
				break
			}
			return nil, err
		}
		newest, any := uint64(0), false // newest block THIS answer has a log of = what this node proves it had
		for _, l := range logs {
			if l.Removed {
				st.Reorgs++
				return nil, fmt.Errorf("%w: log of block %d marked removed", errRangeReorg, l.BlockNumber)
			}
			if l.BlockNumber < a || l.BlockNumber > z {
				return nil, fmt.Errorf("range: log of block %d in an answer for %d..%d", l.BlockNumber, a, z)
			}
			if any = true; l.BlockNumber > newest {
				newest = l.BlockNumber
			}
			if l.BlockNumber == tip.Number { // A5-2: only compared, its logs were applied with the tip
				if l.BlockHash != tip.Hash {
					st.Reorgs++
					return nil, fmt.Errorf("%w: our tip %d is %s, the chain has %s there", errRangeReorg, tip.Number, tip.Hash, l.BlockHash)
				}
				continue
			}
			byBlock[l.BlockNumber] = append(byBlock[l.BlockNumber], l)
		}
		if st.good++; st.good%20 == 0 && chunk < maxChunk {
			chunk = min(maxChunk, chunk*2)
		}
		// A5-1: what does this ONE answer prove? Only the blocks up to its newest log.
		switch {
		case z == to || (any && newest == z): // the last call (its newest blocks wait for the next poll), or all proven
			a = z + 1
		case any: // newest+1 .. z: this node may not have them yet -> asked again, together with the next blocks
			a = newest + 1
			st.Reasked++
		case st.emptyFrom <= a && z <= st.emptyTo: // nothing, and an earlier round's answer said the same for these
			a = z + 1 // blocks: believed (else a quiet stretch, or 1 block per call, would never be passed)
		default: // nothing at all: no proof that the node had a..z. Keep what is proven, the rest at the next poll
			if st.emptyFrom <= a && a <= st.emptyTo+1 {
				st.emptyTo = max(st.emptyTo, z)
			} else {
				st.emptyFrom, st.emptyTo = a, z
			}
			st.Unproven++
			to = max(a, from) - 1 // (a = the tip itself when even its own logs did not come back)
		}
	}
	last := uint64(0) // newest block this answer proves the node had
	for n := to; n >= from; n-- {
		if len(byBlock[n]) > 0 {
			last = n
			break
		}
	}
	if last == 0 {
		st.Deferred += int(to - from + 1)
		return nil, nil
	}
	st.Deferred += int(head.Number - last)
	if b.ahead == nil || len(b.ahead) > 50_000 {
		b.ahead = map[string][]eth.Log{}
	}
	out := make([]chain.Header, 0, last-from+1)
	prev := tip
	for n := from; n <= last; n++ {
		logs := byBlock[n]
		hash, ts, ok := blockOf(logs)
		if !ok {
			return nil, fmt.Errorf("range: block %d: logs with two different block hashes", n)
		}
		if hash != "" && ts == 0 {
			st.NoTimestamp = true
			return nil, fmt.Errorf("range: the node sends no blockTimestamp with its logs")
		}
		var h chain.Header
		switch {
		case n == head.Number:
			if hash != head.Hash {
				st.Reorgs++
				return nil, fmt.Errorf("%w: block %d logs %s, head %s", errRangeReorg, n, hash, head.Hash)
			}
			h = head
		case hash == "": // none of our logs, and a later block is covered: really empty for us
			st.Empty++
			h = chain.Header{Number: n, Hash: placeholderHash(n), Timestamp: prev.Timestamp, BaseFee: head.BaseFee}
			if n == head.Number-1 {
				h.Hash = head.Parent // the real hash of head-1
			}
		default:
			h = chain.Header{Number: n, Hash: hash, Timestamp: ts, BaseFee: head.BaseFee}
		}
		if n == head.Number-1 && h.Hash != head.Parent {
			st.Reorgs++
			return nil, fmt.Errorf("%w: block %d is %s, head's parent %s", errRangeReorg, n, h.Hash, head.Parent)
		}
		if n != head.Number {
			h.Parent = prev.Hash
		} else if h.Parent != prev.Hash {
			st.Reorgs++
			return nil, fmt.Errorf("%w: head parent %s, ours %s", errRangeReorg, h.Parent, prev.Hash)
		}
		h.SeenAt = head.SeenAt
		b.ahead[h.Hash] = sortLogs(logs)
		out = append(out, h)
		prev = h
	}
	b.aheadSet = addrSet(q)
	st.Blocks += len(out)
	return out, nil
}

// blockOf: the block hash and timestamp the logs of one block agree on ("" / 0 = none or not sent)
func blockOf(logs []eth.Log) (hash string, ts uint64, ok bool) {
	for i, l := range logs {
		if i == 0 {
			hash, ts = l.BlockHash, l.BlockTimestamp
			continue
		}
		if l.BlockHash != hash {
			return "", 0, false
		}
		if l.BlockTimestamp != ts {
			ts = 0
		}
	}
	return hash, ts, true
}

func sortLogs(ls []eth.Log) []eth.Log {
	if ls == nil {
		return []eth.Log{}
	}
	sort.Slice(ls, func(i, j int) bool { return ls[i].LogIndex < ls[j].LogIndex })
	return ls
}

// isArchive: the provider refuses OLD data on this plan (Chainstack free: "Archive, Debug and Trace requests are
// not available on your current plan" for logs older than ~128 blocks = ~25 s of Base, OBSERVED 2026-11-08).
func isArchive(err error) bool {
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "archive") || strings.Contains(s, "missing trie node") || strings.Contains(s, "pruned")
}

// splitGetter: a range within maxAge blocks of the head goes to `primary` (whole blocks when whole: no address
// list, for providers with an address cap); an older range (catch-up after loading or a stall), or one that
// primary refuses as archive, goes to `fallback` with the address list. head() = the newest polled head.
// rangeThrottled: a rate limit from the range provider, typed (eth.IsThrottle) or as the client's text
// ("still rate-limited after 0 waits ...: http 429", E5 2026-11-10)
func rangeThrottled(err error) bool {
	if eth.IsThrottle(err) {
		return true
	}
	m := strings.ToLower(err.Error())
	return strings.Contains(m, "429") || strings.Contains(m, "rate-limited") || strings.Contains(m, "rate limit")
}

func splitGetter(primary, fallback getLogsRange, whole bool, head func() uint64, maxAge uint64, st *rangeStats) getLogsRange {
	return func(ctx context.Context, from, to uint64, addrs []string) ([]eth.Log, error) {
		if h := head(); h > from+maxAge {
			st.Fallback++
			return fallback(ctx, from, to, addrs)
		}
		send := addrs
		if whole {
			send = nil
		}
		logs, err := primary(ctx, from, to, send)
		// an archive refusal OR a rate limit (2026-11-10 E5: 21 min of 429s on the range provider, 0 blocks
		// applied, the loop only retried at the next poll): ask the other provider for this range now
		if err != nil && (isArchive(err) || rangeThrottled(err)) {
			st.Fallback++
			return fallback(ctx, from, to, addrs)
		}
		return logs, err
	}
}
