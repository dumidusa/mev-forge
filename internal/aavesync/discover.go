package aavesync

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/dumidu/mev-sim/internal/protocols/aave"
)

// Discovery is the list of accounts to snapshot: everyone who was ever the
// onBehalfOf of a Borrow, scanned up to ToBlock and cached on disk.
//
// Why Borrow is enough: variable debt is only minted by
// BorrowLogic.executeBorrow (borrow() and flashLoan() with mode 2), which
// always emits Borrow. An account that never borrowed has no debt and can
// never be liquidated. The snapshot proves this: per reserve, the sum of
// our users' scaled debt must equal the debt token's scaledTotalSupply.
//
// Only a candidate list: the snapshot re-reads every value from the chain,
// so an account that repaid long ago simply reads as empty.
type Discovery struct {
	ChainID   uint64   `json:"chain_id"`
	Pool      string   `json:"pool"`
	FromBlock uint64   `json:"from_block"` // Pool deploy block
	ToBlock   uint64   `json:"to_block"`   // scanned through here
	Users     []string `json:"users"`      // 0x addresses

	seen map[string]bool
}

// Rescan: blocks re-read below the cached ToBlock on every run, so a reorg
// of the cache's last blocks is still caught (Base: 300 blocks = 10 min).
const Rescan = 300

// DiscoverTopics / DiscoverFields: only Borrow, only the onBehalfOf topic
// (topic2; the hypersync decoder stops at the first missing topic, so
// topic1 must be selected too).
var (
	DiscoverTopics = []string{aave.TopicBorrow}
	DiscoverFields = []string{"block_number", "topic0", "topic1", "topic2"}
)

func (d *Discovery) index() {
	if d.seen != nil {
		return
	}
	d.seen = make(map[string]bool, len(d.Users))
	for _, u := range d.Users {
		d.seen[u] = true
	}
}

// Add keeps the onBehalfOf of every new Borrow log. Returns how many
// accounts were new.
func (d *Discovery) Add(logs []eth.Log) (users int) {
	d.index()
	for _, l := range logs {
		if len(l.Topics) < 3 || strings.ToLower(l.Topics[0]) != aave.TopicBorrow {
			continue
		}
		for _, a := range aave.PoolLogUsers(l) {
			if s := a.String(); !d.seen[s] {
				d.seen[s] = true
				d.Users = append(d.Users, s)
				users++
			}
		}
	}
	return
}

// Addrs returns the accounts as addresses.
func (d *Discovery) Addrs() ([]aave.Addr, error) {
	out := make([]aave.Addr, 0, len(d.Users))
	for _, s := range d.Users {
		a, err := aave.ParseAddr(s)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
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
// result); a file for another chain or pool is ignored.
func LoadDiscovery(path string, chainID uint64, pool string) (*Discovery, error) {
	empty := &Discovery{ChainID: chainID, Pool: strings.ToLower(pool)}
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
	if d.ChainID != chainID || d.Pool != empty.Pool {
		return empty, nil
	}
	if _, err := d.Addrs(); err != nil {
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
