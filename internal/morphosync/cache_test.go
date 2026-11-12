package morphosync

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/dumidu/mev-sim/internal/protocols/morpho"
	"github.com/dumidu/mev-sim/internal/snapcache"
	"github.com/holiman/uint256"
)

// The restart world: market m1 at the cached block, m1 + m2 (created since) at the restart block.
//
//	block 100 "0xs" (cached)            block 110 "0xt" (restart)          log in (100, 110]?
//	alice  shares 1,000 coll 2,000      shares 1,500                       Borrow
//	bob    empty                        empty                              -
//	carol  shares 500   coll 900        empty (repaid + withdrew)          Repay, WithdrawCollateral
//	erin   coll 70                      coll 50                            WithdrawCollateral
//	frank  -                            shares 5 coll 50 (new pair)        SupplyCollateral, Borrow
//	gina   -                            m2: shares 1 coll 10 (new market)  SupplyCollateral, Borrow
//	20 quiet borrowers                  unchanged                          -
type restart struct {
	rpc                            *fakeRPC
	m1, m2                         morpho.ID
	create1, create2               eth.Log
	alice, bob, carol, erin, frank morpho.PosKey
	gina                           morpho.PosKey
	quiet                          []morpho.PosKey
	pairsS, pairsT                 []morpho.PosKey
	s, t                           truth
	logs                           []eth.Log
	hS, hT                         chain.Header
	canonical                      map[uint64]string
	logCalls                       int
	logFrom, logTo                 uint64
	logErr                         error
}

const morphoAddr = "0xbbbbbbbbbb9cc5e90e3b3af64bdaf62c37eeffcb"

func pos(shares, coll uint64) morpho.Position {
	return morpho.Position{BorrowShares: *uint256.NewInt(shares), Collateral: *uint256.NewInt(coll)}
}

// totals: a market whose totalBorrowShares is the sum over its positions (the Morpho invariant)
func totals(ps map[morpho.PosKey]morpho.Position, id morpho.ID, last uint64) morpho.Market {
	var sum uint256.Int
	for k, p := range ps {
		if k.Market == id {
			sum.Add(&sum, &p.BorrowShares)
		}
	}
	m := market("10000000000", "10000000000000000", "0", "0", last)
	m.TotalBorrowShares = sum
	m.TotalBorrowAssets.Div(&sum, uint256.NewInt(2))
	return m
}

