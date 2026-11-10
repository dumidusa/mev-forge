package strategy

// W5.3: the safety limits live in a config file (config/<chain>_modules.json), not only in flags, and the
// kill switch + today's P&L survive a restart (data/modules_state_<chain>.json): a killed module stays
// killed until a person resets it, also after the bot was restarted (guidelines §4).

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// ModuleConfig is one module's entry in the config file (dollars, converted to cents by Limits).
type ModuleConfig struct {
	Enabled       bool    `json:"enabled"`
	Live          bool    `json:"live"` // false = dry-run (decide + build, never send)
	MinNetUSD     float64 `json:"min_net_usd"`
	MaxSizeUSD    float64 `json:"max_size_usd"`
	MaxGasDayUSD  float64 `json:"max_gas_day_usd"`
	MaxLossDayUSD float64 `json:"max_loss_day_usd"`
	MaxReverts    int     `json:"max_reverts_in_row"`
	// gas a lost race burns (our tx reverts early: a rival took the position); the worst-case loss gate
	// prices a plan at this gas. 0 / omitted = the whole gas (old rule). Measured: contracts/test/LostRace.t.sol
	RevertGas uint64 `json:"revert_gas,omitempty"`
	// one tx's full gas + tip (a revert at the END burns it all) must stay below this; 0 / omitted = no limit
	MaxTxGasUSD float64 `json:"max_tx_gas_usd,omitempty"`
	// O5: skip a position this long after its tx reverted (doubles per further revert, max 6 h);
	// 0 / omitted = 600 s. A cooldown is always on: a broken position must not eat the daily loss cap
	CooldownSec int64 `json:"cooldown_after_revert_sec,omitempty"`

	// module settings (M1); other modules ignore what they do not use
	SlipBps        uint64 `json:"slip_bps,omitempty"`
	GasPerExtraLiq uint64 `json:"gas_per_extra_liq,omitempty"`

	// W5.2 bid (priority fee per gas); all 0 = no tip
	BidShareBps  uint64  `json:"bid_share_bps,omitempty"`  // share of NET-before-bid
	BidFloorGwei float64 `json:"bid_floor_gwei,omitempty"` // per gas
	BidCapGwei   float64 `json:"bid_cap_gwei,omitempty"`   // per gas
	// waiting (validity) plans: their own share (same floor / cap); 0 = bid_share_bps. A lost validity tx
	// costs $0, so this may be higher than the normal share (tune from the W6.1 bid audit)
	BidWaitingShareBps uint64 `json:"bid_waiting_share_bps,omitempty"`
	ValidityOnly       bool   `json:"validity_only,omitempty"` // W6: only waiting (validity) txs go out
	// X2 experiment: waiting plans bid one of these shares, fixed per borrower (hash); 2..8 levels, [] = off.
	// Do not change the list during an experiment: the analysis maps borrowers to levels by position in it
	BidWaitingLevelsBps []uint64 `json:"bid_waiting_levels_bps,omitempty"`
}

// hard ceilings: a config above these is a typo, not a decision (ASSUMED, raise them on purpose in code)
const (
	ceilSizeUSD    = 1_000_000
	ceilGasDayUSD  = 5_000
	ceilLossDayUSD = 10_000
	ceilReverts    = 50
	ceilSlipBps    = 1_000 // 10 %
	ceilBidBps     = 5_000 // never offer more than half the NET
	ceilBidGwei    = 100
	ceilCooldown   = 86_400 // 1 day
	floorRevertGas = 50_000 // ASSUMED: 21k intrinsic + ~8k calldata + entry checks + Morpho's health check
	ceilRevertGas  = 5_000_000

	defaultCooldownSec = 600
)

