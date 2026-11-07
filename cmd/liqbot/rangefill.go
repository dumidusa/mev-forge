package main

// Range following (2026-11-07). Base makes a block every 200 ms (5 per second, OBSERVED: 17,880 blocks in 3,576 s;
// five blocks share each unix second). One header + one eth_getLogs per block = 10 calls/s, more than a free RPC
// allows (dRPC free at -rps 8: 59-79 % throttled, 0 blocks followed in 15 min, OBSERVED). Here ONE ranged
// eth_getLogs (whole blocks) gives the logs AND the headers of up to N blocks: each log carries blockHash and
// blockTimestamp. Steady state = ~2 calls/s (this + the 1 s head poll) whatever the block time.
//
// Safety:
//   - only the newest link is a real check (head.Parent == hash of head-1); a block with no logs, or a node that
//     does not send blockTimestamp, gets its EXACT header by number and its logs later by hash (never "empty")
//   - a lagging node can only return FEWER blocks: a missing block has no logs -> header by number -> exact
//   - any error or a hash mismatch -> the tracker falls back to the header-by-number path (the old one)

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/eth"
)

type rangeStats struct {
	Calls, Blocks, ByNumber, Split int
	NoTimestamp                    bool // the node did not send blockTimestamp on some log
	// Chunk: the range size that works with this provider, learned (0 = start at the flag). A refused range
	// halves it; every 200 good calls it tries double again, never above the flag. publicnode: 1 block
	// without an address filter (-32701, OBSERVED 2026-11-07)
	Chunk, good int
}

// getLogsRange: the eth_getLogs used by rangeHeaders (a var: tests replace it)
type getLogsRange func(ctx context.Context, from, to uint64) ([]eth.Log, error)

// rangeHeaders returns headers tip+1 .. head-1 and stores the logs of tip+1 .. head in b.ahead (by block hash),
// fetched in chunks of at most chunk blocks. byNum fetches one exact header (a block with no logs / no timestamp).
func (b *blockLogs) rangeHeaders(ctx context.Context, tip, head chain.Header, chunk int, get getLogsRange,
	byNum func(context.Context, uint64) (chain.Header, error), st *rangeStats) ([]chain.Header, error) {
	if !b.WholeBlock {
		return nil, fmt.Errorf("range mode needs whole-block logs")
	}
	if head.Number <= tip.Number+1 {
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
	from, to := tip.Number+1, head.Number
	byBlock := map[uint64][]eth.Log{}
	for a := from; a <= to; {
		z := min(a+uint64(chunk)-1, to)
		c, cancel := context.WithTimeout(ctx, 15*time.Second)
		logs, err := get(c, a, z)
		cancel()
		st.Calls++
		if err != nil {
			if z > a && ctx.Err() == nil { // too big an answer / a timeout: half the range, once per failure
				chunk = max(1, int(z-a+1)/2)
				st.Split++
				continue
			}
			return nil, err
		}
		for _, l := range logs {
			if l.Removed {
				return nil, fmt.Errorf("log of block %d marked removed (reorg)", l.BlockNumber)
			}
			if l.BlockNumber < a || l.BlockNumber > z {
				return nil, fmt.Errorf("log of block %d in an answer for %d..%d", l.BlockNumber, a, z)
			}
			byBlock[l.BlockNumber] = append(byBlock[l.BlockNumber], l)
		}
		a = z + 1
		if st.good++; st.good%200 == 0 && chunk < maxChunk {
			chunk = min(maxChunk, chunk*2)
		}
	}
	var all []string
	for _, f := range b.addrs {
		all = append(all, f()...)
	}
	if b.ahead == nil || len(b.ahead) > 4096 {
		b.ahead = map[string][]eth.Log{}
	}
	b.aheadSet = addrSet(all)
	out := make([]chain.Header, 0, to-from)
	prev := tip
	for n := from; n <= to; n++ {
		logs := byBlock[n]
		hash, ts, ok := blockOf(logs)
		if !ok {
			return nil, fmt.Errorf("block %d: logs with two different block hashes", n)
		}
		if n == to { // the head: we have its real header; keep its logs only if they are of THAT block
			if hash == head.Hash && len(logs) > 0 {
				b.ahead[hash] = sortLogs(logs)
			}
			break
		}
		var h chain.Header
		if hash == "" || ts == 0 {
			if hash != "" && ts == 0 {
				st.NoTimestamp = true
			}
			var err error
			if h, err = byNum(ctx, n); err != nil {
				return nil, err
			}
			st.ByNumber++
			if hash != "" && hash != h.Hash {
				return nil, fmt.Errorf("block %d: logs of %s, header %s", n, hash, h.Hash)
			}
			if hash != "" { // complete: this node had the block when it answered the range
				b.ahead[h.Hash] = sortLogs(logs)
			} // no logs: fetched by hash later (prefetch), never assumed empty
		} else {
			h = chain.Header{Number: n, Hash: hash, Parent: prev.Hash, Timestamp: ts, BaseFee: head.BaseFee}
			b.ahead[hash] = sortLogs(logs)
		}
		if h.Parent != prev.Hash {
			return nil, fmt.Errorf("block %d: parent %s, want %s", n, h.Parent, prev.Hash)
		}
		out = append(out, h)
		prev = h
	}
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
	sort.Slice(ls, func(i, j int) bool { return ls[i].LogIndex < ls[j].LogIndex })
	return ls
}