func newRestart() *restart {
	addrW := func(a morpho.Addr) []byte { w := make([]byte, 32); copy(w[12:], a[:]); return w }
	mk := func(lltv string) (morpho.ID, eth.Log) {
		p := morpho.MarketParams{LoanToken: addr(0x11), CollateralToken: addr(0x22), Oracle: addr(0x33), IRM: addr(0x44), LLTV: *u(lltv)}
		return p.ID(), eth.Log{Topics: []string{morpho.TopicCreateMarket, p.ID().String()},
			Data: words(addrW(p.LoanToken), addrW(p.CollateralToken), addrW(p.Oracle), addrW(p.IRM), u256(&p.LLTV))}
	}
	r := &restart{hS: chain.Header{Number: 100, Hash: "0xs"}, hT: chain.Header{Number: 110, Hash: "0xt"}}
	r.m1, r.create1 = mk("860000000000000000")
	r.m2, r.create2 = mk("915000000000000000")
	k := func(id morpho.ID, b byte) morpho.PosKey { return morpho.PosKey{Market: id, User: addr(b)} }
	r.alice, r.bob, r.carol, r.erin, r.frank, r.gina = k(r.m1, 0xa1), k(r.m1, 0xb0), k(r.m1, 0xc0), k(r.m1, 0xe0), k(r.m1, 0xf0), k(r.m2, 0x60)
	ps := map[morpho.PosKey]morpho.Position{r.alice: pos(1_000, 2_000), r.carol: pos(500, 900), r.erin: pos(0, 70)}
	for i := 0; i < 20; i++ {
		q := morpho.PosKey{Market: r.m1, User: morpho.Addr{0x77, byte(i)}}
		r.quiet = append(r.quiet, q)
		ps[q] = pos(10+uint64(i), 100+uint64(i))
	}
	pt := map[morpho.PosKey]morpho.Position{}
	for k, p := range ps {
		pt[k] = p
	}
	pt[r.alice] = pos(1_500, 2_000)
	delete(pt, r.carol)
	pt[r.erin] = pos(0, 50)
	pt[r.frank] = pos(5, 50)
	pt[r.gina] = pos(1, 10)
	r.s = truth{markets: map[morpho.ID]morpho.Market{r.m1: totals(ps, r.m1, 1_000)}, positions: ps}
	r.t = truth{markets: map[morpho.ID]morpho.Market{r.m1: totals(pt, r.m1, 1_020), r.m2: totals(pt, r.m2, 1_020)}, positions: pt}
	lg := func(block uint64, topic string, id morpho.ID, userAt int, user morpho.Addr) eth.Log {
		ts := []string{topic, id.String(), aTopic(addr(0x01)), aTopic(addr(0x01))}
		ts[userAt] = aTopic(user)
		return eth.Log{BlockNumber: block, Address: morphoAddr, Topics: ts}
	}
	r.logs = []eth.Log{
		lg(101, morpho.TopicBorrow, r.m1, 2, r.alice.User),
		lg(102, morpho.TopicRepay, r.m1, 3, r.carol.User),
		lg(102, morpho.TopicWithdrawCollateral, r.m1, 2, r.carol.User),
		lg(104, morpho.TopicWithdrawCollateral, r.m1, 2, r.erin.User),
		lg(106, morpho.TopicSupplyCollateral, r.m1, 3, r.frank.User),
		lg(106, morpho.TopicBorrow, r.m1, 2, r.frank.User),
		lg(109, morpho.TopicSupplyCollateral, r.m2, 3, r.gina.User),
		lg(109, morpho.TopicBorrow, r.m2, 2, r.gina.User),
	}
	r.pairsS = append([]morpho.PosKey{r.alice, r.bob, r.carol, r.erin}, r.quiet...)
	r.pairsT = append(append([]morpho.PosKey(nil), r.pairsS...), r.frank, r.gina)
	r.rpc = &fakeRPC{state: map[string]truth{"0xs": r.s, "0xt": r.t}}
	r.canonical = map[uint64]string{100: "0xs", 110: "0xt"}
	return r
}

func (r *restart) syncer() *Syncer {
	return &Syncer{S: morpho.NewState(), RPC: r.rpc, Morpho: morphoAddr,
		Multicall: "0xca11bde05977b3631167028862be2a173976ca11", Batch: 5, Parallel: 2}
}

func (r *restart) opts(sample int) ResumeOpts {
	return ResumeOpts{ChainID: 8453, CreateLogs: []eth.Log{r.create1, r.create2}, Pairs: r.pairsT, At: r.hT, Sample: sample,
		Src: snapcache.Source{
			Canonical: func(_ context.Context, n uint64) (string, error) { return r.canonical[n], nil },
			Logs: func(_ context.Context, from, to uint64, addrs, topics []string, each func(eth.Log)) error {
				r.logCalls++
				r.logFrom, r.logTo = from, to
				if r.logErr != nil {
					return r.logErr
				}
				if len(addrs) != 1 || addrs[0] != morphoAddr || len(topics) != 5 {
					return errors.New("fake: wrong log filter")
				}
				for _, l := range r.logs {
					each(l)
				}
				return nil
			}}}
}

func (r *restart) optsS(sample int) ResumeOpts {
	o := r.opts(sample)
	o.CreateLogs, o.Pairs, o.At = []eth.Log{r.create1}, r.pairsS, r.hS
	return o
}

