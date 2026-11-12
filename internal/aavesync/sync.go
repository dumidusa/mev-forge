// Package aavesync keeps a live, exact copy of every Aave V3 borrower.
//
// Unlike Morpho, Aave's events do not carry the scaled amounts, and the
// rounding used to derive them changed between Pool versions (v3.5 made it
// directional). So positions are never computed from event amounts:
//
//	snapshot   read every candidate account at one block (Multicall3)
//	follow     per block: indexes from ReserveDataUpdated (exact values in
//	           the event); every account a log touches is re-read at that
//	           block hash (one eth_call), so it is exact by construction
//	prove      drift check (sample vs chain) + debt sums: for every reserve,
//	           sum of our users' scaled debt == debt token scaledTotalSupply,
//	           which also proves no borrower is missing
package aavesync

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/dumidu/mev-sim/internal/multicall"
	"github.com/dumidu/mev-sim/internal/protocols/aave"
	"github.com/holiman/uint256"
)

type Syncer struct {
	S         *aave.State
	RPC       multicall.Caller                                               // bulk: snapshot, drift check
	Hot       multicall.Caller                                               // new blocks: re-reads (short throttle waits)
	Logs      func(ctx context.Context, blockHash string) ([]eth.Log, error) // logs of Addresses() in one block
	Pool      string
	Provider  string // PoolAddressesProvider
	Multicall string
	Batch     int           // calls per multicall
	Parallel  int           // multicalls in flight
	Timeout   time.Duration // per re-read on a new block (default 3 s)
	Logf      func(format string, a ...any)

	Configurator string // read from the provider by LoadConfigurator
	Stats        Stats
	Touched      []aave.Addr // accounts re-read by recent blocks (newest last, capped)
	BlockTouched []aave.Addr // accounts the last ApplyBlock re-read (the detector re-checks only these between price moves)

	at         chain.Header       // the block the state is at after the last fully applied block (zero = not known)
	dirty      map[aave.Addr]bool // re-read failed: try again on the next block
	needReload bool
	triedID    map[uint16]bool // unknown reserve ids we already reloaded for
}

const maxTouched = 1000

type Stats struct {
	Blocks, Logs, Reverted     int
	Reread, RereadFailed       int // accounts re-read on new blocks; failed re-read rounds
	Reloads                    int // reserve list re-read (configurator / proxy / unknown reserve)
	UnknownBits                int // accounts whose configuration names a reserve id we do not know
	DriftChecked, DriftBad     int
	SumsChecked, SumsBad       int // reserve debt sums compared with scaledTotalSupply
	RereadTime, RereadRequests int64
}

func blockTag(hash string) map[string]any { return map[string]any{"blockHash": hash} }

func (y *Syncer) timeout() time.Duration {
	if y.Timeout > 0 {
		return y.Timeout
	}
	return 3 * time.Second
}

// Addresses is the log filter for new blocks: Pool, provider,
// configurator and every aToken / variable debt token.
func (y *Syncer) Addresses() []string {
	out := []string{strings.ToLower(y.Pool), strings.ToLower(y.Provider)}
	if y.Configurator != "" {
		out = append(out, strings.ToLower(y.Configurator))
	}
	for _, id := range y.S.IDs() {
		r := y.S.ReserveByID(id)
		out = append(out, r.AToken.String(), r.VDebt.String())
	}
	return out
}

// LoadConfigurator reads PoolAddressesProvider.getPoolConfigurator() and
// checks getPool() equals our Pool.
func (y *Syncer) LoadConfigurator(ctx context.Context, rpc multicall.Caller, blockHash string) error {
	res, err := y.run(ctx, rpc, []multicall.Call{
		{Target: y.Provider, Data: append([]byte{}, aave.SelectorGetPool...)},
		{Target: y.Provider, Data: aave.PoolConfiguratorCall()},
	}, blockHash)
	if err != nil {
		return err
	}
	pool, err1 := aave.ParseAddress(res[0].Data)
	conf, err2 := aave.ParseAddress(res[1].Data)
	if err1 != nil || err2 != nil {
		return fmt.Errorf("provider: %v %v", err1, err2)
	}
	if !strings.EqualFold(pool.String(), y.Pool) {
		return fmt.Errorf("provider.getPool() = %s, config says %s", pool, y.Pool)
	}
	y.Configurator = conf.String()
	return nil
}

