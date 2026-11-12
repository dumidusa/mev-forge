package aavesync

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/dumidu/mev-sim/internal/protocols/aave"
	"github.com/dumidu/mev-sim/internal/snapcache"
)

// The restart world. Reserves WETH (id 0) and USDC (id 1); cfg bits: id0 coll = 0x2, id1 borrow = 0x4.
//
//	block 100 "0xs" (cached)             block 110 "0xt" (restart)        log in (100, 110]?
//	alice  coll 5,000  debt 3,000        debt 3,500                       Borrow
//	bob    empty                         empty                            -
//	carol  coll 900    debt 400          empty (repaid + withdrew)        Repay, Withdraw
//	erin   coll 50                       coll 20 (sent 30 aWETH to dave)  Transfer
//	dave   -                             coll 30                          Transfer
//	frank  -                             coll 77 debt 10 (new borrower)   Borrow
//	40 quiet borrowers                   unchanged                        -
type restart struct {
	rpc                                  *fakeRPC
	weth, usdc                           aave.Reserve
	alice, bob, carol, dave, erin, frank aave.Addr
	quiet                                []aave.Addr
	candS, candT                         []aave.Addr // discovery list at S, and at T (append-only: + frank)
	s, t                                 *world
	logs                                 []eth.Log
	hS, hT                               chain.Header
	canonical                            map[uint64]string
	logCalls                             int
	logFrom, logTo                       uint64
	logErr                               error
}

func newRestart() *restart {
	r := &restart{weth: reserve(0x11, 0x12, 0x13, 0, 1_000), usdc: reserve(0x21, 0x22, 0x23, 1, 2_000),
		alice: ad(0xa1), bob: ad(0xb0), carol: ad(0xc0), dave: ad(0xd0), erin: ad(0xe0), frank: ad(0xf0),
		hS: chain.Header{Number: 100, Hash: "0xs"}, hT: chain.Header{Number: 110, Hash: "0xt"}}
	pool, provider, conf := ad(0xa0), ad(0xa9), ad(0xaf)
	r.s = &world{list: []aave.Addr{r.weth.Asset, r.usdc.Asset},
		reserves: map[aave.Addr]aave.Reserve{r.weth.Asset: r.weth, r.usdc.Asset: r.usdc},
		accts:    map[aave.Addr]acct{r.alice: {cfg: 0x6, mode: 1}, r.carol: {cfg: 0x6}, r.erin: {cfg: 0x2}},
		bal: map[aave.Addr]map[aave.Addr]uint64{
			r.weth.AToken: {r.alice: 5_000, r.carol: 900, r.erin: 50},
			r.usdc.VDebt:  {r.alice: 3_000, r.carol: 400},
		}}
	for i := 0; i < 40; i++ {
		q := aave.Addr{0x77, byte(i)}
		r.quiet = append(r.quiet, q)
		r.s.accts[q] = acct{cfg: 0x6}
		r.s.bal[r.weth.AToken][q] = 1_000 + uint64(i)
		r.s.bal[r.usdc.VDebt][q] = 100 + uint64(i)
	}
	r.t = r.s.clone()
	r.t.bal[r.usdc.VDebt][r.alice] = 3_500
	delete(r.t.accts, r.carol)
	delete(r.t.bal[r.weth.AToken], r.carol)
	delete(r.t.bal[r.usdc.VDebt], r.carol)
	r.t.bal[r.weth.AToken][r.erin] = 20
	r.t.bal[r.weth.AToken][r.dave] = 30
	r.t.accts[r.dave] = acct{cfg: 0x2}
	r.t.accts[r.frank] = acct{cfg: 0x6}
	r.t.bal[r.weth.AToken][r.frank] = 77
	r.t.bal[r.usdc.VDebt][r.frank] = 10
	zero := aave.Addr{}
	r.logs = []eth.Log{
		{BlockNumber: 101, Address: pool.String(), Topics: []string{aave.TopicBorrow, tp(r.usdc.Asset), tp(r.alice), tp(zero)}},
		{BlockNumber: 103, Address: pool.String(), Topics: []string{aave.TopicRepay, tp(r.usdc.Asset), tp(r.carol), tp(r.carol)}},
		{BlockNumber: 103, Address: pool.String(), Topics: []string{aave.TopicWithdraw, tp(r.weth.Asset), tp(r.carol), tp(r.carol)}},
		{BlockNumber: 105, Address: r.weth.AToken.String(), Topics: []string{aave.TopicTransfer, tp(r.erin), tp(r.dave)}},
		{BlockNumber: 110, Address: pool.String(), Topics: []string{aave.TopicBorrow, tp(r.usdc.Asset), tp(r.frank), tp(zero)}},
	}
	r.candS = append([]aave.Addr{r.alice, r.bob, r.carol, r.erin}, r.quiet...)
	r.candT = append(append([]aave.Addr(nil), r.candS...), r.frank)
	r.rpc = &fakeRPC{pool: pool, provider: provider, conf: conf, state: map[string]*world{"0xs": r.s, "0xt": r.t}}
	r.canonical = map[uint64]string{100: "0xs", 110: "0xt"}
	return r
}