func (r *restart) cacheAtS(t *testing.T) (*Cache, string) {
	t.Helper()
	y := r.syncer()
	if err := y.Snapshot(context.Background(), []eth.Log{r.create1}, r.pairsS, "0xs", nil); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "morpho_positions.json")
	if err := y.Checkpoint(8453, r.hS, r.pairsS).Save(path); err != nil {
		t.Fatal(err)
	}
	c, err := LoadCache(path)
	if err != nil || c == nil {
		t.Fatalf("load: %v %v", c, err)
	}
	return c, path
}

// sameAsFull: got == a full snapshot at that block, position by position and market by market.
func sameAsFull(t *testing.T, r *restart, got *Syncer, o ResumeOpts) {
	t.Helper()
	full := r.syncer()
	if err := full.Snapshot(context.Background(), o.CreateLogs, o.Pairs, o.At.Hash, nil); err != nil {
		t.Fatal(err)
	}
	if len(got.S.Positions) != len(full.S.Positions) || len(got.S.Markets) != len(full.S.Markets) {
		t.Fatalf("resumed %d positions / %d markets, full snapshot %d / %d",
			len(got.S.Positions), len(got.S.Markets), len(full.S.Positions), len(full.S.Markets))
	}
	for k, p := range full.S.Positions {
		if g := got.S.Positions[k]; g == nil || *g != *p {
			t.Fatalf("position %s: resumed %+v, full snapshot %+v", k.User, g, p)
		}
	}
	for id, m := range full.S.Markets {
		if g := got.S.Markets[id]; g == nil || *g != *m {
			t.Fatalf("market %s: resumed %+v, full snapshot %+v", id, g, m)
		}
	}
}

func TestResumeIsExactAndCheaper(t *testing.T) {
	r := newRestart()
	c, _ := r.cacheAtS(t)
	if c.Block != 100 || c.Hash != "0xs" || c.Pairs != 24 || c.positions() != 23 {
		t.Fatalf("cache: block %d %s, %d pairs, %d positions", c.Block, c.Hash, c.Pairs, c.positions())
	}
	y := r.syncer()
	before := r.rpc.subcalls.Load()
	info, err := y.Resume(context.Background(), c, r.opts(4), nil)
	if err != nil {
		t.Fatal(err)
	}
	resumeCalls := r.rpc.subcalls.Load() - before
	// touched = alice, carol, erin, frank, gina
	if info.FromBlock != 100 || info.Blocks != 10 || info.Logs != 8 || info.Reread != 5 || info.Sampled != 4 {
		t.Fatalf("info %+v", info)
	}
	if r.logCalls != 1 || r.logFrom != 101 || r.logTo != 110 {
		t.Fatalf("logs asked %d times for %d..%d, want once for 101..110", r.logCalls, r.logFrom, r.logTo)
	}
	if p := y.S.Positions[r.alice]; p == nil || p.BorrowShares.Uint64() != 1_500 {
		t.Fatalf("alice %+v", p)
	}
	if _, ok := y.S.Positions[r.carol]; ok {
		t.Fatal("carol repaid and withdrew: must be gone")
	}
	sameAsFull(t, r, y, r.opts(0))

	before = r.rpc.subcalls.Load()
	if err := r.syncer().Snapshot(context.Background(), []eth.Log{r.create1, r.create2}, r.pairsT, "0xt", nil); err != nil {
		t.Fatal(err)
	}
	if fullCalls := r.rpc.subcalls.Load() - before; resumeCalls*2 >= fullCalls {
		t.Fatalf("resume made %d view calls, the full snapshot %d: not cheaper", resumeCalls, fullCalls)
	}
}

func TestResumeAtTheSameBlock(t *testing.T) {
	r := newRestart()
	c, _ := r.cacheAtS(t)
	y := r.syncer()
	info, err := y.Resume(context.Background(), c, r.optsS(100), nil)
	if err != nil || r.logCalls != 0 || info.Reread != 0 || info.Sampled != 23 {
		t.Fatalf("%v, %d log calls, %+v", err, r.logCalls, info)
	}
	sameAsFull(t, r, y, r.optsS(0))
}

