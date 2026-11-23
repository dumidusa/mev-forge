package clmm

import (
	"context"
	"errors"
	"testing"

	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/holiman/uint256"
)

const bookPool = "0x00000000000000000000000000000000000000bb"

// the "chain": the asym hand pool of clmm_test.go, served by fakePool (load_test.go); tests change it like
// blocks would, and give the Book the matching logs
func chainPool() *fakePool {
	s := asym(-1, 1)
	slot0 := append(append(word32(0), word32(37)...), make([]byte, 5*32)...)
	sp := s.SqrtPriceX96.Bytes32()
	copy(slot0[:32], sp[:])
	return &fakePool{slot0: slot0, liq: word32(1e18), fee: word32(500), ts: word32(1),
		bitmap: map[int][]byte{-2: setBits(212), -1: setBits(236), 0: setBits(90), 1: setBits(44)},
		net:    map[int]int64{-300: 5e17, -20: 5e17, 90: -4e17, 300: -6e17}}
}

func (f *fakePool) setSlot0(sp *uint256.Int, tick int, liq uint64) {
	f.slot0 = append(append(u256Word(sp), word32(tick)...), make([]byte, 5*32)...)
	f.liq = word32(int(liq))
}

type logsByHash map[string][]eth.Log

func (m logsByHash) get(_ context.Context, hash string, _ []string) ([]eth.Log, error) {
	return m[hash], nil
}

func hdr(n uint64, hash, parent string) chain.Header {
	return chain.Header{Number: n, Hash: hash, Parent: parent}
}

func newBook(f *fakePool, logs logsByHash) *Book {
	return &Book{RPC: f, Multicall: "0x00000000000000000000000000000000000000aa", Span: 1, FeeEvery: 1000, Logs: logs.get}
}

func TestBookFollowsSwapsAndMints(t *testing.T) {
	ctx := context.Background()
	f := chainPool()
	logs := logsByHash{}
	b := newBook(f, logs)
	b.Span = 2 // words -2..2: the swap to tick 266 (word 1) stays inside, no re-centring
	if err := b.Add(ctx, bookPool); err == nil {
		t.Fatal("no head yet")
	}
	b.Start(hdr(10, "h10", "h9"))
	if err := b.Add(ctx, bookPool); err != nil {
		t.Fatal(err)
	}
	q0, at, err := b.Quote(bookPool, uint256.NewInt(8e15), false)
	if err != nil || at != 10 || q0.Out.Dec() != "7884915514390090" {
		t.Fatalf("hand quote of clmm_test.go: %+v %d %v", q0, at, err)
	}
	// block 11: that same swap happens on chain (Swap log = its end state), then a mint [250, 400] x 2e17
	// below the new tick 266 -> active liquidity 6e17 + 2e17
	logs["h11"] = []eth.Log{swapLog(bookPool, q0.SqrtAfter, q0.LiqAfter.Uint64(), q0.TickAfter), mintLog(bookPool, 250, 400, 2e17)}
	logs["h11"][0].LogIndex, logs["h11"][1].LogIndex = 4, 9
	if err := b.ApplyBlock(ctx, hdr(11, "h11", "h10")); err != nil {
		t.Fatal(err)
	}
	s := b.Snapshot(bookPool)
	if s.Tick != 266 || s.Liquidity.Uint64() != 8e17 || b.Stats.Swaps != 1 || b.Stats.Mints != 1 || b.Stats.Reloads != 0 {
		t.Fatalf("tick %d L %s stats %+v", s.Tick, s.Liquidity.Dec(), b.Stats)
	}
	// the chain agrees: same state -> Drift is empty
	f.setSlot0(q0.SqrtAfter, 266, 8e17)
	f.bitmap[0] = setBits(90, 250)
	f.net[250], f.grossOf = 2e17, map[int]int64{250: 2e17}
	f.bitmap[1] = setBits(44, 144) // 400 = word 1 bit 144
	f.net[400], f.grossOf[400] = -2e17, 2e17
	d, n, err := b.Drift(ctx)
	if err != nil || n != 1 || len(d) != 0 {
		t.Fatalf("drift %v %d %v", d, n, err)
	}
	if b.Has(bookPool) != true || len(b.Pools()) != 1 || b.Block() != 11 {
		t.Fatal("book bookkeeping")
	}
	// At: exact head, or (newer) a recent block of the same chain; never an unknown hash
	if _, ok := b.At("h11", false); !ok {
		t.Fatal("head")
	}
	if _, ok := b.At("h10", false); ok {
		t.Fatal("an older block is not exact")
	}
	if n, ok := b.At("H10", true); !ok || n != 11 {
		t.Fatal("older block with newer allowed (hash case does not matter)")
	}
	if _, ok := b.At("h99", true); ok {
		t.Fatal("unknown hash (the book lags or another fork)")
	}
	// a duplicate head is a no-op
	if err := b.ApplyBlock(ctx, hdr(11, "h11", "h10")); err != nil || b.Stats.Blocks != 1 {
		t.Fatal("duplicate")
	}
}

