package clmm

// Book keeps many pool snapshots exact block by block from their logs (X5 step 2), so a quote needs no RPC.
//
//   ApplyBlock(h)  logs of block h for every pool -> Apply; reload (at h) the pools that:
//                    - were dirty (bad log, reorg, a gap in the blocks, added while the book moved on)
//                    - drifted near the edge of their loaded bitmap words (coverage, not correctness)
//                  every FeeEvery blocks: one multicall of fee() (Slipstream fees change with no pool event)
//   Quote          read-only, any goroutine; a dirty pool answers ErrStale (the caller falls back to RPC)
//
// ApplyBlock / Revert / Drift are called from ONE goroutine (the block loop); Quote, At and Add from any
// (a pool added while a block is being applied is reloaded at the next block).

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/dumidu/mev-sim/internal/multicall"
	"github.com/holiman/uint256"
)

var (
	ErrUnknownPool = errors.New("clmm: pool not in the book")
	ErrStale       = errors.New("clmm: pool is being reloaded")
)

type BookStats struct {
	Blocks, Logs, Swaps, Mints, Burns, Gaps     int
	Syncs                                       int // Aerodrome V2 Sync logs
	Reloads, ReloadEdge, ReloadBad, ReloadDirty int
	FeeReads, FeeChanges, ReloadFail, FeeFail   int
	ReloadUnsure                                int // latest-only node: a Mint / Burn inside a load's unsure window
}

type poolState struct {
	s         *Snapshot
	center    int  // bitmap word of the price at the last load
	dirty     bool // state unknown until the next reload
	reloading bool
	// liveFee: the fee can change with no pool event (Slipstream fee modules: a dynamic fee moved 250 -> 375 -> 250
	// pips in 120 blocks, 2026-10-31). fee() is read every block; the pool quotes only when feeAt == the head.
	liveFee bool
	feeAt   uint64
	v2      *V2Pool // an Aerodrome V2 pool instead of a CL snapshot (s == nil)
	// unsureTo (latest-only node, Book.Head set): the load answered at "latest", so the state is at SOME block in
	// [the book's head at load time, unsureTo]. Until the book passes unsureTo a Mint / Burn of this pool may already
	// be inside the state (applying it again would double it): reload instead. Swap / Sync logs carry the whole new
	// state (price, liquidity, tick / reserves), so applying one again is exact.
	unsureTo uint64
}

type Book struct {
	RPC       multicall.Caller
	Multicall string
	Span      int    // bitmap words each side (0 = 3)
	FeeEvery  uint64 // re-read fee() every N blocks (0 = 30)
	Logs      func(ctx context.Context, blockHash string, addrs []string) ([]eth.Log, error)
	// BlockRef: the eth_call block parameter for state at h (nil = {"blockHash": h.Hash}, reorg-safe). HyperEVM's
	// range mode passes the block NUMBER (its blocks are applied from ranged getLogs: no per-block header fetch).
	BlockRef func(h chain.Header) any
	// Head marks a node whose eth_call IGNORES the block parameter and answers at "latest" (rpc.hyperliquid.xyz,
	// OBSERVED 2026-11-23: slot0 at a past number or block hash = today's slot0). Each load then reads the head right
	// after it (unsureTo, see poolState) and a reload is accepted at any later book block. nil = a normal node.
	Head func(ctx context.Context) (uint64, error)
	// Async runs reloads and fee reads (RPC, 0.3-1 s each). nil = inline (tests, the live check); the bot passes
	// a goroutine so the block loop never waits. A result is used only if the book is still at the block it read.
	Async func(f func())

	mu      sync.RWMutex
	pools   map[string]*poolState
	block   uint64
	hash    string
	touched map[uint64][]string // recent block -> pools that had logs (a reorg reloads them)
	recent  map[string]uint64   // recent applied block hash -> number
	// live fees read before their block was applied (PrefetchFees): block hash -> pool -> fee
	feeAsked   string
	feePending map[string]map[string]uint64
	Stats      BookStats
}

