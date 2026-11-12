package aavesync

import (
	"bytes"
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/dumidu/mev-sim/internal/protocols/aave"
	"github.com/dumidu/mev-sim/internal/snapcache"
	"github.com/holiman/uint256"
)

// Position cache (2026-11-11). The full snapshot reads every account that ever borrowed (62k on Base: 19m32s
// at 2 requests/s, OBSERVED). A restart only needs the accounts that changed since the last run:
//
//	cache @ block S        every account with a non-zero configuration, as the snapshot stored it
//	logs (S, T]            Pool user events + aToken / debt token Transfers -> the accounts they touch
//	                       (the SAME rule the live follower uses per block: ApplyBlock)
//	re-read @ T            only those accounts (+ accounts new in the discovery list)
//	proof @ T              1. every reserve: sum of our scaled debt == scaledTotalSupply (ALL accounts at once:
//	                          no debt anywhere changed without us)
//	                       2. a sample of the accounts we did NOT re-read == chain, field by field (collateral
//	                          flags, eMode, scaled aToken balances are not covered by the sums)
//	any doubt              snapcache.ErrStale / ErrMismatch -> Restore runs the full snapshot
//
// Why an account with no log in (S, T] cannot have changed: configuration, eMode and scaled balances only move
// in Pool calls that emit a user event or mint / burn / transfer the tokens (Transfer). Interest moves the
// INDEX, not the scaled balance. The reserve list is read fresh at T and must equal the cached one (a new or
// dropped reserve changes which balances an account holds -> full snapshot).

const CacheVersion = 1

type CacheBal struct {
	ID     uint16 `json:"i"`
	Scaled string `json:"s"` // 0x hex
}

type CacheUser struct {
	Addr   string     `json:"a"`
	Config string     `json:"c"` // 0x hex UserConfigurationMap
	EMode  uint8      `json:"e,omitempty"`
	Coll   []CacheBal `json:"k,omitempty"`
	Debt   []CacheBal `json:"d,omitempty"`
}

type CacheReserve struct {
	ID     uint16 `json:"id"`
	Asset  string `json:"asset"`
	AToken string `json:"a_token"`
	VDebt  string `json:"v_debt"`
}

// Cache is the user side of the state at one block.
type Cache struct {
	Version    int            `json:"version"`
	ChainID    uint64         `json:"chain_id"`
	Pool       string         `json:"pool"`
	Block      uint64         `json:"block"`
	Hash       string         `json:"hash"`
	Candidates int            `json:"candidates"`      // the state covers the first N accounts of the discovery list...
	CandHash   string         `json:"candidates_hash"` // ...which had this fingerprint
	Reserves   []CacheReserve `json:"reserves"`
	Users      []CacheUser    `json:"users"`
}

func candHash(c []aave.Addr, n int) string {
	return snapcache.Fingerprint(n, func(i int) []byte { return c[i][:] })
}