func TestBookReloads(t *testing.T) {
	ctx := context.Background()
	f := chainPool()
	logs := logsByHash{}
	b := newBook(f, logs)
	b.Start(hdr(10, "h10", "h9"))
	if err := b.Add(ctx, bookPool); err != nil {
		t.Fatal(err)
	}
	// 1. a log that does not fit (burn more than tick -20 holds): reloaded from the chain at that block
	logs["h11"] = []eth.Log{burnLog(bookPool, -20, 90, 9e17)}
	if err := b.ApplyBlock(ctx, hdr(11, "h11", "h10")); err != nil {
		t.Fatal(err)
	}
	if b.Stats.ReloadBad != 1 || b.Snapshot(bookPool) == nil {
		t.Fatalf("bad log -> reload: %+v", b.Stats)
	}
	// 2. a gap (block 13 after 11): every pool reloads at 13
	if err := b.ApplyBlock(ctx, hdr(13, "h13", "h12")); err != nil || b.Stats.Gaps != 1 || b.Stats.ReloadDirty != 1 {
		t.Fatalf("gap: %v %+v", err, b.Stats)
	}
	// 3. a reorg: block 14 had a swap; it is reverted -> the pool is stale until the new block 14 reloads it
	r, _ := SqrtRatioAtTick(40)
	logs["h14"] = []eth.Log{swapLog(bookPool, r, 1e18, 40)}
	if err := b.ApplyBlock(ctx, hdr(14, "h14", "h13")); err != nil {
		t.Fatal(err)
	}
	b.Revert([]chain.Header{hdr(14, "h14", "h13")})
	if _, _, err := b.Quote(bookPool, uint256.NewInt(1e12), true); !errors.Is(err, ErrStale) {
		t.Fatalf("a reorged pool must not quote: %v", err)
	}
	if b.Block() != 13 {
		t.Fatalf("head after revert %d", b.Block())
	}
	if err := b.ApplyBlock(ctx, hdr(14, "h14b", "h13")); err != nil || b.Stats.ReloadDirty != 2 {
		t.Fatalf("new 14: %v %+v", err, b.Stats)
	}
	if s := b.Snapshot(bookPool); s == nil || s.Tick != 37 {
		t.Fatal("reloaded from the chain (tick 37), not the reorged swap (40)")
	}
	// 4. the price moves 1 word (span 1): still exact, but re-centred by a reload
	r, _ = SqrtRatioAtTick(270)
	logs["h15"] = []eth.Log{swapLog(bookPool, r, 6e17, 270)}
	if err := b.ApplyBlock(ctx, hdr(15, "h15", "h14b")); err != nil || b.Stats.ReloadEdge != 1 {
		t.Fatalf("edge: %v %+v", err, b.Stats)
	}
	// 5. fee re-read: Slipstream fees change with no pool event
	b.FeeEvery = 16
	f.fee = word32(300)
	if err := b.ApplyBlock(ctx, hdr(16, "h16", "h15")); err != nil || b.Stats.FeeChanges != 1 {
		t.Fatalf("fee: %v %+v", err, b.Stats)
	}
	if s := b.Snapshot(bookPool); s.FeePips != 300 {
		t.Fatal(s.FeePips)
	}
	if _, _, err := b.Quote("0x01", uint256.NewInt(1), true); !errors.Is(err, ErrUnknownPool) {
		t.Fatal("unknown pool")
	}
}

// ApplyLogs with logs someone else fetched: a pool that fetch did not ask for is reloaded, never assumed quiet
func TestBookApplyLogsCovered(t *testing.T) {
	ctx := context.Background()
	f := chainPool()
	b := newBook(f, logsByHash{})
	b.Start(hdr(10, "h10", "h9"))
	if err := b.Add(ctx, bookPool); err != nil {
		t.Fatal(err)
	}
	r, _ := SqrtRatioAtTick(40)
	other := eth.Log{Address: "0x00000000000000000000000000000000000000cc", Topics: []string{TopicSwap}} // not a book pool: ignored
	if err := b.ApplyLogs(ctx, hdr(11, "h11", "h10"), []eth.Log{other, swapLog(bookPool, r, 1e18, 40)}, []string{"0x00000000000000000000000000000000000000BB"}); err != nil {
		t.Fatal(err)
	}
	if s := b.Snapshot(bookPool); s == nil || s.Tick != 40 || b.Stats.ReloadDirty != 0 {
		t.Fatalf("covered (any case): applied, no reload: %+v", b.Stats)
	}
	if err := b.ApplyLogs(ctx, hdr(12, "h12", "h11"), nil, nil); err != nil || b.Stats.ReloadDirty != 1 {
		t.Fatalf("not covered -> reloaded at 12: %v %+v", err, b.Stats)
	}
	if s := b.Snapshot(bookPool); s == nil || s.Tick != 37 {
		t.Fatal("the reload reads the chain (tick 37)")
	}
}