// ReadReserves reads the full reserve list at one block, and checks that
// each aToken and debt token points back to its asset.
func (y *Syncer) ReadReserves(ctx context.Context, rpc multicall.Caller, blockHash string) ([]aave.Reserve, error) {
	res, err := y.run(ctx, rpc, []multicall.Call{{Target: y.Pool, Data: aave.ReservesListCall()}}, blockHash)
	if err != nil {
		return nil, err
	}
	assets, err := aave.ParseReservesList(res[0].Data)
	if err != nil {
		return nil, err
	}
	calls := make([]multicall.Call, len(assets))
	for i, a := range assets {
		calls[i] = multicall.Call{Target: y.Pool, Data: aave.ReserveDataCall(a)}
	}
	if res, err = y.run(ctx, rpc, calls, blockHash); err != nil {
		return nil, err
	}
	rs := make([]aave.Reserve, len(assets))
	calls = calls[:0]
	for i, a := range assets {
		if rs[i], err = aave.ParseReserveData(res[i].Data, a); err != nil {
			return nil, err
		}
		calls = append(calls, multicall.Call{Target: rs[i].AToken.String(), Data: aave.UnderlyingCall()},
			multicall.Call{Target: rs[i].VDebt.String(), Data: aave.UnderlyingCall()})
	}
	if res, err = y.run(ctx, rpc, calls, blockHash); err != nil {
		return nil, err
	}
	for i, r := range rs {
		for j, tok := range []aave.Addr{r.AToken, r.VDebt} {
			u, err := aave.ParseAddress(res[2*i+j].Data)
			if err != nil || u != r.Asset {
				return nil, fmt.Errorf("token %s of reserve %s: UNDERLYING_ASSET_ADDRESS = %s (%v)", tok, r.Asset, u, err)
			}
		}
	}
	return rs, nil
}

// run is one multicall where every call must succeed.
func (y *Syncer) run(ctx context.Context, rpc multicall.Caller, calls []multicall.Call, blockHash string) ([]multicall.Result, error) {
	res, err := multicall.Do(ctx, rpc, y.Multicall, calls, blockTag(blockHash))
	if err != nil {
		return nil, err
	}
	for i, r := range res {
		if !r.OK {
			return nil, fmt.Errorf("call %d to %s reverted", i, calls[i].Target)
		}
	}
	return res, nil
}

// batch runs calls in chunks, a few chunks in parallel, keeping order.
// Every call must succeed.
func (y *Syncer) batch(ctx context.Context, rpc multicall.Caller, calls []multicall.Call, blockHash string, progress func(done, total int)) ([]multicall.Result, error) {
	size, par := max(y.Batch, 1), max(y.Parallel, 1)
	out := make([]multicall.Result, len(calls))
	var mu sync.Mutex
	var firstErr error
	done := 0
	sem := make(chan struct{}, par)
	var wg sync.WaitGroup
	for from := 0; from < len(calls); from += size {
		to := min(from+size, len(calls))
		sem <- struct{}{}
		wg.Add(1)
		go func(from, to int) {
			defer func() { <-sem; wg.Done() }()
			r, err := y.run(ctx, rpc, calls[from:to], blockHash)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				if firstErr == nil {
					firstErr = fmt.Errorf("multicall %d..%d: %w", from, to, err)
				}
				return
			}
			copy(out[from:to], r)
			done += to - from
			if progress != nil {
				progress(done, len(calls))
			}
		}(from, to)
	}
	wg.Wait()
	return out, firstErr
}

// SumMismatch is one reserve whose debt does not add up.
type SumMismatch struct {
	Asset      aave.Addr
	Ours, Want string // sum of our users' scaled debt, scaledTotalSupply on chain
}