func (r *restart) syncer() *Syncer {
	return &Syncer{S: aave.NewState(), RPC: r.rpc, Hot: r.rpc, Pool: r.rpc.pool.String(), Provider: r.rpc.provider.String(),
		Multicall: "0xca11bde05977b3631167028862be2a173976ca11", Batch: 7, Parallel: 2}
}

func (r *restart) src() snapcache.Source {
	return snapcache.Source{
		Canonical: func(_ context.Context, n uint64) (string, error) { return r.canonical[n], nil },
		Logs: func(_ context.Context, from, to uint64, addrs, topics []string, each func(eth.Log)) error {
			r.logCalls++
			r.logFrom, r.logTo = from, to
			if r.logErr != nil {
				return r.logErr
			}
			if len(addrs) != 5 || len(topics) < 10 { // pool + 2 x 2 tokens; every user event + Transfer
				return errors.New("fake: wrong log filter")
			}
			for _, l := range r.logs {
				each(l)
			}
			return nil
		}}
}

func (r *restart) opts(sample int) ResumeOpts {
	return ResumeOpts{ChainID: 8453, Candidates: r.candT, At: r.hT, Src: r.src(), Sample: sample}
}

// cacheAtS: a full snapshot at block 100, saved and read back from disk.
func (r *restart) cacheAtS(t *testing.T) (*Cache, string) {
	t.Helper()
	y := r.syncer()
	if bad, err := y.Snapshot(context.Background(), r.candS, "0xs", nil); err != nil || len(bad) != 0 {
		t.Fatalf("snapshot at S: %v %+v", err, bad)
	}
	path := filepath.Join(t.TempDir(), "aave_positions.json")
	if err := y.Checkpoint(8453, r.hS, r.candS).Save(path); err != nil {
		t.Fatal(err)
	}
	c, err := LoadCache(path)
	if err != nil || c == nil {
		t.Fatalf("load: %v %v", c, err)
	}
	return c, path
}

// sameAsChain: every account of the full snapshot is in got, field for field; got may hold more (accounts a log
// touched that never borrowed), and those must equal the chain too (drift check over ALL of got).
func sameAsChain(t *testing.T, r *restart, got *Syncer, blockHash string, cands []aave.Addr) {
	t.Helper()
	full := r.syncer()
	if bad, err := full.Snapshot(context.Background(), cands, blockHash, nil); err != nil || len(bad) != 0 {
		t.Fatalf("full snapshot: %v %+v", err, bad)
	}
	for a, u := range full.S.Users {
		if g := got.S.Users[a]; g == nil || !g.Equal(u) {
			t.Fatalf("account %s: resumed %v, full snapshot %v", a, g, u)
		}
	}
	var all []aave.Addr
	for a := range got.S.Users {
		all = append(all, a)
	}
	res, err := got.PrepareDrift(all, blockHash).Run(context.Background())
	if err != nil || len(res.Bad) != 0 || len(res.SumsBad) != 0 {
		t.Fatalf("resumed state differs from the chain: %v %+v", err, res)
	}
	if len(got.S.Reserves) != len(full.S.Reserves) || got.Configurator != full.Configurator {
		t.Fatalf("reserves %d/%d configurator %s/%s", len(got.S.Reserves), len(full.S.Reserves), got.Configurator, full.Configurator)
	}
}