// a pool added while the book moved on is never served from its older block
func TestBookAddRace(t *testing.T) {
	ctx := context.Background()
	f := chainPool()
	b := newBook(f, logsByHash{})
	b.Start(hdr(10, "h10", "h9"))
	// simulate: the load started at 10, the block loop applied 11 meanwhile
	b.RPC = &slowRPC{fakePool: f, during: func() { b.mu.Lock(); b.block, b.hash = 11, "h11"; b.mu.Unlock() }}
	if err := b.Add(ctx, bookPool); err != nil {
		t.Fatal(err)
	}
	if _, _, err := b.Quote(bookPool, uint256.NewInt(1), true); !errors.Is(err, ErrStale) {
		t.Fatalf("want stale, got %v", err)
	}
	b.RPC = f
	if err := b.ApplyBlock(ctx, hdr(12, "h12", "h11")); err != nil || b.Snapshot(bookPool) == nil {
		t.Fatal(err)
	}
}

type slowRPC struct {
	*fakePool
	during func()
	done   bool
}

func (s *slowRPC) Call(ctx context.Context, m string, p []any, out any) error {
	if !s.done {
		s.done = true
		s.during()
	}
	return s.fakePool.Call(ctx, m, p, out)
}

// Async reloads (the bot): the block loop only queues them; a reload that finishes after the book moved on is
// thrown away (the pool stays dirty and is reloaded at a later block), never served from an older block.
func TestBookAsyncReload(t *testing.T) {
	ctx := context.Background()
	f := chainPool()
	logs := logsByHash{}
	b := newBook(f, logs)
	var jobs []func()
	b.Async = func(j func()) { jobs = append(jobs, j) }
	b.Start(hdr(10, "h10", "h9"))
	if err := b.Add(ctx, bookPool); err != nil {
		t.Fatal(err)
	}
	run := func() {
		js := jobs
		jobs = nil
		for _, j := range js {
			j()
		}
	}
	logs["h11"] = []eth.Log{burnLog(bookPool, -20, 90, 9e17)} // does not fit -> reload
	if err := b.ApplyBlock(ctx, hdr(11, "h11", "h10")); err != nil || len(jobs) != 1 {
		t.Fatalf("one reload queued: %v %d", err, len(jobs))
	}
	if _, _, err := b.Quote(bookPool, uint256.NewInt(1), true); !errors.Is(err, ErrStale) {
		t.Fatal("dirty until the reload lands")
	}
	run()
	if b.Snapshot(bookPool) == nil || b.StatsNow().ReloadBad != 1 {
		t.Fatalf("reload landed: %+v", b.StatsNow())
	}
	logs["h12"] = []eth.Log{burnLog(bookPool, -20, 90, 9e17)}
	if err := b.ApplyBlock(ctx, hdr(12, "h12", "h11")); err != nil || len(jobs) != 1 {
		t.Fatal(err)
	}
	if err := b.ApplyBlock(ctx, hdr(13, "h13", "h12")); err != nil || len(jobs) != 1 {
		t.Fatalf("a pool already reloading is not queued twice: %d jobs", len(jobs))
	}
	run() // the reload read block 12, the book is at 13: thrown away
	if b.Snapshot(bookPool) != nil {
		t.Fatal("a reload from an older block must not be served")
	}
	if err := b.ApplyBlock(ctx, hdr(14, "h14", "h13")); err != nil || len(jobs) != 1 {
		t.Fatal(err)
	}
	run()
	if s := b.Snapshot(bookPool); s == nil || b.StatsNow().Reloads != 2 {
		t.Fatalf("reloaded at 14: %+v", b.StatsNow())
	}
	// fee read in the background, applied only at its own block
	b.FeeEvery = 15
	f.fee = word32(100)
	if err := b.ApplyBlock(ctx, hdr(15, "h15", "h14")); err != nil {
		t.Fatal(err)
	}
	if err := b.ApplyBlock(ctx, hdr(16, "h16", "h15")); err != nil {
		t.Fatal(err)
	}
	run()
	if st := b.StatsNow(); st.FeeFail != 1 || st.FeeChanges != 0 {
		t.Fatalf("a fee read from block 15 is not applied at 16: %+v", st)
	}
}

