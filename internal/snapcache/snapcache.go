// Package snapcache is what the Aave and Morpho position caches share: a restart loads the positions saved at
// block S and only re-reads what changed up to the restart block T, instead of reading every candidate again
// (detect start on a free RPC at 2 requests/s, 2026-11-11: morpho 5m45s + aave 19m32s for 62k accounts, OBSERVED).
//
//	cache @ S ──► still canonical? ──► logs (S, T] ──► re-read touched @ T ──► prove (sums + sample) ──► EXACT @ T
//	                  │ no                 │ failed                                   │ differs
//	                  └────────────────────┴──────────────────────────────────────────┴──► full snapshot (as before)
//
// The cache is never trusted: it is only a way to skip reads that the proof then shows were not needed.
package snapcache

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/dumidu/mev-sim/internal/eth"
)

var (
	// ErrStale: the cache cannot be used at all (other chain, reorged block, rebuilt discovery list, too old).
	// Found before anything is read into the state.
	ErrStale = errors.New("position cache not usable")
	// ErrMismatch: the resumed state is not what the chain says. The state must be thrown away.
	ErrMismatch = errors.New("position cache differs from the chain")
)

func Stale(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrStale, fmt.Sprintf(format, a...))
}
func Mismatch(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrMismatch, fmt.Sprintf(format, a...))
}

// Source is what a resume needs from outside the syncer.
type Source struct {
	// Canonical is the hash of block n on the chain now.
	Canonical func(ctx context.Context, n uint64) (string, error)
	// Logs hands EVERY log of [from, to] from addrs with one of the topic0s to each, or returns an error. Never
	// a part of them: a missing log is an account that keeps its old (wrong) position. Streamed, so a restart
	// after days does not hold millions of logs in memory.
	Logs func(ctx context.Context, from, to uint64, addrs, topic0 []string, each func(eth.Log)) error
}

// OnChain: the cached block must still be on the canonical chain (at.Hash is used when it is the same block).
func (s Source) OnChain(ctx context.Context, block uint64, hash string, atNumber uint64, atHash string) error {
	if hash == "" {
		return Stale("no block hash")
	}
	if block > atNumber {
		return Stale("cached block %d is after the restart block %d", block, atNumber)
	}
	now := atHash
	if block != atNumber {
		var err error
		if now, err = s.Canonical(ctx, block); err != nil {
			return fmt.Errorf("header of the cached block %d: %w", block, err)
		}
	}
	if now != hash {
		return Stale("block %d was reorged (cached %.10s, chain %.10s)", block, hash, now)
	}
	return nil
}

// Fingerprint identifies the first n items of a list (sha256 of their bytes): the discovery list is append-only,
// so the cache covers a prefix of it. A rebuilt list (other order, other content) gets another fingerprint.
func Fingerprint(n int, item func(i int) []byte) string {
	h := sha256.New()
	for i := 0; i < n; i++ {
		h.Write(item(i))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// Save writes v as JSON atomically (temp file + rename): a kill in the middle keeps the old file.
func Save(path string, v any) error {
	b, err := json.Marshal(v)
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

// Load reads a file written by Save. A missing file is not an error (found = false).
func Load(path string, v any) (found bool, err error) {
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := json.Unmarshal(b, v); err != nil {
		return false, fmt.Errorf("%s: %w", path, err)
	}
	return true, nil
}