// PrefetchFees starts reading the live (Slipstream) fees at h as soon as its header is known, in parallel with
// the block's logs, so those pools can quote right after the block is applied instead of after one more round trip.
func (b *Book) PrefetchFees(h chain.Header) {
	b.mu.Lock()
	if b.feeAsked == h.Hash || (b.block != 0 && h.Number <= b.block) {
		b.mu.Unlock()
		return
	}
	b.feeAsked = h.Hash
	var fees []string
	for a, p := range b.pools {
		if p.liveFee && !p.dirty && !p.reloading {
			fees = append(fees, a)
		}
	}
	b.mu.Unlock()
	if len(fees) == 0 {
		return
	}
	sort.Strings(fees)
	if job := func() { b.readFees(h, fees) }; b.Async != nil {
		b.Async(job)
	} else {
		job()
	}
}

// loadedTo: after a load in latest-only mode, the newest block the state can include (0 = a normal node)
func (b *Book) loadedTo(ctx context.Context) (uint64, error) {
	if b.Head == nil {
		return 0, nil
	}
	return b.Head(ctx)
}

func (b *Book) ref(h chain.Header) any {
	if b.BlockRef != nil {
		return b.BlockRef(h)
	}
	return map[string]any{"blockHash": h.Hash}
}

func (b *Book) span() int {
	if b.Span <= 0 {
		return 3
	}
	return b.Span
}

func key(pool string) string { return strings.ToLower(pool) }

func wordOf(s *Snapshot) int { return floorDiv(s.Tick, s.TickSpacing) >> 8 }

// Block is the last applied block (0 = none yet).
func (b *Book) Block() uint64 {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.block
}

// Has: the pool is in the book (dirty or not).
func (b *Book) Has(pool string) bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	_, ok := b.pools[key(pool)]
	return ok
}

func (b *Book) Pools() []string {
	b.mu.RLock()
	defer b.mu.RUnlock()
	out := make([]string, 0, len(b.pools))
	for p := range b.pools {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

// Snapshot is a deep copy of one pool (nil if unknown or dirty).
func (b *Book) Snapshot(pool string) *Snapshot {
	b.mu.RLock()
	defer b.mu.RUnlock()
	p := b.pools[key(pool)]
	if p == nil || p.dirty || (p.liveFee && p.feeAt != b.block) || p.s == nil {
		return nil
	}
	return p.s.Clone()
}

// Quote prices one exact-input swap on one pool from the book (no RPC); the block it is exact at comes back too.
func (b *Book) Quote(pool string, amountIn *uint256.Int, zeroForOne bool) (Quote, uint64, error) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	p := b.pools[key(pool)]
	if p == nil {
		return Quote{}, 0, ErrUnknownPool
	}
	if p.dirty || (p.liveFee && p.feeAt != b.block) {
		return Quote{}, 0, ErrStale // reloading, or this block's fee is not read yet
	}
	if p.s == nil {
		return Quote{}, 0, ErrNotV2CL
	}
	q, err := p.s.ExactIn(amountIn, zeroForOne)
	return q, b.block, err
}

// ErrNotV2CL: the pool is of the other kind (Quote on a V2 pool / QuoteV2 on a CL pool).
var ErrNotV2CL = errors.New("clmm: wrong pool kind for this quote")

// QuoteV2 prices one exact-input swap on an Aerodrome V2 pool from the book (no RPC).
func (b *Book) QuoteV2(pool string, amountIn *uint256.Int, zeroForOne bool) (*uint256.Int, uint64, error) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	p := b.pools[key(pool)]
	if p == nil {
		return nil, 0, ErrUnknownPool
	}
	if p.dirty || (p.liveFee && p.feeAt != b.block) {
		return nil, 0, ErrStale
	}
	if p.v2 == nil {
		return nil, 0, ErrNotV2CL
	}
	out, err := p.v2.AmountOut(amountIn, zeroForOne)
	return out, b.block, err
}

// V2Snapshot is a copy of one V2 pool (nil if unknown, dirty or its fee is not read for this block).
func (b *Book) V2Snapshot(pool string) *V2Pool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	p := b.pools[key(pool)]
	if p == nil || p.dirty || p.v2 == nil || (p.liveFee && p.feeAt != b.block) {
		return nil
	}
	c := *p.v2
	return &c
}