// Snapshot reads the reserves and every candidate account at one block,
// then checks the debt sums.
func (y *Syncer) Snapshot(ctx context.Context, users []aave.Addr, blockHash string, progress func(phase string, done, total int)) ([]SumMismatch, error) {
	if err := y.loadReserves(ctx, blockHash); err != nil {
		return nil, err
	}
	return y.readUsers(ctx, users, blockHash, progress)
}

// loadReserves: configurator + the full reserve list at one block (bulk client).
func (y *Syncer) loadReserves(ctx context.Context, blockHash string) error {
	if err := y.LoadConfigurator(ctx, y.RPC, blockHash); err != nil {
		return err
	}
	rs, err := y.ReadReserves(ctx, y.RPC, blockHash)
	if err != nil {
		return err
	}
	return y.S.ReplaceReserves(rs)
}

// readUsers reads these accounts at one block and stores them (an account whose configuration is zero is
// dropped), then checks the debt sums over the WHOLE state. The full snapshot passes every candidate; a
// restart from the cache passes only the accounts a log touched (Resume).
func (y *Syncer) readUsers(ctx context.Context, users []aave.Addr, blockHash string, progress func(phase string, done, total int)) ([]SumMismatch, error) {
	ids := y.S.IDs()

	// phase 1: configuration + eMode of everyone
	calls := make([]multicall.Call, 0, 2*len(users))
	for _, u := range users {
		calls = append(calls, multicall.Call{Target: y.Pool, Data: aave.UserConfigCall(u)},
			multicall.Call{Target: y.Pool, Data: aave.UserEModeCall(u)})
	}
	p := func(phase string) func(int, int) {
		if progress == nil {
			return nil
		}
		return func(d, t int) { progress(phase, d, t) }
	}
	res, err := y.batch(ctx, y.RPC, calls, blockHash, p("accounts"))
	if err != nil {
		return nil, err
	}
	type acct struct {
		a    aave.Addr
		cfg  uint256.Int
		mode uint8
	}
	var active []acct
	for i, u := range users {
		cfg, err := aave.ParseWord(res[2*i].Data)
		if err != nil {
			return nil, err
		}
		mode, err := aave.ParseEMode(res[2*i+1].Data)
		if err != nil {
			return nil, err
		}
		if !cfg.IsZero() {
			if !y.knownBits(&cfg) {
				y.Stats.UnknownBits++
			}
			active = append(active, acct{u, cfg, mode})
		} else {
			y.S.SetUser(u, aave.User{}) // empty now: not kept (a no-op in a full snapshot, a removal in a resume)
		}
	}

	// phase 2: balances of the reserves each active account uses, plus every
	// debt token's scaledTotalSupply for the sum check (same block)
	calls = calls[:0]
	for _, x := range active {
		for _, id := range ids {
			r := y.S.ReserveByID(id)
			if aave.IsCollateral(&x.cfg, id) {
				calls = append(calls, multicall.Call{Target: r.AToken.String(), Data: aave.ScaledBalanceCall(x.a)})
			}
			if aave.IsBorrowing(&x.cfg, id) {
				calls = append(calls, multicall.Call{Target: r.VDebt.String(), Data: aave.ScaledBalanceCall(x.a)})
			}
		}
	}
	nBal := len(calls)
	for _, id := range ids {
		calls = append(calls, multicall.Call{Target: y.S.ReserveByID(id).VDebt.String(), Data: aave.ScaledTotalSupplyCall()})
	}
	if res, err = y.batch(ctx, y.RPC, calls, blockHash, p("balances")); err != nil {
		return nil, err
	}
	next := 0
	word := func() (uint256.Int, error) { w, err := aave.ParseWord(res[next].Data); next++; return w, err }
	for _, x := range active {
		a, d := map[uint16]uint256.Int{}, map[uint16]uint256.Int{}
		for _, id := range ids {
			if aave.IsCollateral(&x.cfg, id) {
				if a[id], err = word(); err != nil {
					return nil, err
				}
			}
			if aave.IsBorrowing(&x.cfg, id) {
				if d[id], err = word(); err != nil {
					return nil, err
				}
			}
		}
		y.S.SetUser(x.a, aave.BuildUser(x.cfg, x.mode, ids, get(a), get(d)))
	}
	if next != nBal {
		return nil, fmt.Errorf("snapshot: parsed %d balances, sent %d", next, nBal)
	}
	supply := map[uint16]uint256.Int{}
	for _, id := range ids {
		if supply[id], err = word(); err != nil {
			return nil, err
		}
	}
	bad := compareSums(y.S, DebtSums(y.S), supply)
	y.Stats.SumsChecked += len(ids)
	y.Stats.SumsBad += len(bad)
	return bad, nil
}