// Slipstream: the fee can move with no pool event (a dynamic fee module). A live-fee pool reads fee() every block
// and quotes only once this block's fee is read; until then the caller goes to RPC.
func TestBookLiveFee(t *testing.T) {
	ctx := context.Background()
	f := chainPool()
	b := newBook(f, logsByHash{})
	var jobs []func()
	b.Async = func(j func()) { jobs = append(jobs, j) }
	b.Start(hdr(10, "h10", "h9"))
	if err := b.AddPool(ctx, bookPool, true); err != nil {
		t.Fatal(err)
	}
	if _, _, err := b.Quote(bookPool, uint256.NewInt(1e12), true); err != nil {
		t.Fatalf("loaded at 10 with the fee of 10: %v", err)
	}
	f.fee = word32(750) // the fee module moved, no log
	if err := b.ApplyBlock(ctx, hdr(11, "h11", "h10")); err != nil || len(jobs) != 1 {
		t.Fatalf("a fee read is queued every block: %v %d", err, len(jobs))
	}
	if _, _, err := b.Quote(bookPool, uint256.NewInt(1e12), true); !errors.Is(err, ErrStale) || b.Snapshot(bookPool) != nil {
		t.Fatal("block 11's fee is not read yet: no local quote")
	}
	jobs[0]()
	jobs = nil
	q, at, err := b.Quote(bookPool, uint256.NewInt(1e12), true)
	if err != nil || at != 11 || b.Snapshot(bookPool).FeePips != 750 || b.StatsNow().FeeChanges != 1 {
		t.Fatalf("fee read: %+v %d %v %+v", q, at, err, b.StatsNow())
	}
	// prefetch (the bot, when block 12's header arrives): the read lands BEFORE block 12 is applied, is held,
	// and applied with the block -> local quotes right after the block, no extra round trip, no second read
	f.fee = word32(1000)
	b.PrefetchFees(hdr(12, "h12", "h11"))
	jobs[0]()
	jobs = nil
	if s := b.Snapshot(bookPool); s == nil || s.FeePips != 750 {
		t.Fatal("still block 11 with its own fee")
	}
	if err := b.ApplyBlock(ctx, hdr(12, "h12", "h11")); err != nil || len(jobs) != 0 {
		t.Fatalf("prefetched: no second fee read (%d jobs) %v", len(jobs), err)
	}
	if s := b.Snapshot(bookPool); s == nil || s.FeePips != 1000 {
		t.Fatal("block 12 quotes at once with block 12's fee")
	}
	// a fixed-fee pool (Uniswap V3) is never gated
	b2 := newBook(chainPool(), logsByHash{})
	b2.Async = func(j func()) { jobs = append(jobs, j) }
	b2.Start(hdr(10, "h10", "h9"))
	if err := b2.Add(ctx, bookPool); err != nil {
		t.Fatal(err)
	}
	if err := b2.ApplyBlock(ctx, hdr(11, "h11", "h10")); err != nil || len(jobs) != 0 {
		t.Fatalf("no per-block fee read for a fixed-fee pool: %d jobs", len(jobs))
	}
	if _, _, err := b2.Quote(bookPool, uint256.NewInt(1e12), true); err != nil {
		t.Fatal(err)
	}
}