// AddV2 loads an Aerodrome V2 pool at the book's head (its fee is read every block: governance can change it).
func (b *Book) AddV2(ctx context.Context, pool string) error {
	b.mu.RLock()
	at, hash := b.block, b.hash
	_, known := b.pools[key(pool)]
	b.mu.RUnlock()
	if known {
		return nil
	}
	if hash == "" {
		return errors.New("clmm: book has no head yet (Start or ApplyBlock first)")
	}
	v, err := LoadV2(ctx, b.RPC, b.Multicall, pool, b.ref(chain.Header{Number: at, Hash: hash}))
	if err != nil {
		return err
	}
	to, err := b.loadedTo(ctx)
	if err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.pools == nil {
		b.pools = map[string]*poolState{}
	}
	b.pools[key(pool)] = &poolState{v2: v, dirty: b.block != at && b.Head == nil, liveFee: true, feeAt: at, unsureTo: to}
	return nil
}

// AddV2Classic loads a Uniswap V2 fork pair at the book's head; feeBps = the fork's fixed fee (never re-read).
func (b *Book) AddV2Classic(ctx context.Context, pool string, feeBps uint64) error {
	b.mu.RLock()
	at, hash := b.block, b.hash
	_, known := b.pools[key(pool)]
	b.mu.RUnlock()
	if known {
		return nil
	}
	if hash == "" {
		return errors.New("clmm: book has no head yet (Start or ApplyBlock first)")
	}
	v, err := LoadV2Classic(ctx, b.RPC, b.Multicall, pool, b.ref(chain.Header{Number: at, Hash: hash}), feeBps)
	if err != nil {
		return err
	}
	to, err := b.loadedTo(ctx)
	if err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.pools == nil {
		b.pools = map[string]*poolState{}
	}
	b.pools[key(pool)] = &poolState{v2: v, dirty: b.block != at && b.Head == nil, feeAt: at, unsureTo: to}
	return nil
}

// Start sets the book's head before the first pool is added (h = the block the pools are loaded at).
func (b *Book) Start(h chain.Header) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.block, b.hash = h.Number, h.Hash
	b.remember(h)
}

func (b *Book) remember(h chain.Header) { // under the write lock
	if b.recent == nil {
		b.recent = map[string]uint64{}
	}
	b.recent[h.Hash] = h.Number
	if len(b.recent) > 128 {
		for k, n := range b.recent {
			if n+64 < h.Number {
				delete(b.recent, k)
			}
		}
	}
}

// At: is the book's state the state at blockHash (head == blockHash), or, with newer, a later block of the same
// chain (blockHash is one of the last ~64 blocks the book applied)? Returns the book's head.
func (b *Book) At(blockHash string, newer bool) (uint64, bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	if strings.EqualFold(blockHash, b.hash) {
		return b.block, true
	}
	n, ok := b.recent[strings.ToLower(blockHash)]
	return b.block, ok && newer && n <= b.block
}

// Add loads a pool whose fee is fixed (Uniswap V3) at the book's head. If the book moved on while it loaded, the
// pool is marked dirty and reloaded at the next block (never served from an older block).
func (b *Book) Add(ctx context.Context, pool string) error { return b.AddPool(ctx, pool, false) }

// AddPool is Add; liveFee = the fee can change without a pool event (every Slipstream pool): read every block.
func (b *Book) AddPool(ctx context.Context, pool string, liveFee bool) error {
	b.mu.RLock()
	at, hash := b.block, b.hash
	_, known := b.pools[key(pool)]
	b.mu.RUnlock()
	if known {
		return nil
	}
	if hash == "" {
		return errors.New("clmm: book has no head yet (Start or ApplyBlock first)")
	}
	s, err := Load(ctx, b.RPC, b.Multicall, pool, b.ref(chain.Header{Number: at, Hash: hash}), b.span())
	if err != nil {
		return err
	}
	to, err := b.loadedTo(ctx)
	if err != nil {
		return err
	}
	s.index()
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.pools == nil {
		b.pools = map[string]*poolState{}
	}
	b.pools[key(pool)] = &poolState{s: s, center: wordOf(s), dirty: b.block != at && b.Head == nil, liveFee: liveFee, feeAt: at, unsureTo: to}
	return nil
}