func get(m map[uint16]uint256.Int) func(uint16) uint256.Int {
	return func(id uint16) uint256.Int { return m[id] }
}

// knownBits is false if the configuration uses a reserve id that is not in
// our reserve list. Those bits stay in Config (so drift still compares
// them) but have no balances; the debt sums show if that ever hides debt.
func (y *Syncer) knownBits(cfg *uint256.Int) bool { return len(y.unknownIDs(cfg)) == 0 }

func (y *Syncer) unknownIDs(cfg *uint256.Int) []uint16 {
	var out []uint16
	for id := uint16(0); id < 128; id++ {
		if (aave.IsBorrowing(cfg, id) || aave.IsCollateral(cfg, id)) && y.S.ReserveByID(id) == nil {
			out = append(out, id)
		}
	}
	return out
}

// DebtSums adds up the scaled debt of all our users, per reserve id.
func DebtSums(s *aave.State) map[uint16]uint256.Int {
	out := map[uint16]uint256.Int{}
	for _, u := range s.Users {
		for _, b := range u.Debt {
			x := out[b.ID]
			x.Add(&x, &b.Scaled)
			out[b.ID] = x
		}
	}
	return out
}

func compareSums(s *aave.State, ours, chainSupply map[uint16]uint256.Int) []SumMismatch {
	var bad []SumMismatch
	for _, id := range s.IDs() {
		a, b := ours[id], chainSupply[id]
		if !a.Eq(&b) {
			bad = append(bad, SumMismatch{s.ReserveByID(id).Asset, a.Dec(), b.Dec()})
		}
	}
	return bad
}