func TestResumeIsExactAndCheaper(t *testing.T) {
	r := newRestart()
	c, _ := r.cacheAtS(t)
	if c.Block != 100 || c.Hash != "0xs" || len(c.Users) != 43 || c.Candidates != 44 {
		t.Fatalf("cache: block %d %s, %d users, %d candidates", c.Block, c.Hash, len(c.Users), c.Candidates)
	}

	y := r.syncer()
	before := r.rpc.subcalls.Load()
	info, err := y.Resume(context.Background(), c, r.opts(5), nil)
	if err != nil {
		t.Fatal(err)
	}
	resumeCalls := r.rpc.subcalls.Load() - before
	// touched = alice, carol, erin, dave, frank (5 logs; frank is also the new candidate)
	if info.FromBlock != 100 || info.Blocks != 10 || info.Logs != 5 || info.Reread != 5 || info.Sampled != 5 {
		t.Fatalf("info %+v", info)
	}
	if r.logCalls != 1 || r.logFrom != 101 || r.logTo != 110 {
		t.Fatalf("logs asked %d times for %d..%d, want once for 101..110", r.logCalls, r.logFrom, r.logTo)
	}
	if u := y.S.Users[r.alice]; u == nil || u.String() != "cfg 0x6 emode 1 coll [0:5000] debt [1:3500]" {
		t.Fatalf("alice %v", u)
	}
	if _, ok := y.S.Users[r.carol]; ok {
		t.Fatal("carol repaid and withdrew: must be gone")
	}
	if u := y.S.Users[r.dave]; u == nil || u.String() != "cfg 0x2 emode 0 coll [0:30] debt []" {
		t.Fatalf("dave %v", u)
	}
	if len(y.S.Users) != 44 { // alice, erin, dave, frank + 40 quiet
		t.Fatalf("%d users", len(y.S.Users))
	}
	sameAsChain(t, r, y, "0xt", r.candT)

	before = r.rpc.subcalls.Load()
	full := r.syncer()
	if _, err := full.Snapshot(context.Background(), r.candT, "0xt", nil); err != nil {
		t.Fatal(err)
	}
	fullCalls := r.rpc.subcalls.Load() - before
	if resumeCalls*2 >= fullCalls {
		t.Fatalf("resume made %d view calls, the full snapshot %d: not cheaper", resumeCalls, fullCalls)
	}
}

// A cache taken AT the restart block needs no logs at all.
func TestResumeAtTheSameBlock(t *testing.T) {
	r := newRestart()
	c, _ := r.cacheAtS(t)
	y := r.syncer()
	o := r.opts(50)
	o.At, o.Candidates = r.hS, r.candS
	info, err := y.Resume(context.Background(), c, o, nil)
	if err != nil || r.logCalls != 0 || info.Reread != 0 || info.Sampled != 43 {
		t.Fatalf("%v, %d log calls, %+v", err, r.logCalls, info)
	}
	sameAsChain(t, r, y, "0xs", r.candS)
}

