package strategy

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"
)

// Limits are one module's safety settings. The zero value is SAFE: off, dry-run, no budget.
type Limits struct {
	Enabled         bool  // OFF by default: a module never runs unless the config turns it on
	Live            bool  // false = dry-run: decide + build, log "would send", never send
	MinNetCents     int64 // skip plans below this NET profit
	MaxSizeCents    int64 // max exposure per tx (0 = nothing allowed)
	MaxGasDayCents  int64 // gas spent per UTC day before the module pauses (0 = nothing allowed)
	MaxLossDayCents int64 // net loss per UTC day that trips the kill switch (0 = first loss trips it)
	MaxRevertsInRow int   // kill switch after this many reverts in a row (0 = first revert trips it)
	// ValidityOnly (W6 small budget): only waiting (validity) plans go out. A normal tx that loses the race
	// still lands and pays its gas; a lost validity tx costs $0.
	ValidityOnly bool
	// RevertGas: gas a LOST race burns (a rival took the position first; Morpho reverts early in our tx).
	// The worst-case gate prices a plan's possible loss at this gas instead of the full GasUnits
	// (2026-11-09: 1,851 plans refused because 600k ASSUMED gas x 15.5 gwei ~ $22 > the $10 loss cap).
	// 0 = the whole gas + tip (old rule). Measured by contracts/test/LostRace.t.sol.
	RevertGas uint64
	// MaxTxGasCents (AUDIT A3, 2026-11-10): a revert at the END of a tx (LowProfit, partial fill) burns the whole
	// gas + tip, not RevertGas. One plan's full gas + tip must stay under this (0 = no limit). It also caps the
	// batch size: a batch of 10 at the floor tip is ~$73 (ESTIMATED)
	MaxTxGasCents int64

	// SizePerBorrower (W6.6b flag 2, OFF by default): a plan that says how big its biggest single borrower is
	// (Plan.MaxBorrowerCents > 0: an SVR batch sized per borrower) is checked on THAT against MaxSizeCents; its
	// total may then reach MaxSizeCents x 32 borrowers (the contract's MAX_BATCH). Every other cap is unchanged:
	// the loss of such a tx is still bounded by its gas + tip (MaxTxGasCents, the worst-case gate).
	SizePerBorrower bool

	// O5: after a revert, every position (Opportunity.Groups) of that tx is skipped for this long, doubled
	// for each further revert of the same position (capped at maxCooldown); a landed tx clears it.
	// 0 = no cooldown (ModuleConfig.Limits gives 10 min by default). A lost validity tx (not included,
	// no gas paid) does not cool: losing a race is not a sign that the position is broken.
	CooldownAfterRevert time.Duration
}

// maxCooldown caps the doubling: a position that keeps reverting is retried at most every 6 h.
const maxCooldown = 6 * time.Hour

// Outcome is what happened to a sent tx (reported by the sender / receipt watcher).
type Outcome struct {
	Landed       bool     // included and succeeded
	Reverted     bool     // included and reverted (we paid gas)
	NetCents     int64    // realised NET (negative = loss), gas included
	GasCostCents int64    // gas + L1 fee actually paid (0 for a validity tx that never landed)
	TipCents     int64    // the priority-fee part of GasCostCents (0 = unknown); a WIN's tip is paid from its profit
	Groups       []string // the plan's positions (Opportunity.Groups, or its Key): the cooldown unit
}

// Decision is one plan's fate, for logs and tests.
type Decision struct {
	Module string
	Key    string
	Action string // "sent", "dry-run", or the reason it was dropped
	Plan   Plan
}

// Stats is a module's P&L and state.
type Stats struct {
	Day                      string
	Detected, Simulated      int
	Sent, DryRun, Dropped    int
	Landed, Reverted, Lost   int
	NetDayCents, GasDayCents int64
	NetAllCents              int64
	RevertsInRow             int
	Killed                   bool
	KillReason               string
	Cooling                  int // positions in a revert cooldown right now (O5)
}

