package morphosync

import (
	"bytes"
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/dumidu/mev-sim/internal/protocols/morpho"
	"github.com/dumidu/mev-sim/internal/snapcache"
	"github.com/holiman/uint256"
)

// Position cache (2026-11-11). The full snapshot reads every (market, owner) pair that ever supplied
// collateral (5m45s at 2 requests/s on Base, OBSERVED). A restart only needs the pairs that changed:
//
//	cache @ block S   every non-empty position
//	logs (S, T]       Borrow / Repay / SupplyCollateral / WithdrawCollateral / Liquidate -> their positions
//	read @ T          EVERY market's totals (as the snapshot does) + only the touched positions
//	proof @ T         1. every market: sum of our borrowShares == totalBorrowShares (Morpho.sol moves both
//	                     together in borrow / repay / liquidate, bad debt included): no debt anywhere
//	                     changed without us
//	                  2. a sample of the positions we did NOT re-read == chain (collateral is not in a sum)
//	any doubt         snapcache.ErrStale / ErrMismatch -> Restore runs the full snapshot
//
// Markets are never cached: params come from the CreateMarket logs of the discovery list, totals from the chain.

const CacheVersion = 1

type CachePos struct {
	User         string `json:"u"`
	BorrowShares string `json:"b"` // 0x hex
	Collateral   string `json:"c"` // 0x hex
}

type CacheMarket struct {
	ID  string     `json:"id"`
	Pos []CachePos `json:"pos"`
}

type Cache struct {
	Version   int           `json:"version"`
	ChainID   uint64        `json:"chain_id"`
	Morpho    string        `json:"morpho"`
	Block     uint64        `json:"block"`
	Hash      string        `json:"hash"`
	Pairs     int           `json:"pairs"`      // the state covers the first N pairs of the discovery list...
	PairsHash string        `json:"pairs_hash"` // ...which had this fingerprint
	Markets   []CacheMarket `json:"markets"`    // only markets with a position
}

func pairsHash(p []morpho.PosKey, n int) string {
	return snapcache.Fingerprint(n, func(i int) []byte { return append(p[i].Market[:], p[i].User[:]...) })
}

// Checkpoint copies the positions of the state, which must be exact at block `at` (right after a snapshot,
// or after a fully applied block). pairs = the discovery list the state was built from.
func (y *Syncer) Checkpoint(chainID uint64, at chain.Header, pairs []morpho.PosKey) *Cache {
	c := &Cache{Version: CacheVersion, ChainID: chainID, Morpho: strings.ToLower(y.Morpho), Block: at.Number, Hash: at.Hash,
		Pairs: len(pairs), PairsHash: pairsHash(pairs, len(pairs))}
	by := map[morpho.ID][]CachePos{}
	for k, p := range y.S.Positions {
		by[k.Market] = append(by[k.Market], CachePos{k.User.String(), p.BorrowShares.Hex(), p.Collateral.Hex()})
	}
	for id, ps := range by {
		sort.Slice(ps, func(i, j int) bool { return ps[i].User < ps[j].User })
		c.Markets = append(c.Markets, CacheMarket{id.String(), ps})
	}
	sort.Slice(c.Markets, func(i, j int) bool { return c.Markets[i].ID < c.Markets[j].ID })
	return c
}

func (c *Cache) Save(path string) error { return snapcache.Save(path, c) }

// LoadCache reads a cache file; a missing file gives (nil, nil).
func LoadCache(path string) (*Cache, error) {
	var c Cache
	found, err := snapcache.Load(path, &c)
	if err != nil || !found {
		return nil, err
	}
	return &c, nil
}

// positions is how many positions the file holds.
func (c *Cache) positions() (n int) {
	for _, m := range c.Markets {
		n += len(m.Pos)
	}
	return
}

// parse reads every cached position (any bad value = the whole file is refused).
func (c *Cache) parse() (map[morpho.PosKey]morpho.Position, error) {
	out := make(map[morpho.PosKey]morpho.Position, c.positions())
	for _, m := range c.Markets {
		id, err := eth.ParseBytes(m.ID)
		if err != nil || len(id) != 32 {
			return nil, fmt.Errorf("market id %q", m.ID)
		}
		var k morpho.PosKey
		copy(k.Market[:], id)
		for _, p := range m.Pos {
			u, err := eth.ParseBytes(p.User)
			if err != nil || len(u) != 20 {
				return nil, fmt.Errorf("owner %q", p.User)
			}
			copy(k.User[:], u)
			b, err1 := uint256.FromHex(p.BorrowShares)
			col, err2 := uint256.FromHex(p.Collateral)
			if err1 != nil || err2 != nil {
				return nil, fmt.Errorf("position %s: %q / %q", p.User, p.BorrowShares, p.Collateral)
			}
			if _, dup := out[k]; dup {
				return nil, fmt.Errorf("position %s twice", p.User)
			}
			out[k] = morpho.Position{BorrowShares: *b, Collateral: *col}
		}
	}
	return out, nil
}