// ApplyBlock applies one canonical block, fetching its logs with b.Logs (blocks must come in order; a gap
// reloads every pool at h).
func (b *Book) ApplyBlock(ctx context.Context, h chain.Header) error {
	addrs := b.Pools()
	if last := b.Block(); last != 0 && h.Number <= last {
		return nil // already applied (a duplicate head)
	}
	var logs []eth.Log
	if len(addrs) > 0 && !b.isGap(h) {
		var err error
		if logs, err = b.Logs(ctx, h.Hash, addrs); err != nil {
			return fmt.Errorf("clmm: logs of block %d: %w", h.Number, err)
		}
	}
	return b.ApplyLogs(ctx, h, logs, addrs)
}

func (b *Book) isGap(h chain.Header) bool {
	last := b.Block()
	return last != 0 && h.Number != last+1
}

// ApplyLogs applies block h from logs someone else fetched (the bot's one getLogs per block for every protocol):
// covered = the pool addresses that fetch asked for; a book pool not in it is reloaded at h (it was added after
// the fetch, so its logs of h are unknown).
func (b *Book) ApplyLogs(ctx context.Context, h chain.Header, logs []eth.Log, covered []string) error {
	b.mu.RLock()
	last := b.block
	addrs := make([]string, 0, len(b.pools))
	for a := range b.pools {
		addrs = append(addrs, a)
	}
	b.mu.RUnlock()
	if last != 0 && h.Number <= last {
		return nil
	}
	gap := last != 0 && h.Number != last+1
	sort.Strings(addrs)
	logs = append([]eth.Log(nil), logs...)
	sort.SliceStable(logs, func(i, j int) bool { return logs[i].LogIndex < logs[j].LogIndex })

	b.mu.Lock()
	reload := map[string]*int{} // pool -> the stat to count it under
	if gap {
		b.Stats.Gaps++
		for _, a := range addrs {
			b.pools[a].dirty = true
		}
	}
	var touched []string
	seen := map[string]bool{}
	asked := make(map[string]bool, len(covered))
	for _, a := range covered {
		asked[key(a)] = true
	}
	for _, l := range logs {
		a := key(l.Address)
		p := b.pools[a]
		if p == nil || p.dirty || l.Removed {
			continue
		}
		if t0 := strings.ToLower(l.Topics[0]); p.unsureTo != 0 && h.Number <= p.unsureTo && (t0 == TopicMint || t0 == TopicBurn) {
			p.dirty = true // the loaded state may already hold this Mint / Burn: read the pool again
			reload[a] = &b.Stats.ReloadUnsure
			continue
		}
		var changed bool
		var err error
		if p.v2 != nil {
			changed, err = p.v2.Apply(l)
		} else {
			changed, err = p.s.Apply(l)
		}
		if err != nil {
			p.dirty = true
			reload[a] = &b.Stats.ReloadBad
			continue
		}
		if !changed {
			continue
		}
		b.Stats.Logs++
		switch strings.ToLower(l.Topics[0]) {
		case TopicSwap:
			b.Stats.Swaps++
		case TopicMint:
			b.Stats.Mints++
		case TopicSyncV2, TopicSyncClassic:
			b.Stats.Syncs++
		default:
			b.Stats.Burns++
		}
		if !seen[a] {
			seen[a] = true
			touched = append(touched, a)
		}
	}
	for a, p := range b.pools {
		if !asked[a] { // added while this block was fetched: its logs were not asked for
			p.dirty = true
		}
		if p.dirty {
			if reload[a] == nil {
				reload[a] = &b.Stats.ReloadDirty
			}
			continue
		}
		if p.s == nil {
			continue // V2: the reserves are the whole state, nothing to re-centre
		}
		p.s.index()
		if d := wordOf(p.s) - p.center; d >= b.span() || -d >= b.span() {
			reload[a] = &b.Stats.ReloadEdge // still exact; the reload re-centres the loaded words
		}
	}
	b.block, b.hash = h.Number, h.Hash
	b.remember(h)
	b.Stats.Blocks++
	if b.touched == nil {
		b.touched = map[uint64][]string{}
	}
	b.touched[h.Number] = touched
	delete(b.touched, h.Number-64)
	every := b.FeeEvery
	if every == 0 {
		every = 30
	}
	readFees := h.Number%every == 0
	var jobs []func()
	for _, a := range sortedKeys(reload) {
		if p := b.pools[a]; !p.reloading {
			p.reloading = true
			a, stat := a, reload[a]
			jobs = append(jobs, func() { b.reload(a, h, stat) })
		}
	}
	if m := b.feePending[h.Hash]; m != nil { // prefetched fees of this block landed first
		b.setFees(m, h.Number)
	}
	b.feePending = nil
	fees := addrs
	if !readFees { // every block: only the pools whose fee can move with no event (unless prefetched)
		fees = nil
		for _, a := range addrs {
			if p := b.pools[a]; p != nil && p.liveFee && !p.dirty && !p.reloading && b.feeAsked != h.Hash {
				fees = append(fees, a)
			}
		}
	}
	b.feeAsked = h.Hash
	if len(fees) > 0 {
		jobs = append(jobs, func() { b.readFees(h, fees) })
	}
	b.mu.Unlock()
	for _, j := range jobs {
		if b.Async != nil {
			b.Async(j)
		} else {
			j()
		}
	}
	return nil
}