// Validate refuses impossible or dangerous values (the bot does not start with them).
func (c ModuleConfig) Validate(name string) error {
	var errs []string
	bad := func(f string, a ...any) { errs = append(errs, fmt.Sprintf(f, a...)) }
	for k, v := range map[string]float64{"min_net_usd": c.MinNetUSD, "max_size_usd": c.MaxSizeUSD,
		"max_gas_day_usd": c.MaxGasDayUSD, "max_loss_day_usd": c.MaxLossDayUSD, "max_tx_gas_usd": c.MaxTxGasUSD} {
		if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
			bad("%s = %v must be >= 0", k, v)
		}
	}
	if c.Enabled {
		if c.MaxSizeUSD <= 0 || c.MaxGasDayUSD <= 0 {
			bad("an enabled module needs max_size_usd > 0 and max_gas_day_usd > 0 (0 = nothing allowed)")
		}
		if c.MinNetUSD <= 0 {
			bad("min_net_usd must be > 0: a plan that makes nothing is never worth the risk")
		}
	}
	if c.MaxSizeUSD > ceilSizeUSD || c.MaxGasDayUSD > ceilGasDayUSD || c.MaxLossDayUSD > ceilLossDayUSD {
		bad("above the hard ceilings (size $%d, gas/day $%d, loss/day $%d): a typo?", ceilSizeUSD, ceilGasDayUSD, ceilLossDayUSD)
	}
	if c.MaxReverts < 0 || c.MaxReverts > ceilReverts {
		bad("max_reverts_in_row = %d must be 0..%d", c.MaxReverts, ceilReverts)
	}
	if c.RevertGas != 0 && (c.RevertGas < floorRevertGas || c.RevertGas > ceilRevertGas) {
		// too low would hide real losses: a lost race always pays 21,000 + calldata + Morpho's checks
		bad("revert_gas = %d must be 0 (whole gas) or %d..%d", c.RevertGas, floorRevertGas, ceilRevertGas)
	}
	if c.CooldownSec < 0 || c.CooldownSec > ceilCooldown {
		bad("cooldown_after_revert_sec = %d must be 0..%d (0 = %d)", c.CooldownSec, ceilCooldown, defaultCooldownSec)
	}
	if c.SlipBps > ceilSlipBps {
		bad("slip_bps = %d above %d (10 %%)", c.SlipBps, ceilSlipBps)
	}
	switch {
	case c.BidShareBps > ceilBidBps || c.BidWaitingShareBps > ceilBidBps:
		bad("bid_share_bps / bid_waiting_share_bps = %d / %d above %d", c.BidShareBps, c.BidWaitingShareBps, ceilBidBps)
	case math.IsNaN(c.BidFloorGwei) || math.IsNaN(c.BidCapGwei) || c.BidFloorGwei < 0 || c.BidCapGwei < 0 || c.BidCapGwei > ceilBidGwei:
		bad("bid_floor_gwei / bid_cap_gwei must be 0..%d", ceilBidGwei)
	case (c.BidShareBps > 0 || c.BidWaitingShareBps > 0 || c.BidFloorGwei > 0) && c.BidCapGwei <= 0:
		bad("a bid needs bid_cap_gwei > 0 (no cap = no limit on the tip)")
	case c.BidFloorGwei > c.BidCapGwei && c.BidCapGwei > 0:
		bad("bid_floor_gwei above bid_cap_gwei")
	}
	if n := len(c.BidWaitingLevelsBps); n == 1 || n > 8 {
		bad("bid_waiting_levels_bps needs 2..8 levels (or none), got %d", n)
	}
	for _, l := range c.BidWaitingLevelsBps {
		if l > ceilBidBps {
			bad("bid_waiting_levels_bps level %d above %d", l, ceilBidBps)
		}
	}
	if len(c.BidWaitingLevelsBps) > 0 && c.BidCapGwei <= 0 {
		bad("bid_waiting_levels_bps needs bid_cap_gwei > 0")
	}
	if c.Live && !c.Enabled {
		bad("live but not enabled")
	}
	if len(errs) > 0 {
		sort.Strings(errs)
		return fmt.Errorf("module %s: %s", name, strings.Join(errs, "; "))
	}
	return nil
}

func cents(usd float64) int64 { return int64(math.Round(usd * 100)) }

// Limits converts the dollar config into the Runner's integer cents.
func (c ModuleConfig) Limits() Limits {
	cool := c.CooldownSec
	if cool == 0 {
		cool = defaultCooldownSec
	}
	return Limits{Enabled: c.Enabled, Live: c.Live, MinNetCents: cents(c.MinNetUSD), MaxSizeCents: cents(c.MaxSizeUSD),
		MaxGasDayCents: cents(c.MaxGasDayUSD), MaxLossDayCents: cents(c.MaxLossDayUSD), MaxRevertsInRow: c.MaxReverts,
		ValidityOnly: c.ValidityOnly, RevertGas: c.RevertGas, MaxTxGasCents: cents(c.MaxTxGasUSD),
		CooldownAfterRevert: time.Duration(cool) * time.Second}
}

// LoadModules reads and validates the config file: {"m1": {...}, ...}. Unknown fields are an error
// (a misspelled limit must not silently fall back to 0).
func LoadModules(path string) (map[string]ModuleConfig, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	dec := json.NewDecoder(f)
	dec.DisallowUnknownFields()
	var m map[string]ModuleConfig
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	var errs []error
	for name, c := range m {
		if err := c.Validate(name); err != nil {
			errs = append(errs, err)
		}
	}
	return m, errors.Join(errs...)
}

// persisted is what survives a restart, per module.
type persisted struct {
	Day          string `json:"day"`
	NetDayCents  int64  `json:"net_day_cents"`
	GasDayCents  int64  `json:"gas_day_cents"`
	NetAllCents  int64  `json:"net_all_cents"`
	RevertsInRow int    `json:"reverts_in_row"`
	Killed       bool   `json:"killed"`
	KillReason   string `json:"kill_reason,omitempty"`
}

// SaveState writes every module's kill state and P&L (temp file + rename: never half a file).
func (r *Runner) SaveState(path string) error {
	r.mu.Lock()
	out := make(map[string]persisted, len(r.mods))
	for n, m := range r.mods {
		out[n] = persisted{Day: m.st.Day, NetDayCents: m.st.NetDayCents, GasDayCents: m.st.GasDayCents,
			NetAllCents: m.st.NetAllCents, RevertsInRow: m.st.RevertsInRow, Killed: m.killed, KillReason: m.st.KillReason}
	}
	r.mu.Unlock()
	b, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// LoadState restores what SaveState wrote for the modules already added (missing file = fresh start).
// Today's budgets only carry over within the same UTC day; a kill always carries over.
func (r *Runner) LoadState(path string) error {
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var in map[string]persisted
	if err := json.Unmarshal(b, &in); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	today := day(r.now())
	r.mu.Lock()
	defer r.mu.Unlock()
	for n, p := range in {
		m, ok := r.mods[n]
		if !ok {
			continue
		}
		m.st.NetAllCents, m.st.RevertsInRow = p.NetAllCents, p.RevertsInRow
		if p.Day == today {
			m.st.Day, m.st.NetDayCents, m.st.GasDayCents = p.Day, p.NetDayCents, p.GasDayCents
		}
		if p.Killed {
			m.killed, m.st.Killed, m.st.KillReason = true, true, p.KillReason
		}
	}
	return nil
}