// ShareMismatch is one market whose borrow shares do not add up.
type ShareMismatch struct {
	Market     morpho.ID
	Ours, Want string // sum of our positions' borrowShares, the market's totalBorrowShares
}

// ShareSums compares, per market, the sum of our positions' borrowShares with totalBorrowShares.
func ShareSums(s *morpho.State) []ShareMismatch {
	sums := make(map[morpho.ID]*uint256.Int, len(s.Markets))
	for k, p := range s.Positions {
		x := sums[k.Market]
		if x == nil {
			x = new(uint256.Int)
			sums[k.Market] = x
		}
		x.Add(x, &p.BorrowShares)
	}
	var bad []ShareMismatch
	for id, m := range s.Markets {
		ours := sums[id]
		if ours == nil {
			ours = new(uint256.Int)
		}
		if !ours.Eq(&m.TotalBorrowShares) {
			bad = append(bad, ShareMismatch{id, ours.Dec(), m.TotalBorrowShares.Dec()})
		}
	}
	sort.Slice(bad, func(i, j int) bool { return bytes.Compare(bad[i].Market[:], bad[j].Market[:]) < 0 })
	return bad
}

// ResumeOpts: where to resume to, and what the syncer cannot get itself.
type ResumeOpts struct {
	ChainID    uint64
	CreateLogs []eth.Log       // every market (discovery list now)
	Pairs      []morpho.PosKey // every candidate pair now (append-only: the cache covers a prefix of it)
	At         chain.Header    // the block to be exact at
	Src        snapcache.Source
	Sample     int // positions NOT re-read that are compared with the chain (0 = share sums only)
}

type ResumeInfo struct {
	FromBlock, Blocks uint64 // cached block, blocks caught up by logs
	Logs              int    // logs in those blocks
	Reread            int    // positions read at the restart block
	Sampled           int    // untouched positions compared with the chain
}