func TestResumeRefusesWhatItCannotProve(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name   string
		change func(r *restart, c *Cache, o *ResumeOpts)
		want   error
	}{
		{"debt changed with no log (debt sums)", func(r *restart, c *Cache, o *ResumeOpts) {
			r.t.bal[r.usdc.VDebt][r.quiet[7]] = 999
			o.Sample = 0 // the sums alone must catch it
		}, snapcache.ErrMismatch},
		{"collateral changed with no log (sample)", func(r *restart, c *Cache, o *ResumeOpts) {
			r.t.bal[r.weth.AToken][r.quiet[3]] = 1
			o.Sample = 1000
		}, snapcache.ErrMismatch},
		{"a missed log (sample)", func(r *restart, c *Cache, o *ResumeOpts) {
			r.logs = r.logs[:3] // erin -> dave transfer not delivered
			o.Sample = 1000
		}, snapcache.ErrMismatch},
		{"cache block was reorged out", func(r *restart, c *Cache, o *ResumeOpts) { r.canonical[100] = "0xother" }, snapcache.ErrStale},
		{"cache is ahead of the restart block", func(r *restart, c *Cache, o *ResumeOpts) { c.Block = 111 }, snapcache.ErrStale},
		{"another chain", func(r *restart, c *Cache, o *ResumeOpts) { o.ChainID = 1 }, snapcache.ErrStale},
		{"another pool", func(r *restart, c *Cache, o *ResumeOpts) { c.Pool = ad(0x01).String() }, snapcache.ErrStale},
		{"older file format", func(r *restart, c *Cache, o *ResumeOpts) { c.Version = 0 }, snapcache.ErrStale},
		{"discovery list was rebuilt", func(r *restart, c *Cache, o *ResumeOpts) {
			o.Candidates = append([]aave.Addr{r.frank}, r.candS...)
		}, snapcache.ErrStale},
		{"discovery list is shorter than the cache", func(r *restart, c *Cache, o *ResumeOpts) { o.Candidates = r.candS[:10] }, snapcache.ErrStale},
		{"a reserve was listed since", func(r *restart, c *Cache, o *ResumeOpts) {
			cb := reserve(0x31, 0x32, 0x33, 2, 3_000)
			r.t.list = append(r.t.list, cb.Asset)
			r.t.reserves[cb.Asset] = cb
		}, snapcache.ErrStale},
		{"too much changed (cheaper to snapshot)", func(r *restart, c *Cache, o *ResumeOpts) {
			for _, q := range r.quiet {
				r.logs = append(r.logs, eth.Log{Address: r.usdc.VDebt.String(), Topics: []string{aave.TopicTransfer, tp(aave.Addr{}), tp(q)}})
			}
		}, snapcache.ErrStale},
		{"a corrupt balance in the file", func(r *restart, c *Cache, o *ResumeOpts) { c.Users[0].Coll[0].Scaled = "0xzz" }, snapcache.ErrStale},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRestart()
			c, _ := r.cacheAtS(t)
			o := r.opts(5)
			tc.change(r, c, &o)
			y := r.syncer()
			if _, err := y.Resume(ctx, c, o, nil); !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
	}
	// the log source failing is an error too (never a silent "nothing changed")
	r := newRestart()
	c, _ := r.cacheAtS(t)
	r.logErr = errors.New("hypersync down")
	if _, err := r.syncer().Resume(ctx, c, r.opts(5), nil); err == nil {
		t.Fatal("a failed log scan must fail the resume")
	}
}