func TestResumeRefusesWhatItCannotProve(t *testing.T) {
	ctx := context.Background()
	setT := func(r *restart, k morpho.PosKey, p morpho.Position) { r.t.positions[k] = p }
	for _, tc := range []struct {
		name   string
		change func(r *restart, c *Cache, o *ResumeOpts)
		want   error
	}{
		{"debt changed with no log (share sums)", func(r *restart, c *Cache, o *ResumeOpts) {
			setT(r, r.quiet[7], pos(999, 107)) // chain total = the new sum; our cached shares add up to the old one
			r.t.markets[r.m1] = totals(r.t.positions, r.m1, 1_020)
			o.Sample = 0
		}, snapcache.ErrMismatch},
		{"collateral changed with no log (sample)", func(r *restart, c *Cache, o *ResumeOpts) {
			setT(r, r.quiet[3], pos(13, 1))
			o.Sample = 1000
		}, snapcache.ErrMismatch},
		{"a missed log (sample)", func(r *restart, c *Cache, o *ResumeOpts) {
			r.logs = append(r.logs[:3:3], r.logs[4:]...) // erin's WithdrawCollateral not delivered
			o.Sample = 1000
		}, snapcache.ErrMismatch},
		{"cache block was reorged out", func(r *restart, c *Cache, o *ResumeOpts) { r.canonical[100] = "0xother" }, snapcache.ErrStale},
		{"cache is ahead of the restart block", func(r *restart, c *Cache, o *ResumeOpts) { c.Block = 111 }, snapcache.ErrStale},
		{"another chain", func(r *restart, c *Cache, o *ResumeOpts) { o.ChainID = 1 }, snapcache.ErrStale},
		{"another Morpho", func(r *restart, c *Cache, o *ResumeOpts) { c.Morpho = "0x01" }, snapcache.ErrStale},
		{"older file format", func(r *restart, c *Cache, o *ResumeOpts) { c.Version = 0 }, snapcache.ErrStale},
		{"discovery list was rebuilt", func(r *restart, c *Cache, o *ResumeOpts) {
			o.Pairs = append([]morpho.PosKey{r.frank}, r.pairsS...)
		}, snapcache.ErrStale},
		{"a cached position in a market we do not know", func(r *restart, c *Cache, o *ResumeOpts) { o.CreateLogs = []eth.Log{r.create2} }, snapcache.ErrStale},
		{"too much changed (cheaper to snapshot)", func(r *restart, c *Cache, o *ResumeOpts) {
			for _, q := range r.quiet {
				r.logs = append(r.logs, eth.Log{Address: morphoAddr, Topics: []string{morpho.TopicBorrow, r.m1.String(), aTopic(q.User), aTopic(addr(1))}})
			}
		}, snapcache.ErrStale},
		{"a corrupt number in the file", func(r *restart, c *Cache, o *ResumeOpts) { c.Markets[0].Pos[0].Collateral = "0xzz" }, snapcache.ErrStale},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRestart()
			c, _ := r.cacheAtS(t)
			o := r.opts(4)
			tc.change(r, c, &o)
			if _, err := r.syncer().Resume(ctx, c, o, nil); !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
	}
	r := newRestart()
	c, _ := r.cacheAtS(t)
	r.logErr = errors.New("hypersync down")
	if _, err := r.syncer().Resume(ctx, c, r.opts(4), nil); err == nil {
		t.Fatal("a failed log scan must fail the resume")
	}
}