// ApplyBlock applies one canonical block: indexes from ReserveDataUpdated,
// then one re-read of every account the block touched. A failed re-read
// does not stop the bot: those accounts are re-read on the next block (and
// left out of drift checks until then).
func (y *Syncer) ApplyBlock(ctx context.Context, h chain.Header) error {
	logs, err := y.Logs(ctx, h.Hash)
	if err != nil {
		return fmt.Errorf("logs of block %d: %w", h.Number, err)
	}
	y.at = chain.Header{} // in between two blocks until the end of this function
	y.S.BeginBlock(h.Number)
	y.BlockTouched = y.BlockTouched[:0]
	pool, provider, conf := strings.ToLower(y.Pool), strings.ToLower(y.Provider), strings.ToLower(y.Configurator)
	touched := map[aave.Addr]bool{}
	reload := false
	for _, l := range logs {
		y.Stats.Logs++
		t0 := ""
		if len(l.Topics) > 0 {
			t0 = strings.ToLower(l.Topics[0])
		}
		switch addr := strings.ToLower(l.Address); {
		case addr == pool:
			switch t0 {
			case aave.TopicReserveDataUpdated:
				if err := y.S.ApplyReserveDataUpdated(l, h.Timestamp); err != nil {
					reload = true // a new reserve: read the list again
				}
			case aave.TopicUpgraded:
				reload = true
			}
			for _, u := range aave.PoolLogUsers(l) {
				touched[u] = true
			}
		case addr == conf || addr == provider:
			reload = true // reserve config, new reserve, index sync, new configurator...
		default:
			tok, err := aave.ParseAddr(addr)
			if err != nil || y.S.ReserveByToken(tok) == nil {
				continue
			}
			if t0 == aave.TopicUpgraded {
				reload = true
			}
			for _, u := range aave.TransferUsers(l) {
				touched[u] = true
			}
		}
	}
	if reload || y.needReload {
		y.needReload = false
		if err := y.reload(ctx, h.Hash); err != nil {
			return fmt.Errorf("reload reserves at block %d: %w", h.Number, err)
		}
	}
	for u := range y.dirty {
		touched[u] = true
	}
	if len(touched) > 0 {
		list := make([]aave.Addr, 0, len(touched))
		for u := range touched {
			list = append(list, u)
		}
		unknown, err := y.reread(ctx, list, h.Hash)
		if err != nil {
			y.Stats.RereadFailed++
			if y.Logf != nil {
				y.Logf("      aave re-read of %d accounts at block %d failed (%v); trying again on the next block", len(list), h.Number, err)
			}
			if y.dirty == nil {
				y.dirty = map[aave.Addr]bool{}
			}
			for _, u := range list {
				y.dirty[u] = true
			}
		} else {
			y.dirty = nil
			if len(unknown) > 0 { // a reserve we have not loaded: reload on the next block, then re-read them
				y.needReload = true
				y.dirty = map[aave.Addr]bool{}
				for _, u := range unknown {
					y.dirty[u] = true
				}
			}
			y.Stats.Reread += len(list)
			y.BlockTouched = append(y.BlockTouched, list...)
			y.Touched = append(y.Touched, list...)
			if len(y.Touched) > maxTouched {
				y.Touched = y.Touched[len(y.Touched)-maxTouched:]
			}
		}
	}
	y.Stats.Blocks++
	y.at = h
	return nil
}

// Dirty is how many accounts wait for a re-read.
func (y *Syncer) Dirty() int { return len(y.dirty) }

// ExactAt is the block the state is exact at, for a Checkpoint while following. ok is false in between two
// blocks (a failed apply, a reorg undo), while an account waits for a re-read or a reserve reload, and before
// the first applied block (the snapshot block: Restore saved that one already).
func (y *Syncer) ExactAt() (chain.Header, bool) {
	return y.at, y.at.Hash != "" && len(y.dirty) == 0 && !y.needReload
}

func (y *Syncer) reload(ctx context.Context, blockHash string) error {
	var err error
	for try := 0; try < 4 && ctx.Err() == nil; try++ {
		c, cancel := context.WithTimeout(ctx, 3*y.timeout())
		err = y.LoadConfigurator(c, y.Hot, blockHash)
		var rs []aave.Reserve
		if err == nil {
			rs, err = y.ReadReserves(c, y.Hot, blockHash)
		}
		cancel()
		if err == nil {
			y.Stats.Reloads++
			return y.S.ReplaceReserves(rs)
		}
	}
	return err
}

// userCalls: configuration, eMode, then (aToken, debt token)
// scaledBalanceOf for every reserve id in ids.
func (y *Syncer) userCalls(calls []multicall.Call, u aave.Addr, ids []uint16) []multicall.Call {
	calls = append(calls, multicall.Call{Target: y.Pool, Data: aave.UserConfigCall(u)},
		multicall.Call{Target: y.Pool, Data: aave.UserEModeCall(u)})
	for _, id := range ids {
		r := y.S.ReserveByID(id)
		bal := aave.ScaledBalanceCall(u)
		calls = append(calls, multicall.Call{Target: r.AToken.String(), Data: bal},
			multicall.Call{Target: r.VDebt.String(), Data: bal})
	}
	return calls
}

// parseUser reads what userCalls asked for, starting at res[0].
func parseUser(res []multicall.Result, ids []uint16) (aave.User, error) {
	cfg, err := aave.ParseWord(res[0].Data)
	if err != nil {
		return aave.User{}, err
	}
	mode, err := aave.ParseEMode(res[1].Data)
	if err != nil {
		return aave.User{}, err
	}
	a, d := map[uint16]uint256.Int{}, map[uint16]uint256.Int{}
	for i, id := range ids {
		if a[id], err = aave.ParseWord(res[2+2*i].Data); err != nil {
			return aave.User{}, err
		}
		if d[id], err = aave.ParseWord(res[3+2*i].Data); err != nil {
			return aave.User{}, err
		}
	}
	return aave.BuildUser(cfg, mode, ids, get(a), get(d)), nil
}