// Restore = what `detect` calls: resume when the cache proves itself, the full snapshot otherwise; the file is
// rewritten at the restart block either way.
func TestRestoreFallsBackToTheFullSnapshot(t *testing.T) {
	ctx := context.Background()

	// no file yet -> full snapshot, cache written
	r := newRestart()
	path := filepath.Join(t.TempDir(), "sub", "aave.json")
	y := r.syncer()
	o := r.opts(5)
	o.At, o.Candidates = r.hS, r.candS
	info, sums, err := y.Restore(ctx, path, o, nil)
	if err != nil || len(sums) != 0 || info.Resumed || info.Why == "" || info.SaveErr != nil {
		t.Fatalf("first start: %v %+v %+v", err, sums, info)
	}
	sameAsChain(t, r, y, "0xs", r.candS)

	// restart -> resumed from that file, file now at block 110
	y = r.syncer()
	info, sums, err = y.Restore(ctx, path, r.opts(5), nil)
	if err != nil || len(sums) != 0 || !info.Resumed || info.Reread != 5 {
		t.Fatalf("restart: %v %+v %+v", err, sums, info)
	}
	sameAsChain(t, r, y, "0xt", r.candT)
	if c, err := LoadCache(path); err != nil || c.Block != 110 || c.Hash != "0xt" || c.Candidates != 45 {
		t.Fatalf("cache after the restart: %+v %v", c, err)
	}

	// the cache is wrong (an account changed with no log) -> full snapshot, still exact, nothing left of the cache
	r = newRestart()
	_, path = r.cacheAtS(t)
	r.t.bal[r.weth.AToken][r.quiet[3]] = 1
	r.t.bal[r.usdc.VDebt][r.quiet[9]] = 5
	y = r.syncer()
	info, sums, err = y.Restore(ctx, path, r.opts(1000), nil)
	if err != nil || len(sums) != 0 || info.Resumed || !errors.Is(info.Refused, snapcache.ErrMismatch) {
		t.Fatalf("wrong cache: %v %+v %+v", err, sums, info)
	}
	sameAsChain(t, r, y, "0xt", r.candT)
	if u := y.S.Users[r.quiet[3]]; u.String() != "cfg 0x6 emode 0 coll [0:1] debt [1:103]" {
		t.Fatalf("quiet[3] after the fallback: %v", u)
	}

	// a broken file never stops the start
	if err := os.WriteFile(path, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	y = r.syncer()
	if info, _, err = y.Restore(ctx, path, r.opts(5), nil); err != nil || info.Resumed || info.Refused == nil {
		t.Fatalf("broken file: %v %+v", err, info)
	}
	sameAsChain(t, r, y, "0xt", r.candT)
	if c, err := LoadCache(path); err != nil || c == nil || c.Block != 110 {
		t.Fatalf("the broken file must be replaced: %+v %v", c, err)
	}

	// a snapshot whose debt sums do not add up is never cached (it could not be proven later)
	r = newRestart()
	path = filepath.Join(t.TempDir(), "aave.json")
	y = r.syncer()
	o = r.opts(5)
	o.Candidates = r.candT[:20] // most borrowers missing
	if info, sums, err = y.Restore(ctx, path, o, nil); err != nil || len(sums) == 0 || info.Resumed {
		t.Fatalf("incomplete snapshot: %v %+v %+v", err, sums, info)
	}
	if c, _ := LoadCache(path); c != nil {
		t.Fatal("an unproven snapshot must not be cached")
	}
}

func TestCacheRoundTripKeepsEveryBit(t *testing.T) {
	r := newRestart()
	y := r.syncer()
	if _, err := y.Snapshot(context.Background(), r.candS, "0xs", nil); err != nil {
		t.Fatal(err)
	}
	big := y.S.Users[r.alice]
	big.Coll[0].Scaled.SetAllOne() // 2^256 - 1
	path := filepath.Join(t.TempDir(), "c.json")
	if err := y.Checkpoint(8453, r.hS, r.candS).Save(path); err != nil {
		t.Fatal(err)
	}
	c, err := LoadCache(path)
	if err != nil {
		t.Fatal(err)
	}
	users, err := c.users()
	if err != nil || len(users) != len(y.S.Users) {
		t.Fatalf("%v, %d users", err, len(users))
	}
	for a, u := range y.S.Users {
		if g := users[a]; !g.Equal(u) {
			t.Fatalf("%s: %v != %v", a, &g, u)
		}
	}
	if c, err := LoadCache(filepath.Join(t.TempDir(), "missing.json")); c != nil || err != nil {
		t.Fatalf("a missing file is not an error: %v %v", c, err)
	}
}

// ExactAt guards the cache written at exit: only a state that is exactly AT a block may be saved.
func TestExactAtOnlyAfterAFullyAppliedBlock(t *testing.T) {
	r := newRestart()
	y := r.syncer()
	byBlock := map[uint64]string{110: "0xt"}
	y.Logs = func(_ context.Context, hash string) ([]eth.Log, error) {
		if hash != byBlock[110] {
			return nil, nil
		}
		return r.logs, nil
	}
	ctx := context.Background()
	if _, err := y.Snapshot(ctx, r.candS, "0xs", nil); err != nil {
		t.Fatal(err)
	}
	if _, ok := y.ExactAt(); ok {
		t.Fatal("right after the snapshot there is nothing new to save")
	}
	// the re-read of the touched accounts fails: applied, but alice & co. wait -> not exact
	r.rpc.fail = true
	if err := y.ApplyBlock(ctx, r.hT); err != nil {
		t.Fatal(err)
	}
	if _, ok := y.ExactAt(); ok || y.Dirty() == 0 {
		t.Fatalf("accounts waiting for a re-read (%d): not exact", y.Dirty())
	}
	// next block: the re-read works -> exact at that block, and a checkpoint of it resumes cleanly
	r.rpc.fail = false
	next := chain.Header{Number: 111, Hash: "0xu"}
	r.rpc.state["0xu"] = r.t
	if err := y.ApplyBlock(ctx, next); err != nil {
		t.Fatal(err)
	}
	h, ok := y.ExactAt()
	if !ok || h != next {
		t.Fatalf("exact at %+v %v, want block 111", h, ok)
	}
	c := y.Checkpoint(8453, h, r.candS)
	y2 := r.syncer()
	o := r.opts(1000)
	o.At = next
	if info, err := y2.Resume(ctx, c, o, nil); err != nil || info.Reread != 1 { // only frank (new in the discovery list)
		t.Fatalf("resume from the exit checkpoint: %v %+v", err, info)
	}
	sameAsChain(t, r, y2, "0xu", r.candT)
	// a reorg undo leaves the state at a block we have no header for
	y.Revert([]chain.Header{next})
	if _, ok := y.ExactAt(); ok {
		t.Fatal("after a revert the block is not known until the next applied block")
	}
}