// X9: the overlay of the pending logs quotes exactly what the book quotes once those logs are sealed, and
// building it changes nothing in the book (rollback = drop it).
func TestOverlayEqualsSealed(t *testing.T) {
	ctx := context.Background()
	f := chainPool()
	logs := logsByHash{}
	b := newBook(f, logs)
	b.Span = 2
	b.Start(hdr(10, "h10", "h9"))
	if err := b.Add(ctx, bookPool); err != nil {
		t.Fatal(err)
	}
	before, _, _ := b.Quote(bookPool, uint256.NewInt(1e15), true)
	// the pending block: a big dump (the hand swap of 8e15 token1) then a mint
	s := b.Snapshot(bookPool)
	q0, _ := s.ExactIn(uint256.NewInt(8e15), false)
	pending := []eth.Log{mintLog(bookPool, 250, 400, 2e17), swapLog(bookPool, q0.SqrtAfter, q0.LiqAfter.Uint64(), q0.TickAfter),
		swapLog("0x00000000000000000000000000000000000000ee", q0.SqrtAfter, 1, 1)} // not a book pool: ignored
	pending[0].LogIndex, pending[1].LogIndex = 9, 4 // out of order on purpose
	o := b.Speculate(pending)
	if o.Touched() != 1 || o.Logs != 2 {
		t.Fatalf("touched %d logs %d", o.Touched(), o.Logs)
	}
	spec, err := o.Quote(bookPool, uint256.NewInt(1e15), true)
	if err != nil {
		t.Fatal(err)
	}
	if now, _, _ := b.Quote(bookPool, uint256.NewInt(1e15), true); !now.Out.Eq(before.Out) {
		t.Fatal("Speculate must not change the book")
	}
	if spec.Out.Eq(before.Out) {
		t.Fatal("the pending dump must change the quote")
	}
	logs["h11"] = pending
	if err := b.ApplyBlock(ctx, hdr(11, "h11", "h10")); err != nil {
		t.Fatal(err)
	}
	sealed, _, _ := b.Quote(bookPool, uint256.NewInt(1e15), true)
	if !sealed.Out.Eq(spec.Out) {
		t.Fatalf("pending quote %s != sealed quote %s", spec.Out, sealed.Out)
	}
	if _, err := o.Quote(bookPool, uint256.NewInt(1e15), true); !errors.Is(err, ErrStale) {
		t.Fatal("an overlay of an older sealed block must not quote")
	}
	// a pending log that does not fit -> that pool has no speculative quote (never a guess)
	bad := b.Speculate([]eth.Log{burnLog(bookPool, -20, 90, 9e17)})
	if _, err := bad.Quote(bookPool, uint256.NewInt(1e15), true); !errors.Is(err, ErrStale) {
		t.Fatal(err)
	}
}

// A node whose eth_call ignores the block parameter (Book.Head set): a load holds SOME block up to the head read
// right after it. Inside that window a Swap log (whole new state) is applied, a Mint / Burn (a delta that the
// loaded state may already hold) reloads the pool instead; after the window Mints apply normally.
func TestBookLatestOnlyNode(t *testing.T) {
	ctx := context.Background()
	f := chainPool()
	b := newBook(f, logsByHash{})
	head := uint64(12)
	heads := 0
	b.Head = func(context.Context) (uint64, error) { heads++; return head, nil }
	b.Start(hdr(10, "h10", "h9"))
	if err := b.Add(ctx, bookPool); err != nil || heads != 1 {
		t.Fatalf("add: %v (%d head reads)", err, heads)
	}
	s := b.Snapshot(bookPool)
	if s == nil {
		t.Fatal("a latest-only load is clean at once (its state is at a block >= the book's head)")
	}
	// block 11: a Swap inside the window -> applied (it carries the whole state), no reload
	sw := swapLog(bookPool, &s.SqrtPriceX96, s.Liquidity.Uint64(), s.Tick)
	if err := b.ApplyLogs(ctx, hdr(11, "h11", "h10"), []eth.Log{sw}, []string{bookPool}); err != nil {
		t.Fatal(err)
	}
	if b.Stats.Swaps != 1 || b.Stats.Reloads != 0 {
		t.Fatalf("swap in the window: %+v", b.Stats)
	}
	// block 12: a Mint inside the window -> NOT applied (could be doubled), reloaded; the new window ends at 13
	head = 13
	if err := b.ApplyLogs(ctx, hdr(12, "h12", "h11"), []eth.Log{mintLog(bookPool, 250, 400, 2e17)}, []string{bookPool}); err != nil {
		t.Fatal(err)
	}
	if b.Stats.ReloadUnsure != 1 || b.Stats.Mints != 0 || b.Stats.Reloads != 1 || b.Snapshot(bookPool) == nil {
		t.Fatalf("mint in the window: %+v", b.Stats)
	}
	if b.Snapshot(bookPool).Liquidity.Uint64() != 1e18 {
		t.Fatal("the reload took the chain's state, the Mint was not added on top")
	}
	// block 14 (after the window): a Mint is applied as usual
	if err := b.ApplyLogs(ctx, hdr(13, "h13", "h12"), nil, []string{bookPool}); err != nil {
		t.Fatal(err)
	}
	if err := b.ApplyLogs(ctx, hdr(14, "h14", "h13"), []eth.Log{mintLog(bookPool, -300, 300, 1e17)}, []string{bookPool}); err != nil {
		t.Fatal(err)
	}
	if b.Stats.Mints != 1 || b.Stats.ReloadUnsure != 1 || b.Snapshot(bookPool).Liquidity.Uint64() != 11e17 {
		t.Fatalf("mint after the window: %+v L %s", b.Stats, b.Snapshot(bookPool).Liquidity.Dec())
	}
}
