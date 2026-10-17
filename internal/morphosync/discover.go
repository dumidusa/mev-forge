package morphosync

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/dumidu/mev-sim/internal/protocols/morpho"
)

// Discovery is the list of what to snapshot: every market (its CreateMarket
// log) and every (market, owner) that ever supplied collateral, scanned up
// to ToBlock. It is cached on disk so a restart only scans the new blocks.
//
// Only a candidate list: the snapshot re-reads every value from the chain,
// so a stale or reorged cache entry cannot make the state wrong (an extra
// pair reads as an empty position; Rescan covers a reorged tail).
type Discovery struct {
	ChainID    uint64    `json:"chain_id"`
	Morpho     string    `json:"morpho"`
	FromBlock  uint64    `json:"from_block"` // Morpho deploy block
	ToBlock    uint64    `json:"to_block"`   // scanned through here
	CreateLogs []eth.Log `json:"create_logs"`
	Pairs      []string  `json:"pairs"` // "0x<market id>:0x<owner>"

	seen map[string]bool
}

// Rescan: blocks re-read below the cached ToBlock on every run, so a reorg
// of the cache's last blocks is still caught (Base: 300 blocks = 10 min).
const Rescan = 300

// DiscoverTopics: one HyperSync query for both event kinds.
var DiscoverTopics = []string{morpho.TopicCreateMarket, morpho.TopicSupplyCollateral}

// DiscoverFields: SupplyCollateral needs only topics; CreateMarket needs
// data. No hashes: smaller pages, fewer requests against the rate limit.
var DiscoverFields = []string{"block_number", "log_index", "address", "topic0", "topic1", "topic2", "topic3", "data"}

func pairString(k morpho.PosKey) string {
	return "0x" + hex.EncodeToString(k.Market[:]) + ":0x" + hex.EncodeToString(k.User[:])
}

func parsePair(s string) (morpho.PosKey, error) {
	var k morpho.PosKey
	id, user, ok := strings.Cut(s, ":")
	a, err1 := eth.ParseBytes(id)
	b, err2 := eth.ParseBytes(user)
	if !ok || err1 != nil || err2 != nil || len(a) != 32 || len(b) != 20 {
		return k, fmt.Errorf("bad pair %q", s)
	}
	copy(k.Market[:], a)
	copy(k.User[:], b)
	return k, nil
}

func (d *Discovery) index() {
	if d.seen != nil {
		return
	}
	d.seen = map[string]bool{}
	for _, l := range d.CreateLogs {
		d.seen["m"+l.Topics[1]] = true
	}
	for _, p := range d.Pairs {
		d.seen[p] = true
	}
}

// Add takes HyperSync logs (any order, duplicates allowed) and keeps new
// markets and new pairs. Returns how many of each were new.
func (d *Discovery) Add(logs []eth.Log) (markets, pairs int) {
	d.index()
	for _, l := range logs {
		if len(l.Topics) < 2 {
			continue
		}
		switch l.Topics[0] {
		case morpho.TopicCreateMarket:
			if !d.seen["m"+l.Topics[1]] {
				d.seen["m"+l.Topics[1]] = true
				d.CreateLogs = append(d.CreateLogs, l)
				markets++
			}
		case morpho.TopicSupplyCollateral:
			if _, k, ok, _ := morpho.LogKey(l); ok {
				if p := pairString(k); !d.seen[p] {
					d.seen[p] = true
					d.Pairs = append(d.Pairs, p)
					pairs++
				}
			}
		}
	}
	return
}

// Keys returns the pairs as position keys.
func (d *Discovery) Keys() ([]morpho.PosKey, error) {
	out := make([]morpho.PosKey, 0, len(d.Pairs))
	for _, p := range d.Pairs {
		k, err := parsePair(p)
		if err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, nil
}

// NextFrom is the first block the next scan must read.
func (d *Discovery) NextFrom() uint64 {
	if d.ToBlock == 0 {
		return d.FromBlock
	}
	return max(d.FromBlock, d.ToBlock+1-min(d.ToBlock+1, Rescan))
}

// LoadDiscovery reads a cache file. A missing file is not an error (empty
// result); a file for another chain or contract is ignored.
func LoadDiscovery(path string, chainID uint64, morphoAddr string) (*Discovery, error) {
	empty := &Discovery{ChainID: chainID, Morpho: strings.ToLower(morphoAddr)}
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return empty, nil
	}
	if err != nil {
		return nil, err
	}
	var d Discovery
	if err := json.Unmarshal(b, &d); err != nil {
		return nil, fmt.Errorf("%s: %w (delete it to rescan)", path, err)
	}
	if d.ChainID != chainID || d.Morpho != empty.Morpho {
		return empty, nil
	}
	for _, l := range d.CreateLogs {
		if len(l.Topics) < 2 {
			return nil, fmt.Errorf("%s: CreateMarket log without id (delete it to rescan)", path)
		}
	}
	if _, err := d.Keys(); err != nil {
		return nil, fmt.Errorf("%s: %w (delete it to rescan)", path, err)
	}
	return &d, nil
}

// Save writes the cache atomically (temp file + rename).
func (d *Discovery) Save(path string) error {
	b, err := json.Marshal(d)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// DeployBlock finds the first block where hasCode is true, by binary search
// in [lo, hi] (hasCode(hi) must be true). ~log2(hi-lo) calls: 26 for Base.
// Saves HyperSync from scanning millions of empty blocks before the deploy.
func DeployBlock(ctx context.Context, hasCode func(ctx context.Context, block uint64) (bool, error), lo, hi uint64) (uint64, error) {
	ok, err := hasCode(ctx, hi)
	if err != nil {
		return 0, err
	}
	if !ok {
		return 0, fmt.Errorf("no contract code at block %d", hi)
	}
	for lo < hi {
		mid := lo + (hi-lo)/2
		ok, err := hasCode(ctx, mid)
		if err != nil {
			return 0, err
		}
		if ok {
			hi = mid
		} else {
			lo = mid + 1
		}
	}
	return lo, nil
}