// Resume makes the (empty) state exact at o.At from a cache taken at an earlier block. On any error the
// state is not usable: call Reset and run Snapshot (Restore does both).
func (y *Syncer) Resume(ctx context.Context, c *Cache, o ResumeOpts, progress func(done, total int)) (ResumeInfo, error) {
	info := ResumeInfo{FromBlock: c.Block}
	// 1. is the cache ours, and is its block still on the chain?
	switch {
	case c.Version != CacheVersion:
		return info, snapcache.Stale("file format %d, this build writes %d", c.Version, CacheVersion)
	case c.ChainID != o.ChainID || c.Morpho != strings.ToLower(y.Morpho):
		return info, snapcache.Stale("made for chain %d morpho %s", c.ChainID, c.Morpho)
	case c.Pairs > len(o.Pairs) || pairsHash(o.Pairs, c.Pairs) != c.PairsHash:
		return info, snapcache.Stale("the discovery list changed under it (%d pairs cached, %d now)", c.Pairs, len(o.Pairs))
	}
	cached, err := c.parse()
	if err != nil {
		return info, snapcache.Stale("%v", err)
	}
	known := make(map[string]bool, len(o.CreateLogs))
	for _, l := range o.CreateLogs {
		if len(l.Topics) > 1 {
			known[strings.ToLower(l.Topics[1])] = true
		}
	}
	for _, m := range c.Markets {
		if !known[strings.ToLower(m.ID)] {
			return info, snapcache.Stale("cached positions in market %s, which is not in the discovery list", m.ID)
		}
	}
	if err := o.Src.OnChain(ctx, c.Block, c.Hash, o.At.Number, o.At.Hash); err != nil {
		return info, err
	}
	// 2. who changed in (S, T]: pairs new in the discovery list + every position a log touches
	touched := map[morpho.PosKey]bool{}
	for _, k := range o.Pairs[c.Pairs:] {
		touched[k] = true
	}
	if c.Block < o.At.Number {
		info.Blocks = o.At.Number - c.Block
		err := o.Src.Logs(ctx, c.Block+1, o.At.Number, []string{strings.ToLower(y.Morpho)}, morpho.PositionTopics(), func(l eth.Log) {
			info.Logs++
			if _, k, hasPos, ok := morpho.LogKey(l); ok && hasPos {
				touched[k] = true
			}
		})
		if err != nil {
			return info, fmt.Errorf("logs %d..%d: %w", c.Block+1, o.At.Number, err)
		}
	}
	if 2*len(touched) > len(o.Pairs) {
		return info, snapcache.Stale("%d of %d pairs changed in %d blocks: the full snapshot is as cheap", len(touched), len(o.Pairs), info.Blocks)
	}
	// 3. every market's totals + the touched positions at T; the cached value for every other position
	list := make([]morpho.PosKey, 0, len(touched))
	for k := range touched {
		list = append(list, k)
	}
	sort.Slice(list, func(i, j int) bool {
		if c := bytes.Compare(list[i].Market[:], list[j].Market[:]); c != 0 {
			return c < 0
		}
		return bytes.Compare(list[i].User[:], list[j].User[:]) < 0
	})
	info.Reread = len(list)
	if err := y.Snapshot(ctx, o.CreateLogs, list, o.At.Hash, progress); err != nil {
		return info, err
	}
	for k, p := range cached {
		if touched[k] {
			continue
		}
		if _, ok := y.S.Markets[k.Market]; !ok {
			return info, snapcache.Stale("cached position in unknown market %s", k.Market)
		}
		y.S.SetPosition(k, p)
	}
	// 4. proof: borrow shares of every market, then a sample of what was not re-read
	if bad := ShareSums(y.S); len(bad) > 0 {
		return info, snapcache.Mismatch("borrow shares of %d markets (first: %s ours %s, chain %s)", len(bad), bad[0].Market, bad[0].Ours, bad[0].Want)
	}
	var sample []morpho.PosKey
	for k := range cached { // map order = a different sample every start
		if len(sample) >= o.Sample {
			break
		}
		if !touched[k] {
			sample = append(sample, k)
		}
	}
	info.Sampled = len(sample)
	if len(sample) > 0 {
		bad, err := y.PrepareDrift(sample, o.At.Hash).Run(ctx)
		if err != nil {
			return info, fmt.Errorf("sample check: %w", err)
		}
		if len(bad) > 0 {
			return info, snapcache.Mismatch("%d differences in %d sampled positions (first: %s ours %s, chain %s)", len(bad), len(sample), bad[0].What, bad[0].Ours, bad[0].Want)
		}
	}
	return info, nil
}

// Reset empties the state (same pointer: closures that hold y.S keep working).
func (y *Syncer) Reset() {
	*y.S = *morpho.NewState()
	y.Stats = Stats{}
	y.Touched, y.BlockTouched, y.BlockCreated, y.at = nil, nil, nil, chain.Header{}
}

// RestoreInfo says how the state was built.
type RestoreInfo struct {
	ResumeInfo
	Resumed bool
	Why     string // why not resumed (one line)
	Refused error  // the resume error behind Why (nil: there was no cache file)
	SumsBad int    // markets whose borrow shares do not add up after the full snapshot (then nothing is cached)
	SaveErr error  // the new cache could not be written (the state is still good)
}

// Restore makes the state exact at o.At: from the cache file when it proves itself, with the full Snapshot
// otherwise (same result, slower). The file is then rewritten at o.At, unless the borrow shares are off (such
// a state could never be proven on the next start). It only returns an error when the full snapshot fails.
func (y *Syncer) Restore(ctx context.Context, path string, o ResumeOpts, progress func(done, total int)) (RestoreInfo, error) {
	var info RestoreInfo
	c, err := LoadCache(path)
	switch {
	case err != nil:
		info.Refused, info.Why = err, "cache file not readable"
	case c == nil:
		info.Why = "no cache file yet"
	default:
		if info.ResumeInfo, err = y.Resume(ctx, c, o, progress); err == nil {
			info.Resumed = true
		} else {
			info.Refused, info.Why = err, err.Error()
			if ctx.Err() != nil {
				return info, ctx.Err()
			}
		}
	}
	if !info.Resumed {
		y.Reset()
		if err := y.Snapshot(ctx, o.CreateLogs, o.Pairs, o.At.Hash, progress); err != nil {
			return info, err
		}
		info.SumsBad = len(ShareSums(y.S))
	}
	if info.SumsBad == 0 {
		info.SaveErr = y.Checkpoint(o.ChainID, o.At, o.Pairs).Save(path)
	}
	return info, nil
}