func cacheReserves(s *aave.State) []CacheReserve {
	var out []CacheReserve
	for _, id := range s.IDs() {
		r := s.ReserveByID(id)
		out = append(out, CacheReserve{id, r.Asset.String(), r.AToken.String(), r.VDebt.String()})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// Checkpoint copies the users of the state, which must be exact at block `at` (right after a snapshot, or
// after a fully applied block with no account waiting for a re-read). candidates = the discovery list the
// state was built from.
func (y *Syncer) Checkpoint(chainID uint64, at chain.Header, candidates []aave.Addr) *Cache {
	c := &Cache{Version: CacheVersion, ChainID: chainID, Pool: strings.ToLower(y.Pool), Block: at.Number, Hash: at.Hash,
		Candidates: len(candidates), CandHash: candHash(candidates, len(candidates)), Reserves: cacheReserves(y.S),
		Users: make([]CacheUser, 0, len(y.S.Users))}
	bals := func(bs []aave.Bal) []CacheBal {
		out := make([]CacheBal, len(bs))
		for i, b := range bs {
			out[i] = CacheBal{b.ID, b.Scaled.Hex()}
		}
		return out
	}
	for a, u := range y.S.Users {
		c.Users = append(c.Users, CacheUser{a.String(), u.Config.Hex(), u.EMode, bals(u.Coll), bals(u.Debt)})
	}
	sort.Slice(c.Users, func(i, j int) bool { return c.Users[i].Addr < c.Users[j].Addr })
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

// users parses every cached account (any bad value = the whole file is refused).
func (c *Cache) users() (map[aave.Addr]aave.User, error) {
	out := make(map[aave.Addr]aave.User, len(c.Users))
	bals := func(bs []CacheBal) ([]aave.Bal, error) {
		var out []aave.Bal
		for _, b := range bs {
			x, err := uint256.FromHex(b.Scaled)
			if err != nil {
				return nil, fmt.Errorf("balance %q: %w", b.Scaled, err)
			}
			out = append(out, aave.Bal{ID: b.ID, Scaled: *x})
		}
		return out, nil
	}
	for _, cu := range c.Users {
		a, err := aave.ParseAddr(cu.Addr)
		if err != nil {
			return nil, err
		}
		cfg, err := uint256.FromHex(cu.Config)
		if err != nil {
			return nil, fmt.Errorf("configuration %q: %w", cu.Config, err)
		}
		if cfg.IsZero() {
			return nil, fmt.Errorf("account %s with an empty configuration", cu.Addr)
		}
		u := aave.User{Config: *cfg, EMode: cu.EMode}
		if u.Coll, err = bals(cu.Coll); err != nil {
			return nil, err
		}
		if u.Debt, err = bals(cu.Debt); err != nil {
			return nil, err
		}
		if _, dup := out[a]; dup {
			return nil, fmt.Errorf("account %s twice", cu.Addr)
		}
		out[a] = u
	}
	return out, nil
}

// ResumeOpts: where to resume to, and what the syncer cannot get itself.
type ResumeOpts struct {
	ChainID    uint64
	Candidates []aave.Addr  // the discovery list now (append-only: the cache covers a prefix of it)
	At         chain.Header // the block to be exact at
	Src        snapcache.Source
	Sample     int // accounts NOT re-read that are compared with the chain (0 = debt sums only)
}

type ResumeInfo struct {
	FromBlock, Blocks uint64 // cached block, blocks caught up by logs
	Logs              int    // logs in those blocks
	Reread            int    // accounts read at the restart block
	Sampled           int    // untouched accounts compared with the chain
}

// userLogAddresses: the contracts whose logs can touch an account (no provider / configurator: the reserve
// list is read fresh).
func (y *Syncer) userLogAddresses() []string {
	out := []string{strings.ToLower(y.Pool)}
	for _, id := range y.S.IDs() {
		r := y.S.ReserveByID(id)
		out = append(out, r.AToken.String(), r.VDebt.String())
	}
	return out
}

// Resume makes the (empty) state exact at o.At from a cache taken at an earlier block. On any error the
// state is not usable: call Reset and run Snapshot (Restore does both).
func (y *Syncer) Resume(ctx context.Context, c *Cache, o ResumeOpts, progress func(phase string, done, total int)) (ResumeInfo, error) {
	info := ResumeInfo{FromBlock: c.Block}
	// 1. is the cache ours, and is its block still on the chain?
	switch {
	case c.Version != CacheVersion:
		return info, snapcache.Stale("file format %d, this build writes %d", c.Version, CacheVersion)
	case c.ChainID != o.ChainID || c.Pool != strings.ToLower(y.Pool):
		return info, snapcache.Stale("made for chain %d pool %s", c.ChainID, c.Pool)
	case c.Candidates > len(o.Candidates) || candHash(o.Candidates, c.Candidates) != c.CandHash:
		return info, snapcache.Stale("the discovery list changed under it (%d accounts cached, %d now)", c.Candidates, len(o.Candidates))
	}
	cached, err := c.users()
	if err != nil {
		return info, snapcache.Stale("%v", err)
	}
	if err := o.Src.OnChain(ctx, c.Block, c.Hash, o.At.Number, o.At.Hash); err != nil {
		return info, err
	}
	// 2. reserves at T: read fresh, and the list must be the cached one
	if err := y.loadReserves(ctx, o.At.Hash); err != nil {
		return info, err
	}
	now := cacheReserves(y.S)
	if len(now) != len(c.Reserves) {
		return info, snapcache.Stale("%d reserves cached, %d on chain now", len(c.Reserves), len(now))
	}
	for i, r := range now {
		if r != c.Reserves[i] {
			return info, snapcache.Stale("reserve id %d changed (%s -> %s)", r.ID, c.Reserves[i].Asset, r.Asset)
		}
	}
	// 3. who changed in (S, T]: accounts new in the discovery list + every account a log touches
	touched := map[aave.Addr]bool{}
	for _, a := range o.Candidates[c.Candidates:] {
		touched[a] = true
	}
	if c.Block < o.At.Number {
		info.Blocks = o.At.Number - c.Block
		err := o.Src.Logs(ctx, c.Block+1, o.At.Number, y.userLogAddresses(), aave.UserLogTopics(), func(l eth.Log) {
			info.Logs++
			for _, a := range aave.PoolLogUsers(l) {
				touched[a] = true
			}
			for _, a := range aave.TransferUsers(l) {
				touched[a] = true
			}
		})
		if err != nil {
			return info, fmt.Errorf("logs %d..%d: %w", c.Block+1, o.At.Number, err)
		}
	}
	if 2*len(touched) > len(o.Candidates) {
		return info, snapcache.Stale("%d of %d accounts changed in %d blocks: the full snapshot is as cheap", len(touched), len(o.Candidates), info.Blocks)
	}
	// 4. cached accounts in, touched ones re-read at T, debt sums over everything
	for a, u := range cached {
		if !y.knownBits(&u.Config) {
			y.Stats.UnknownBits++
		}
		y.S.SetUser(a, u)
	}
	list := make([]aave.Addr, 0, len(touched))
	for a := range touched {
		list = append(list, a)
	}
	sort.Slice(list, func(i, j int) bool { return bytes.Compare(list[i][:], list[j][:]) < 0 })
	info.Reread = len(list)
	sums, err := y.readUsers(ctx, list, o.At.Hash, progress)
	if err != nil {
		return info, err
	}
	if len(sums) > 0 {
		return info, snapcache.Mismatch("debt sums of %d reserves (first: %s ours %s, chain %s)", len(sums), sums[0].Asset, sums[0].Ours, sums[0].Want)
	}
	// 5. a sample of what was NOT re-read, against the chain (map order = a different sample every start)
	var sample []aave.Addr
	for a := range cached {
		if len(sample) >= o.Sample {
			break
		}
		if !touched[a] {
			sample = append(sample, a)
		}
	}
	info.Sampled = len(sample)
	if len(sample) > 0 {
		res, err := y.PrepareDrift(sample, o.At.Hash).Run(ctx)
		if err != nil {
			return info, fmt.Errorf("sample check: %w", err)
		}
		if len(res.Bad) > 0 {
			return info, snapcache.Mismatch("%d of %d sampled accounts (first: %s ours %s, chain %s)", len(res.Bad), len(sample), res.Bad[0].What, res.Bad[0].Ours, res.Bad[0].Want)
		}
		if len(res.SumsBad) > 0 {
			return info, snapcache.Mismatch("debt sums of %d reserves", len(res.SumsBad))
		}
	}
	return info, nil
}

// Reset empties the state (same pointer: closures that hold y.S keep working).
func (y *Syncer) Reset() {
	*y.S = *aave.NewState()
	y.Stats, y.Configurator = Stats{}, ""
	y.Touched, y.BlockTouched, y.dirty, y.needReload, y.triedID, y.at = nil, nil, nil, false, nil, chain.Header{}
}

// RestoreInfo says how the state was built.
type RestoreInfo struct {
	ResumeInfo
	Resumed bool
	Why     string // why not resumed (one line)
	Refused error  // the resume error behind Why (nil: there was no cache file)
	SaveErr error  // the new cache could not be written (the state is still good)
}

// Restore makes the state exact at o.At: from the cache file when it proves itself, with the full Snapshot
// otherwise (same result, slower). The file is then rewritten at o.At, unless the debt sums are off (such a
// state could never be proven on the next start). It only returns an error when the full snapshot fails.
func (y *Syncer) Restore(ctx context.Context, path string, o ResumeOpts, progress func(phase string, done, total int)) (RestoreInfo, []SumMismatch, error) {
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
				return info, nil, ctx.Err()
			}
		}
	}
	var sums []SumMismatch
	if !info.Resumed {
		y.Reset()
		if sums, err = y.Snapshot(ctx, o.Candidates, o.At.Hash, progress); err != nil {
			return info, nil, err
		}
	}
	if len(sums) == 0 {
		info.SaveErr = y.Checkpoint(o.ChainID, o.At, o.Candidates).Save(path)
	}
	return info, sums, nil
}