// coolState is one position's revert cooldown.
type coolState struct {
	until   time.Time
	reverts int // reverts in a row of this position
}

type module struct {
	s      Strategy
	lim    Limits
	st     Stats
	killed bool
}

// Runner walks events through every enabled module and enforces the Limits.
type Runner struct {
	mu      sync.Mutex
	mods    map[string]*module
	cool    map[string]*coolState // module + "|" + group -> cooldown (O5)
	order   []string
	sender  Sender
	now     func() time.Time
	onAlert func(module, msg string)

	// StatePath (W5.3): when set, every Record / Reset saves the kill state + P&L there, so a restart
	// never forgets a kill. Call LoadState after Add.
	StatePath string

	// PlanTimeout (census 2026-11-14): each opportunity gets its own time for Simulate -> Build -> send, inside
	// the event's context. One deadline for a whole event let a slow plan use it up: every plan behind it failed
	// "context deadline exceeded" without being tried (1,462 waiting plans in 3 live days). 0 = the event's
	// context alone. Set it before the first Handle.
	PlanTimeout time.Duration
}

// NewRunner: sender may be nil while every module is in dry-run. now / alert may be nil.
func NewRunner(sender Sender, now func() time.Time, alert func(module, msg string)) *Runner {
	if now == nil {
		now = time.Now
	}
	if alert == nil {
		alert = func(string, string) {}
	}
	return &Runner{mods: map[string]*module{}, cool: map[string]*coolState{}, sender: sender, now: now, onAlert: alert}
}

// Add registers a module with its limits. A name can only be added once.
func (r *Runner) Add(s Strategy, lim Limits) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := s.Name()
	if _, ok := r.mods[n]; ok {
		return fmt.Errorf("strategy %q added twice", n)
	}
	if lim.Live && r.sender == nil {
		return fmt.Errorf("strategy %q is live but the runner has no sender", n)
	}
	r.mods[n] = &module{s: s, lim: lim}
	r.order = append(r.order, n)
	sort.Strings(r.order)
	return nil
}

func day(t time.Time) string { return t.UTC().Format("2006-01-02") }

// roll starts a new UTC day: daily budgets reset, a kill stays (only Reset clears it).
func (m *module) roll(today string) {
	if m.st.Day != today {
		m.st.Day, m.st.NetDayCents, m.st.GasDayCents = today, 0, 0
	}
}

// Handle runs one event through every enabled module: Detect -> Simulate -> limits -> Build -> send.
// Modules run one after another; a slow or failing module never blocks the safety checks of another.
func (r *Runner) Handle(ctx context.Context, ev Event) []Decision {
	var out []Decision
	r.mu.Lock()
	names := append([]string(nil), r.order...)
	r.mu.Unlock()
	for _, n := range names {
		r.mu.Lock()
		m := r.mods[n]
		m.roll(day(r.now()))
		on := m.lim.Enabled && !m.killed
		r.mu.Unlock()
		if !on {
			continue
		}
		opps := m.s.Detect(ctx, ev)
		seen := map[string]bool{}
		for _, o := range opps {
			if seen[o.Key] {
				continue
			}
			seen[o.Key] = true
			pctx, cancel := ctx, context.CancelFunc(func() {})
			if r.PlanTimeout > 0 {
				pctx, cancel = context.WithTimeout(ctx, r.PlanTimeout)
			}
			out = append(out, r.one(pctx, m, n, o))
			cancel()
		}
	}
	return out
}

