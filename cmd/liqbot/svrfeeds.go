package main

// Chainlink SVR feeds (DualAggregator) can change their answer with transmitSecondary, which our event
// path does not follow: until detect saw the first one and switched the feed to polling, our price was
// stale (detect 2026-10-28: 8 of 39,976 drift mismatches = the 4 SVR feeds of that run, OBSERVED).
// So every SVR feed ever seen is remembered and polled from the first block of the next run:
//   config/<chain>_svr_feeds.json   seed list in git (aggregator addresses, public)
//   data/svr_feeds_<chain>.json     every feed seen since (written when a new one shows up)

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/dumidu/mev-sim/internal/oracle"
)

// loadSVRFeeds merges the address lists in these files (a missing file is fine: nothing seen yet).
func loadSVRFeeds(paths ...string) ([]oracle.Addr, error) {
	seen := map[oracle.Addr]bool{}
	var out []oracle.Addr
	for _, p := range paths {
		b, err := os.ReadFile(p)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		var list []string
		if err := json.Unmarshal(b, &list); err != nil {
			return nil, err
		}
		for _, s := range list {
			a, err := oracle.ParseAddr(strings.TrimSpace(s))
			if err != nil {
				return nil, err
			}
			if !seen[a] {
				seen[a] = true
				out = append(out, a)
			}
		}
	}
	return out, nil
}

// saveSVRFeeds writes the list sorted, via a temp file + rename (a crash never leaves half a file).
func saveSVRFeeds(path string, feeds []oracle.Addr) error {
	list := make([]string, len(feeds))
	for i, a := range feeds {
		list[i] = strings.ToLower(a.String())
	}
	sort.Strings(list)
	b, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
