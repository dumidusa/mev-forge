package mevshare

import (
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestGuard(t *testing.T) {
	kill := filepath.Join(t.TempDir(), "KILL")
	now := time.Date(2026, 11, 24, 10, 0, 0, 0, time.UTC)
	g := NewGuard(Limits{MaxSizeUSD: 2000, MaxBundlesDay: 2, MaxGasWeiDay: big.NewInt(1000), MinBotWei: big.NewInt(500),
		MaxReverted: 0, MaxSendErrRun: 2, ErrPause: time.Minute, KillFile: kill})
	g.now = func() time.Time { return now }
	if r := g.Allow(10); !strings.Contains(r, "unknown") {
		t.Fatalf("no balance yet: %q", r)
	}
	g.SetBotBalance(big.NewInt(499))
	if r := g.Allow(10); !strings.Contains(r, "floor") {
		t.Fatalf("below floor: %q", r)
	}
	g.SetBotBalance(big.NewInt(10_000))
	if r := g.Allow(2001); !strings.Contains(r, "size") {
		t.Fatalf("size cap: %q", r)
	}
	if g.Check(10) != "" || g.Check(10) != "" || g.Check(10) != "" { // Check never counts
		t.Fatal("check")
	}
	if g.Allow(10) != "" || g.Allow(10) != "" {
		t.Fatal("two sends allowed")
	}
	if r := g.Allow(10); !strings.Contains(r, "bundle cap") {
		t.Fatalf("daily cap: %q", r)
	}
	now = now.Add(24 * time.Hour) // a new UTC day resets the counters
	if r := g.Allow(10); r != "" {
		t.Fatalf("new day: %q", r)
	}
	g.Landed(big.NewInt(1000), false)
	if r := g.Allow(10); !strings.Contains(r, "gas cap") {
		t.Fatalf("gas cap: %q", r)
	}
	now = now.Add(24 * time.Hour)
	_ = os.WriteFile(kill, nil, 0o600)
	if r := g.Allow(10); !strings.Contains(r, "kill file") {
		t.Fatalf("kill file: %q", r)
	}
	_ = os.Remove(kill)
	g.SendResult(errors.New("x"))
	g.SendResult(errors.New("y")) // 2 in a row -> pause 1 min
	if r := g.Allow(10); !strings.Contains(r, "paused") {
		t.Fatalf("pause: %q", r)
	}
	now = now.Add(61 * time.Second)
	if r := g.Allow(10); r != "" {
		t.Fatalf("after the pause: %q", r)
	}
	if r := g.Landed(big.NewInt(1), true); !strings.Contains(r, "REVERTED") {
		t.Fatalf("revert kill: %q", r)
	}
	if r := g.Allow(10); !strings.Contains(r, "killed") {
		t.Fatalf("stays killed: %q", r)
	}
}