func (r *Runner) one(ctx context.Context, m *module, n string, o Opportunity) Decision {
	d := Decision{Module: n, Key: o.Key, Plan: Plan{Opp: o}} // a drop before Simulate still names the opportunity
	r.mu.Lock()
	m.st.Detected++
	pre := o.EstNetCents < m.lim.MinNetCents
	r.mu.Unlock()
	if pre {
		return r.drop(m, d, "pre-filter: estimate below min profit")
	}
	if why := r.cooling(n, o); why != "" { // before Simulate: a cooling position costs no quotes
		return r.drop(m, d, why)
	}
	p, err := m.s.Simulate(ctx, o)
	r.mu.Lock()
	m.st.Simulated++
	r.mu.Unlock()
	if err != nil {
		return r.drop(m, d, "simulate: "+err.Error())
	}
	d.Plan = p
	if why := r.check(m, p); why != "" {
		return r.drop(m, d, why)
	}
	tx, err := m.s.Build(ctx, p)
	if err != nil {
		return r.drop(m, d, "build: "+err.Error())
	}
	if tx.Deadline == 0 {
		return r.drop(m, d, "build: tx has no deadline")
	}
	r.mu.Lock()
	live := m.lim.Live
	r.mu.Unlock()
	if !live {
		r.mu.Lock()
		m.st.DryRun++
		r.mu.Unlock()
		d.Action = "dry-run"
		return d
	}
	if tx.To == ([20]byte{}) {
		return r.drop(m, d, "build: no contract address (not deployed)")
	}
	if err := r.sender.Send(ctx, n, tx); err != nil {
		return r.drop(m, d, "send: "+err.Error())
	}
	r.mu.Lock()
	m.st.Sent++
	r.mu.Unlock()
	d.Action = "sent"
	return d
}

// check returns why a plan may not go out ("" = ok). Called before Build, so a capped plan costs nothing.
func (r *Runner) check(m *module, p Plan) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case m.killed:
		return "killed: " + m.st.KillReason
	case p.NetCents < m.lim.MinNetCents:
		return fmt.Sprintf("net %d¢ below min %d¢", p.NetCents, m.lim.MinNetCents)
	case m.lim.SizePerBorrower && p.MaxBorrowerCents > 0 && p.MaxBorrowerCents <= p.SizeCents:
		if p.MaxBorrowerCents > m.lim.MaxSizeCents || p.SizeCents > m.lim.MaxSizeCents*maxBatchBorrowers {
			return fmt.Sprintf("size %d¢ (biggest borrower %d¢) above cap %d¢ per borrower", p.SizeCents, p.MaxBorrowerCents, m.lim.MaxSizeCents)
		}
		return r.checkRest(m, p)
	case p.SizeCents > m.lim.MaxSizeCents:
		return fmt.Sprintf("size %d¢ above cap %d¢", p.SizeCents, m.lim.MaxSizeCents)
	}
	return r.checkRest(m, p)
}

// maxBatchBorrowers = Liquidator.MAX_BATCH (liqtx.MaxBatch): the most borrowers one tx can hold.
const maxBatchBorrowers = 32

// checkRest: every limit after the size cap (call with r.mu held).
func (r *Runner) checkRest(m *module, p Plan) string {
	switch {
	case m.lim.ValidityOnly && !p.Waiting:
		return "validity-only: a normal tx can lose gas on a lost race"
	case m.st.GasDayCents+budgetGas(p) > m.lim.MaxGasDayCents:
		return fmt.Sprintf("gas budget: %d¢ spent today + %d¢ > %d¢", m.st.GasDayCents, budgetGas(p), m.lim.MaxGasDayCents)
	case m.lim.MaxTxGasCents > 0 && p.GasCostCents > m.lim.MaxTxGasCents:
		return fmt.Sprintf("tx gas cap: gas and tip if it reverts at the end %d¢ > %d¢", p.GasCostCents, m.lim.MaxTxGasCents)
	case m.lim.MaxLossDayCents > 0 && -m.st.NetDayCents+worstCase(p, m.lim.RevertGas) > m.lim.MaxLossDayCents:
		// worst case = it lands and reverts: gas + tip of the gas a revert burns. That must not break today's
		// loss limit. A winning day raises NetDayCents, so the room for bids grows with profit (W6 scales from profit)
		return fmt.Sprintf("worst case: loss today %d¢ + gas and tip of a revert %d¢ > %d¢", -m.st.NetDayCents,
			worstCase(p, m.lim.RevertGas), m.lim.MaxLossDayCents)
	}
	return ""
}