// reload reads pool a at block h and swaps it in if the book is still at h (else it stays dirty: the next
// block reloads it again).
func (b *Book) reload(a string, h chain.Header, stat *int) {
	b.mu.RLock()
	isV2 := b.pools[a] != nil && b.pools[a].v2 != nil
	classic, classicFee := isV2 && b.pools[a].v2.Classic, uint64(0)
	if classic {
		classicFee = b.pools[a].v2.FeeBps
	}
	b.mu.RUnlock()
	var s *Snapshot
	var v *V2Pool
	var err error
	switch {
	case classic:
		v, err = LoadV2Classic(context.Background(), b.RPC, b.Multicall, a, b.ref(h), classicFee)
	case isV2:
		v, err = LoadV2(context.Background(), b.RPC, b.Multicall, a, b.ref(h))
	default:
		s, err = Load(context.Background(), b.RPC, b.Multicall, a, b.ref(h), b.span())
	}
	var to uint64
	if err == nil {
		to, err = b.loadedTo(context.Background())
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	p := b.pools[a]
	p.reloading = false
	switch {
	case err != nil:
		p.dirty = true
		b.Stats.ReloadFail++
	case b.Head == nil && (b.block != h.Number || b.hash != h.Hash):
		p.dirty = true // the book moved on while this loaded
	case b.Head != nil && b.block > h.Number:
		p.dirty = true // latest-only: the book applied blocks during the load; their Mints may be missing or doubled
	case isV2:
		b.pools[a] = &poolState{v2: v, liveFee: !classic, feeAt: h.Number, unsureTo: to}
		b.Stats.Reloads++
		*stat++
	default:
		s.index()
		b.pools[a] = &poolState{s: s, center: wordOf(s), liveFee: p.liveFee, feeAt: h.Number, unsureTo: to}
		b.Stats.Reloads++
		*stat++
	}
}

// StatsNow is a copy of the counters (safe while reloads run in the background).
func (b *Book) StatsNow() BookStats {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.Stats
}

func sortedKeys(m map[string]*int) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func (b *Book) readFees(h chain.Header, addrs []string) {
	b.mu.RLock()
	kept := addrs[:0:0]
	for _, a := range addrs { // a classic V2 pair's fee is fixed in its code: nothing to read
		if p := b.pools[a]; p == nil || p.v2 == nil || !p.v2.Classic {
			kept = append(kept, a)
		}
	}
	addrs = kept
	b.mu.RUnlock()
	if len(addrs) == 0 {
		return
	}
	calls := make([]multicall.Call, len(addrs))
	isV2 := make([]bool, len(addrs))
	b.mu.RLock()
	for i, a := range addrs {
		calls[i] = multicall.Call{Target: a, Data: selFee}
		if p := b.pools[a]; p != nil && p.v2 != nil { // V2: PoolFactory.getFee(pool, stable), out of 10,000
			calls[i] = multicall.Call{Target: p.v2.Factory, Data: p.v2.feeCall(a)}
			isV2[i] = true
		}
	}
	b.mu.RUnlock()
	res, err := multicall.Do(context.Background(), b.RPC, b.Multicall, calls, b.ref(h))
	b.mu.Lock()
	defer b.mu.Unlock()
	if err != nil {
		b.Stats.FeeFail++ // live-fee pools wait for the next block's read
		return
	}
	m := make(map[string]uint64, len(res))
	for i, r := range res {
		f := -1
		if ok32(r, 1) {
			f, _ = smallInt(r.Data[:32])
		}
		if f < 0 || f >= 1_000_000 || (isV2[i] && f >= 10_000) {
			if p := b.pools[addrs[i]]; p != nil {
				p.dirty = true
			}
			continue
		}
		m[addrs[i]] = uint64(f)
	}
	b.Stats.FeeReads++
	switch {
	case b.hash == h.Hash:
		b.setFees(m, h.Number)
	case h.Number > b.block: // landed before its block: applied with it
		if b.feePending == nil {
			b.feePending = map[string]map[string]uint64{}
		}
		b.feePending[h.Hash] = m
	default:
		b.Stats.FeeFail++ // the book moved on (or a reorged block)
	}
}

func (b *Book) setFees(m map[string]uint64, at uint64) { // under the write lock
	for a, f := range m {
		p := b.pools[a]
		if p == nil {
			continue
		}
		switch {
		case p.v2 != nil:
			if f != p.v2.FeeBps {
				p.v2.FeeBps = f
				b.Stats.FeeChanges++
			}
		case f != p.s.FeePips:
			p.s.FeePips = f
			b.Stats.FeeChanges++
		}
		p.feeAt = at
	}
}

// Revert undoes reorged blocks (newest first, as chain.Change gives them): the pools they touched are reloaded
// at the next canonical block.
func (b *Book) Revert(hs []chain.Header) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, h := range hs {
		for _, a := range b.touched[h.Number] {
			if p := b.pools[a]; p != nil {
				p.dirty = true
			}
		}
		delete(b.touched, h.Number)
		if h.Number <= b.block {
			b.block, b.hash = h.Number-1, h.Parent
		}
	}
}