// reread reads the accounts at one block with the hot client and stores them.
// It returns the accounts that name a reserve id we do not know yet: the
// caller re-reads them after the next reserve reload.
func (y *Syncer) reread(ctx context.Context, users []aave.Addr, blockHash string) ([]aave.Addr, error) {
	ids := y.S.IDs()
	per := 2 + 2*len(ids)
	calls := make([]multicall.Call, 0, per*len(users))
	for _, u := range users {
		calls = y.userCalls(calls, u, ids)
	}
	c, cancel := context.WithTimeout(ctx, y.timeout())
	defer cancel()
	t0 := time.Now()
	res, err := y.batch(c, y.Hot, calls, blockHash, nil)
	y.Stats.RereadTime += int64(time.Since(t0))
	y.Stats.RereadRequests++
	if err != nil {
		return nil, err
	}
	parsed := make([]aave.User, len(users))
	var unknown []aave.Addr
	for i := range users {
		if parsed[i], err = parseUser(res[i*per:], ids); err != nil {
			return nil, err
		}
		for _, id := range y.unknownIDs(&parsed[i].Config) {
			y.Stats.UnknownBits++
			if !y.triedID[id] { // reload once per unknown id, not on every block
				if y.triedID == nil {
					y.triedID = map[uint16]bool{}
				}
				y.triedID[id] = true
				unknown = append(unknown, users[i])
			}
		}
	}
	for i, u := range users { // store only when all parsed: all or nothing
		y.S.SetUser(u, parsed[i])
	}
	return unknown, nil
}

// Revert undoes reorged blocks (newest first, as chain.Change gives them).
func (y *Syncer) Revert(hs []chain.Header) {
	if len(hs) > 0 {
		y.at = chain.Header{} // back at the fork point: known again after the next applied block
	}
	for _, h := range hs {
		y.S.Revert(h.Number)
		y.Stats.Reverted++
	}
}

// Mismatch is one difference between our copy and the chain.
type Mismatch struct {
	What       string
	Ours, Want string
}

// DriftJob is a drift check split in two, like morphosync: PrepareDrift
// copies our values on the main loop; Run does the RPC + compare and may
// run in another goroutine.
type DriftJob struct {
	y         *Syncer
	blockHash string
	ids       []uint16
	reserves  []aave.Reserve
	tokens    map[uint16]aave.Reserve
	users     []aave.Addr
	ours      []*aave.User // nil = not in our state
	sums      map[uint16]uint256.Int
	pool      string
}

// PrepareDrift copies the sampled users (minus any waiting for a re-read),
// all reserves and (when no account waits) the debt sums.
func (y *Syncer) PrepareDrift(sample []aave.Addr, blockHash string) *DriftJob {
	var users []aave.Addr
	for _, u := range sample {
		if !y.dirty[u] {
			users = append(users, u)
		}
	}
	j := &DriftJob{y: y, blockHash: blockHash, ids: y.S.IDs(), users: users, tokens: map[uint16]aave.Reserve{}, pool: y.Pool}
	for _, id := range j.ids {
		r := *y.S.ReserveByID(id)
		j.reserves = append(j.reserves, r)
		j.tokens[id] = r
	}
	for _, u := range users {
		var c *aave.User
		if x := y.S.Users[u]; x != nil {
			cp := *x
			cp.Coll = append([]aave.Bal(nil), x.Coll...)
			cp.Debt = append([]aave.Bal(nil), x.Debt...)
			c = &cp
		}
		j.ours = append(j.ours, c)
	}
	if len(y.dirty) == 0 {
		j.sums = DebtSums(y.S)
	}
	return j
}