// MayResend (AUDIT A4-1): may a plan that already passed Handle go out AGAIN now? The validity sender re-parks
// expired and queued plans by itself (same calldata, no new Handle), so without this a module killed by the
// loss limit kept parking until each plan's contract deadline. "" = yes, else the reason: the module's state
// and limits as they are NOW (off / dry-run, killed, day gas and loss limits, size, cooldown of its positions).
func (r *Runner) MayResend(name string, p Plan) string {
	r.mu.Lock()
	m, ok := r.mods[name]
	if !ok {
		r.mu.Unlock()
		return ErrUnknownModule.Error()
	}
	m.roll(day(r.now()))
	on := m.lim.Enabled && m.lim.Live
	r.mu.Unlock()
	if !on {
		return "module is off or dry-run"
	}
	if why := r.check(m, p); why != "" {
		return why
	}
	return r.cooling(name, p.Opp)
}

// worstCase is what a plan loses if it lands and reverts (a lost race): its gas + tip priced at revertGas
// instead of the whole GasUnits (both fees are per gas USED), rounded up. Unknown units or revertGas = 0 or
// above GasUnits -> the whole GasCostCents. ASSUMED: the L1 data fee scales too (on Base it is ~1 % of it).
func worstCase(p Plan, revertGas uint64) int64 {
	if revertGas == 0 || p.GasUnits == 0 || revertGas >= p.GasUnits || p.GasCostCents <= 0 {
		return p.GasCostCents
	}
	num := uint64(p.GasCostCents) * revertGas
	return int64((num + p.GasUnits - 1) / p.GasUnits)
}

// budgetGas is what a plan takes from the daily gas budget before it is sent. A waiting (validity) plan's tip
// is paid only if it lands, and then out of its own profit: only its gas counts (the worst case is checked
// against the loss limit). A normal tx counts gas + tip.
func budgetGas(p Plan) int64 {
	if p.Waiting {
		return p.GasCostCents - p.TipCents
	}
	return p.GasCostCents
}

func groupsOf(groups []string, key string) []string {
	if len(groups) == 0 {
		return []string{key}
	}
	return groups
}

func coolKey(module, group string) string { return module + "|" + group }

// Cooling says whether one position of a module is in its revert cooldown, and for how much longer.
// Modules may ask it in Detect (M1 leaves a cooling borrower out of a batch instead of losing the batch).
func (r *Runner) Cooling(module, group string) (time.Duration, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	c := r.cool[coolKey(module, group)]
	if c == nil {
		return 0, false
	}
	left := c.until.Sub(r.now())
	return left, left > 0
}

// cooling returns the drop reason when any position of o is cooling ("" = none).
func (r *Runner) cooling(module string, o Opportunity) string {
	for _, g := range groupsOf(o.Groups, o.Key) {
		if left, ok := r.Cooling(module, g); ok {
			return fmt.Sprintf("cooldown: %s reverted, retry in %s", g, left.Round(time.Second))
		}
	}
	return ""
}

// noteCooldown books a Record into the cooldowns (call with r.mu held).
func (r *Runner) noteCooldown(module string, base time.Duration, o Outcome) {
	now := r.now()
	switch {
	case o.Reverted && base > 0:
		for _, g := range o.Groups {
			k := coolKey(module, g)
			c := r.cool[k]
			if c == nil {
				c = &coolState{}
				r.cool[k] = c
			}
			c.reverts++
			d := maxCooldown
			if c.reverts <= 16 { // 2^16 x any sane base is far above the cap
				d = min(base<<(c.reverts-1), maxCooldown)
			}
			c.until = now.Add(d)
		}
	case o.Landed:
		for _, g := range o.Groups {
			delete(r.cool, coolKey(module, g))
		}
	}
	if len(r.cool) > 10_000 { // bounded: forget cooldowns that are over
		for k, c := range r.cool {
			if !c.until.After(now) {
				delete(r.cool, k)
			}
		}
	}
}