// Drift re-loads every clean pool at the book's head and lists what differs (empty map = exact). Call it right
// after ApplyBlock, before the next one.
func (b *Book) Drift(ctx context.Context) (map[string][]string, int, error) {
	b.mu.RLock()
	head := chain.Header{Number: b.block, Hash: b.hash}
	ours := map[string]*Snapshot{}
	oursV2 := map[string]V2Pool{}
	for a, p := range b.pools {
		switch {
		case p.dirty:
		case p.v2 != nil:
			oursV2[a] = *p.v2
		default:
			ours[a] = p.s.Clone()
		}
	}
	b.mu.RUnlock()
	out := map[string][]string{}
	for a, v := range oursV2 {
		var want *V2Pool
		var err error
		if v.Classic {
			want, err = LoadV2Classic(ctx, b.RPC, b.Multicall, a, b.ref(head), v.FeeBps)
		} else {
			want, err = LoadV2(ctx, b.RPC, b.Multicall, a, b.ref(head))
		}
		if err != nil {
			return out, len(ours) + len(oursV2), err
		}
		if !v.R0.Eq(&want.R0) || !v.R1.Eq(&want.R1) || v.FeeBps != want.FeeBps {
			out[a] = []string{fmt.Sprintf("v2 reserves %s/%s fee %d vs %s/%s fee %d", v.R0.Dec(), v.R1.Dec(), v.FeeBps,
				want.R0.Dec(), want.R1.Dec(), want.FeeBps)}
		}
	}
	for a, s := range ours {
		want, err := Load(ctx, b.RPC, b.Multicall, a, b.ref(head), b.span())
		if err != nil {
			return out, len(ours), err
		}
		if d := s.Diff(want); len(d) > 0 {
			out[a] = d
		}
	}
	return out, len(ours) + len(oursV2), nil
}
