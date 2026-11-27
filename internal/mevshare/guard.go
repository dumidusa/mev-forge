package mevshare

import (
	"fmt"
	"math/big"
	"os"
	"sync"
	"time"
)

// Limits are the hard caps of live sending (ENGINEERING_GUIDELINES §4: in config, enforced in code).
//
// Money model: a bundle that does not land costs nothing; our tx can only land as a whole bundle and only if it does
// not revert (canRevert false), and the contract reverts unless profit >= bid + minProfit, minProfit = our gas cost.
// So the bot wallet pays gas only on wins and every win pays for its own gas. The caps below guard the cases that
// model misses: a wrong gas estimate, a builder that includes a reverting tx, a bug.
type Limits struct {
	MaxSizeUSD    float64       // largest flash-loan input per bundle
	MaxBundlesDay int           // sends per UTC day (rate + relay politeness)
	MaxGasWeiDay  *big.Int      // gas the bot wallet may spend per UTC day (only landed txs spend)
	MinBotWei     *big.Int      // stop when the bot wallet holds less (it pays the gas of each win up front)
	MaxReverted   int           // our tx landed but reverted this many times -> stop (should be 0: canRevert false)
	MaxSendErrRun int           // this many send errors in a row -> pause for ErrPause
	ErrPause      time.Duration //
	KillFile      string        // this file exists -> no sends (touch it to stop at once, rm to resume)
}

// Guard decides "may we send now?" and counts what happened. Safe for concurrent use (sends run in goroutines).
type Guard struct {
	L Limits

	mu        sync.Mutex
	day       string
	sent      int
	gasWei    *big.Int
	reverted  int
	errRun    int
	pauseTill time.Time
	botWei    *big.Int // last known bot wallet balance (nil = unknown -> no sends)
	killed    string   // a permanent stop reason (needs a restart)
	now       func() time.Time
}

func NewGuard(l Limits) *Guard { return &Guard{L: l, gasWei: new(big.Int), now: time.Now} }

func (g *Guard) roll() { // under the lock: a new UTC day resets the daily counters
	if d := g.now().UTC().Format("2006-01-02"); d != g.day {
		g.day, g.sent, g.gasWei = d, 0, new(big.Int)
	}
}

// Allow returns "" when a bundle of sizeUSD may be sent now, else the reason (logged, counted).
func (g *Guard) Allow(sizeUSD float64) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	if why := g.check(sizeUSD); why != "" {
		return why
	}
	g.sent++
	return ""
}

// Check is Allow without counting a send (run it early; call Allow right before the real send).
func (g *Guard) Check(sizeUSD float64) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.check(sizeUSD)
}

func (g *Guard) check(sizeUSD float64) string { // under the lock
	g.roll()
	switch {
	case g.killed != "":
		return "killed: " + g.killed
	case g.L.KillFile != "" && fileExists(g.L.KillFile):
		return "kill file " + g.L.KillFile
	case g.now().Before(g.pauseTill):
		return "paused after send errors"
	case g.botWei == nil:
		return "bot balance unknown"
	case g.L.MinBotWei != nil && g.botWei.Cmp(g.L.MinBotWei) < 0:
		return fmt.Sprintf("bot balance %s wei < floor %s", g.botWei, g.L.MinBotWei)
	case g.L.MaxSizeUSD > 0 && sizeUSD > g.L.MaxSizeUSD:
		return fmt.Sprintf("size $%.0f > cap $%.0f", sizeUSD, g.L.MaxSizeUSD)
	case g.L.MaxBundlesDay > 0 && g.sent >= g.L.MaxBundlesDay:
		return fmt.Sprintf("daily bundle cap %d", g.L.MaxBundlesDay)
	case g.L.MaxGasWeiDay != nil && g.gasWei.Cmp(g.L.MaxGasWeiDay) >= 0:
		return fmt.Sprintf("daily gas cap %s wei", g.L.MaxGasWeiDay)
	}
	return ""
}

// SendResult counts a relay answer (err nil = accepted).
func (g *Guard) SendResult(err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if err == nil {
		g.errRun = 0
		return
	}
	g.errRun++
	if g.L.MaxSendErrRun > 0 && g.errRun >= g.L.MaxSendErrRun {
		g.pauseTill, g.errRun = g.now().Add(g.L.ErrPause), 0
	}
}

// Landed counts one of OUR txs found in a block: its gas cost, and a stop if it reverted. Returns a kill reason or "".
func (g *Guard) Landed(gasWei *big.Int, reverted bool) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.roll()
	if gasWei != nil {
		g.gasWei.Add(g.gasWei, gasWei)
	}
	if reverted {
		g.reverted++
		if g.L.MaxReverted >= 0 && g.reverted > g.L.MaxReverted {
			g.killed = fmt.Sprintf("%d of our txs landed REVERTED (bundles must never land a revert)", g.reverted)
			return g.killed
		}
	}
	return ""
}

// SetBotBalance stores the bot wallet balance (read once per block).
func (g *Guard) SetBotBalance(wei *big.Int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.botWei = wei
}

// Snapshot for the report.
func (g *Guard) Snapshot() (sent int, gasWei *big.Int, killed string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.roll()
	return g.sent, new(big.Int).Set(g.gasWei), g.killed
}

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }

// GuardStatus is a copy of the guard's state for the dashboard (read-only).
type GuardStatus struct {
	Sent      int       // bundles allowed today (UTC)
	GasWei    *big.Int  // gas paid today (UTC), landed txs only
	BotWei    *big.Int  // last known bot balance (nil = unknown)
	Killed    string    // permanent stop reason ("" = not killed)
	KillFile  bool      // the kill file exists now
	PauseTill time.Time // paused after send errors until (zero = not paused)
	ErrRun    int       // relay errors in a row now
	Reverted  int       // our txs that landed reverted
}

// Status for the dashboard: one consistent copy under the lock (+ one stat of the kill file).
func (g *Guard) Status() GuardStatus {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.roll()
	s := GuardStatus{Sent: g.sent, GasWei: new(big.Int).Set(g.gasWei), Killed: g.killed, ErrRun: g.errRun, Reverted: g.reverted,
		KillFile: g.L.KillFile != "" && fileExists(g.L.KillFile)}
	if g.botWei != nil {
		s.BotWei = new(big.Int).Set(g.botWei)
	}
	if g.now().Before(g.pauseTill) {
		s.PauseTill = g.pauseTill
	}
	return s
}