func (r *Runner) drop(m *module, d Decision, why string) Decision {
	r.mu.Lock()
	m.st.Dropped++
	r.mu.Unlock()
	d.Action = why
	return d
}

// ErrUnknownModule is returned by Record / Reset for a name that was never added.
var ErrUnknownModule = errors.New("unknown strategy module")

// Record books a sent tx's outcome into the module's P&L and trips the kill switch when a limit breaks.
func (r *Runner) Record(name string, o Outcome) error {
	r.mu.Lock()
	m, ok := r.mods[name]
	if !ok {
		r.mu.Unlock()
		return ErrUnknownModule
	}
	m.roll(day(r.now()))
	m.st.NetDayCents += o.NetCents
	m.st.NetAllCents += o.NetCents
	// AUDIT A3 N4 (2026-11-10): a WIN's tip is paid out of its own profit (the same rule as budgetGas before
	// sending); counting it made 2-3 wins a day use up the $40 gas budget and stop M1 on a wave night
	if o.Landed && o.NetCents > 0 && o.TipCents > 0 && o.TipCents <= o.GasCostCents {
		m.st.GasDayCents += o.GasCostCents - o.TipCents
	} else {
		m.st.GasDayCents += o.GasCostCents
	}
	switch {
	case o.Reverted:
		m.st.Reverted++
		m.st.RevertsInRow++
	case o.Landed:
		m.st.Landed++
		m.st.RevertsInRow = 0
	default:
		m.st.Lost++ // not included (validity tx lost the race): no gas, no reset of the revert streak
	}
	r.noteCooldown(name, m.lim.CooldownAfterRevert, o)
	var why string
	switch {
	case m.st.RevertsInRow > m.lim.MaxRevertsInRow:
		why = fmt.Sprintf("%d reverts in a row (limit %d)", m.st.RevertsInRow, m.lim.MaxRevertsInRow)
	case -m.st.NetDayCents > m.lim.MaxLossDayCents:
		why = fmt.Sprintf("loss today %d¢ above limit %d¢", -m.st.NetDayCents, m.lim.MaxLossDayCents)
	}
	trip := why != "" && !m.killed
	if trip {
		m.killed, m.st.Killed, m.st.KillReason = true, true, why
	}
	r.mu.Unlock()
	if trip {
		r.onAlert(name, "KILL SWITCH: "+why)
	}
	r.persist(name)
	return nil
}

func (r *Runner) persist(name string) {
	if r.StatePath == "" {
		return
	}
	if err := r.SaveState(r.StatePath); err != nil {
		r.onAlert(name, "could not save the module state "+r.StatePath+": "+err.Error())
	}
}

// Reset clears a kill (a person decides; the bot never un-kills itself). Saved like a Record.
func (r *Runner) Reset(name string) error {
	r.mu.Lock()
	m, ok := r.mods[name]
	if ok {
		m.killed, m.st.Killed, m.st.KillReason, m.st.RevertsInRow = false, false, "", 0
	}
	r.mu.Unlock()
	if !ok {
		return ErrUnknownModule
	}
	r.persist(name)
	return nil
}

// Stats returns a copy of every module's stats, sorted by name.
func (r *Runner) Stats() map[string]Stats {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[string]Stats, len(r.mods))
	now := r.now()
	for n, m := range r.mods {
		st := m.st
		for k, c := range r.cool {
			if c.until.After(now) && len(k) > len(n) && k[:len(n)+1] == n+"|" {
				st.Cooling++
			}
		}
		out[n] = st
	}
	return out
}