func (j *DriftJob) Users() int { return len(j.users) }

// SumsChecked is how many reserve sums the job compares (0 if skipped).
func (j *DriftJob) SumsChecked() int {
	if j.sums == nil {
		return 0
	}
	return len(j.ids)
}

// DriftResult: user/reserve mismatches and debt-sum mismatches.
type DriftResult struct {
	Bad     []Mismatch
	SumsBad []SumMismatch
}

func (j *DriftJob) Run(ctx context.Context) (DriftResult, error) {
	y := j.y
	var calls []multicall.Call
	for _, r := range j.reserves {
		calls = append(calls, multicall.Call{Target: j.pool, Data: aave.ReserveDataCall(r.Asset)},
			multicall.Call{Target: r.VDebt.String(), Data: aave.ScaledTotalSupplyCall()})
	}
	nRes := len(calls)
	per := 2 + 2*len(j.ids)
	for _, u := range j.users {
		calls = append(calls, multicall.Call{Target: j.pool, Data: aave.UserConfigCall(u)},
			multicall.Call{Target: j.pool, Data: aave.UserEModeCall(u)})
		for _, id := range j.ids {
			r := j.tokens[id]
			bal := aave.ScaledBalanceCall(u)
			calls = append(calls, multicall.Call{Target: r.AToken.String(), Data: bal},
				multicall.Call{Target: r.VDebt.String(), Data: bal})
		}
	}
	res, err := y.batch(ctx, y.RPC, calls, j.blockHash, nil)
	if err != nil {
		return DriftResult{}, err
	}
	var out DriftResult
	supply := map[uint16]uint256.Int{}
	for i, ours := range j.reserves {
		chainR, err := aave.ParseReserveData(res[2*i].Data, ours.Asset)
		if err != nil {
			return out, err
		}
		if supply[ours.ID], err = aave.ParseWord(res[2*i+1].Data); err != nil {
			return out, err
		}
		for _, f := range []struct {
			n    string
			a, b string
		}{
			{"id", fmt.Sprint(ours.ID), fmt.Sprint(chainR.ID)},
			{"configuration", ours.Config.Hex(), chainR.Config.Hex()},
			{"liquidityIndex", ours.LiquidityIndex.Dec(), chainR.LiquidityIndex.Dec()},
			{"variableBorrowIndex", ours.VariableBorrowIndex.Dec(), chainR.VariableBorrowIndex.Dec()},
			{"liquidityRate", ours.LiquidityRate.Dec(), chainR.LiquidityRate.Dec()},
			{"variableBorrowRate", ours.VariableBorrowRate.Dec(), chainR.VariableBorrowRate.Dec()},
			{"lastUpdateTimestamp", fmt.Sprint(ours.LastUpdate), fmt.Sprint(chainR.LastUpdate)},
			{"aToken", ours.AToken.String(), chainR.AToken.String()},
			{"variableDebtToken", ours.VDebt.String(), chainR.VDebt.String()},
		} {
			if f.a != f.b {
				out.Bad = append(out.Bad, Mismatch{"reserve " + ours.Asset.String()[:10] + " " + f.n, f.a, f.b})
			}
		}
	}
	for i, u := range j.users {
		chainU, err := parseUser(res[nRes+i*per:], j.ids)
		if err != nil {
			return out, err
		}
		if chainU.Config.IsZero() {
			chainU = aave.User{} // no collateral, no debt: we do not keep it (its eMode does not matter)
		}
		ours := j.ours[i]
		if ours == nil {
			ours = &aave.User{}
		}
		if !ours.Equal(&chainU) {
			out.Bad = append(out.Bad, Mismatch{"user " + u.String(), ours.String(), chainU.String()})
		}
	}
	if j.sums != nil {
		for _, r := range j.reserves {
			a, b := j.sums[r.ID], supply[r.ID]
			if !a.Eq(&b) {
				out.SumsBad = append(out.SumsBad, SumMismatch{r.Asset, a.Dec(), b.Dec()})
			}
		}
	}
	return out, nil
}