func TestRestoreFallsBackToTheFullSnapshot(t *testing.T) {
	ctx := context.Background()

	// no file yet -> full snapshot, cache written
	r := newRestart()
	path := filepath.Join(t.TempDir(), "sub", "morpho.json")
	y := r.syncer()
	info, err := y.Restore(ctx, path, r.optsS(4), nil)
	if err != nil || info.Resumed || info.Why == "" || info.SaveErr != nil {
		t.Fatalf("first start: %v %+v", err, info)
	}
	sameAsFull(t, r, y, r.optsS(0))

	// restart -> resumed, file now at block 110
	y = r.syncer()
	if info, err = y.Restore(ctx, path, r.opts(4), nil); err != nil || !info.Resumed || info.Reread != 5 {
		t.Fatalf("restart: %v %+v", err, info)
	}
	sameAsFull(t, r, y, r.opts(0))
	if c, err := LoadCache(path); err != nil || c.Block != 110 || c.Hash != "0xt" || c.Pairs != 26 {
		t.Fatalf("cache after the restart: %+v %v", c, err)
	}

	// the cache is wrong -> full snapshot, exact
	r = newRestart()
	_, path = r.cacheAtS(t)
	r.t.positions[r.quiet[3]] = pos(13, 1)
	y = r.syncer()
	if info, err = y.Restore(ctx, path, r.opts(1000), nil); err != nil || info.Resumed || !errors.Is(info.Refused, snapcache.ErrMismatch) {
		t.Fatalf("wrong cache: %v %+v", err, info)
	}
	sameAsFull(t, r, y, r.opts(0))
	if p := y.S.Positions[r.quiet[3]]; p.Collateral.Uint64() != 1 {
		t.Fatalf("quiet[3] after the fallback: %+v", p)
	}

	// a broken file never stops the start
	if err := os.WriteFile(path, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	y = r.syncer()
	if info, err = y.Restore(ctx, path, r.opts(4), nil); err != nil || info.Resumed || info.Refused == nil {
		t.Fatalf("broken file: %v %+v", err, info)
	}
	sameAsFull(t, r, y, r.opts(0))

	// a snapshot whose borrow shares do not add up is never cached
	r = newRestart()
	path = filepath.Join(t.TempDir(), "morpho.json")
	o := r.opts(4)
	o.Pairs = r.pairsT[:10] // most borrowers missing
	y = r.syncer()
	if info, err = y.Restore(ctx, path, o, nil); err != nil || info.Resumed || info.SumsBad == 0 {
		t.Fatalf("incomplete snapshot: %v %+v", err, info)
	}
	if c, _ := LoadCache(path); c != nil {
		t.Fatal("an unproven snapshot must not be cached")
	}
}

// ExactAt guards the cache written at exit: only a state that is exactly AT a block may be saved.
func TestExactAtOnlyAfterAFullyAppliedBlock(t *testing.T) {
	r := newRestart()
	y := r.syncer()
	var logErr error
	y.Logs = func(context.Context, string) ([]eth.Log, error) { return nil, logErr }
	ctx := context.Background()
	if err := y.Snapshot(ctx, []eth.Log{r.create1}, r.pairsS, "0xs", nil); err != nil {
		t.Fatal(err)
	}
	if _, ok := y.ExactAt(); ok {
		t.Fatal("right after the snapshot there is nothing new to save")
	}
	b1 := chain.Header{Number: 101, Hash: "0xb1"}
	if err := y.ApplyBlock(ctx, b1); err != nil {
		t.Fatal(err)
	}
	if h, ok := y.ExactAt(); !ok || h != b1 {
		t.Fatalf("exact at %+v %v, want block 101", h, ok)
	}
	// a block whose logs cannot be fetched changes nothing: still exact at 101
	logErr = errors.New("rpc down")
	if err := y.ApplyBlock(ctx, chain.Header{Number: 102, Hash: "0xb2"}); err == nil {
		t.Fatal("want an error")
	}
	if h, ok := y.ExactAt(); !ok || h != b1 {
		t.Fatalf("after a block that was not applied: %+v %v", h, ok)
	}
	y.Revert([]chain.Header{b1})
	if _, ok := y.ExactAt(); ok {
		t.Fatal("after a revert the block is not known until the next applied block")
	}
}
