package aavesync

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/dumidu/mev-sim/internal/protocols/aave"
	"github.com/holiman/uint256"
)

// ---- a fake Aave Pool + tokens + provider behind a fake Multicall3 ----------

type acct struct {
	cfg  uint64
	mode uint8
}

type world struct {
	list     []aave.Addr
	reserves map[aave.Addr]aave.Reserve
	accts    map[aave.Addr]acct
	bal      map[aave.Addr]map[aave.Addr]uint64 // token -> user -> scaled
	under    map[aave.Addr]aave.Addr            // token -> underlying override (tests a broken reserve)
}

type fakeRPC struct {
	pool, provider, conf aave.Addr
	state                map[string]*world // block hash -> chain state after that block
	fail                 bool
	subcalls             atomic.Int64 // view calls answered (inside the multicalls)
}

func w32(n uint64) []byte           { b := make([]byte, 32); binary.BigEndian.PutUint64(b[24:], n); return b }
func aw(a aave.Addr) []byte         { w := make([]byte, 32); copy(w[12:], a[:]); return w }
func u256(x *uint256.Int) []byte    { b := x.Bytes32(); return b[:] }
func at(b []byte, i int) int        { return int(binary.BigEndian.Uint64(b[i+24 : i+32])) }
func addrAt(b []byte) (a aave.Addr) { copy(a[:], b[12:32]); return }

func (f *fakeRPC) Call(_ context.Context, method string, params []any, out any) error {
	if f.fail {
		return errors.New("rpc down")
	}
	if method != "eth_call" {
		return fmt.Errorf("unexpected %s", method)
	}
	data, _ := hex.DecodeString(params[0].(map[string]string)["data"][2:])
	st := f.state[params[1].(map[string]any)["blockHash"].(string)]
	if st == nil {
		return fmt.Errorf("unknown block")
	}
	b := data[4:] // aggregate3 calldata, layout as in multicall.Encode
	arr := at(b, 0)
	n := at(b, arr)
	f.subcalls.Add(int64(n))
	heads := arr + 32
	var results [][]byte
	for i := 0; i < n; i++ {
		t := heads + at(b, heads+32*i)
		target := addrAt(b[t:])
		l := at(b, t+at(b, t+64))
		cd := b[t+at(b, t+64)+32:][:l]
		sel, arg := cd[:4], aave.Addr{}
		if len(cd) >= 36 {
			arg = addrAt(cd[4:36])
		}
		r, err := f.answer(st, target, sel, arg)
		if err != nil {
			return err
		}
		results = append(results, r)
	}
	var tails [][]byte
	off := 32 * len(results)
	enc := append(w32(0x20), w32(uint64(len(results)))...)
	for _, r := range results {
		enc = append(enc, w32(uint64(off))...)
		t := bytes.Join([][]byte{w32(1), w32(0x40), w32(uint64(len(r))), r}, nil) // r is a multiple of 32
		tails = append(tails, t)
		off += len(t)
	}
	enc = append(enc, bytes.Join(tails, nil)...)
	*(out.(*string)) = eth.Hex(enc)
	return nil
}

func (f *fakeRPC) answer(st *world, target aave.Addr, sel []byte, arg aave.Addr) ([]byte, error) {
	is := func(s []byte) bool { return bytes.Equal(sel, s) }
	switch {
	case target == f.provider && is(aave.SelectorGetPool):
		return aw(f.pool), nil
	case target == f.provider && is(aave.SelectorGetPoolConfigurator):
		return aw(f.conf), nil
	case target == f.pool && is(aave.SelectorGetReservesList):
		out := append(w32(0x20), w32(uint64(len(st.list)))...)
		for _, a := range st.list {
			out = append(out, aw(a)...)
		}
		return out, nil
	case target == f.pool && is(aave.SelectorGetReserveData):
		r := st.reserves[arg]
		return bytes.Join([][]byte{u256(&r.Config), u256(&r.LiquidityIndex), u256(&r.LiquidityRate),
			u256(&r.VariableBorrowIndex), u256(&r.VariableBorrowRate), w32(0), w32(r.LastUpdate), w32(uint64(r.ID)),
			aw(r.AToken), w32(0), aw(r.VDebt), w32(0), w32(0), w32(0), w32(0)}, nil), nil
	case target == f.pool && is(aave.SelectorGetUserConfiguration):
		return w32(st.accts[arg].cfg), nil
	case target == f.pool && is(aave.SelectorGetUserEMode):
		return w32(uint64(st.accts[arg].mode)), nil
	}
	if a, ok := st.under[target]; ok && bytes.Equal(sel, aave.SelectorUnderlyingAssetAddress) {
		return aw(a), nil
	}
	for _, r := range st.reserves {
		if target != r.AToken && target != r.VDebt {
			continue
		}
		switch {
		case is(aave.SelectorUnderlyingAssetAddress):
			return aw(r.Asset), nil
		case is(aave.SelectorScaledBalanceOf):
			return w32(st.bal[target][arg]), nil
		case is(aave.SelectorScaledTotalSupply):
			var sum uint64
			for _, v := range st.bal[target] {
				sum += v
			}
			return w32(sum), nil
		}
	}
	return nil, fmt.Errorf("fake: no answer for %x on %s", sel, target)
}

func (w *world) clone() *world {
	c := &world{list: append([]aave.Addr(nil), w.list...), reserves: map[aave.Addr]aave.Reserve{},
		accts: map[aave.Addr]acct{}, bal: map[aave.Addr]map[aave.Addr]uint64{}}
	for k, v := range w.reserves {
		c.reserves[k] = v
	}
	for k, v := range w.accts {
		c.accts[k] = v
	}
	for tok, m := range w.bal {
		c.bal[tok] = map[aave.Addr]uint64{}
		for u, v := range m {
			c.bal[tok][u] = v
		}
	}
	return c
}

// ---- helpers ----------------------------------------------------------------

func ad(b byte) (a aave.Addr) {
	for i := range a {
		a[i] = b
	}
	return
}

func tp(a aave.Addr) string { return eth.Hex(aw(a)) }

func reserve(asset, aTok, vDebt byte, id uint16, index uint64) aave.Reserve {
	r := aave.Reserve{Asset: ad(asset), AToken: ad(aTok), VDebt: ad(vDebt), ID: id, LastUpdate: 1000}
	r.LiquidityIndex.SetUint64(index)
	r.VariableBorrowIndex.SetUint64(index + 5)
	r.Config.SetUint64(0xabc)
	return r
}

// Reserves: WETH (id 0) and USDC (id 1). cfg bits: id0 coll = 0x2, id1 borrow = 0x4.
func TestSnapshotLiveDriftSumsRevertReload(t *testing.T) {
	weth, usdc := reserve(0x11, 0x12, 0x13, 0, 1_000), reserve(0x21, 0x22, 0x23, 1, 2_000)
	alice, bob, carol, dave := ad(0xa1), ad(0xb0), ad(0xc0), ad(0xd0)
	pool, provider, conf := ad(0xa0), ad(0xa9), ad(0xaf)

	b0 := &world{list: []aave.Addr{weth.Asset, usdc.Asset},
		reserves: map[aave.Addr]aave.Reserve{weth.Asset: weth, usdc.Asset: usdc},
		accts:    map[aave.Addr]acct{alice: {cfg: 0x2 | 0x4, mode: 1}}, // bob repaid long ago: cfg 0
		bal: map[aave.Addr]map[aave.Addr]uint64{
			weth.AToken: {alice: 5_000, dave: 7}, // dave: supplier, collateral off (not tracked)
			usdc.VDebt:  {alice: 3_000},
		}}
	// block 1: carol borrows USDC against WETH (new, not discovered);
	// alice sends 1,000 aWETH to dave; USDC indexes move.
	b1 := b0.clone()
	b1.accts[carol] = acct{cfg: 0x2 | 0x4}
	b1.bal[weth.AToken][carol] = 900
	b1.bal[usdc.VDebt][carol] = 400
	b1.bal[weth.AToken][alice] = 4_000
	b1.bal[weth.AToken][dave] = 1_007
	b1.accts[dave] = acct{cfg: 0x2} // transfer to an empty-collateral account turns collateral on
	u1 := b1.reserves[usdc.Asset]
	u1.LiquidityIndex.SetUint64(2_001)
	u1.VariableBorrowIndex.SetUint64(2_009)
	u1.LiquidityRate.SetUint64(3)
	u1.VariableBorrowRate.SetUint64(4)
	u1.LastUpdate = 1002
	b1.reserves[usdc.Asset] = u1
	// block 2: a new reserve (id 2) is listed by the configurator
	b2 := b1.clone()
	cbeth := reserve(0x31, 0x32, 0x33, 2, 3_000)
	b2.list = append(b2.list, cbeth.Asset)
	b2.reserves[cbeth.Asset] = cbeth
	// block 3: alice repays all USDC (borrow bit off), nothing else
	b3 := b2.clone()
	b3.accts[alice] = acct{cfg: 0x2, mode: 1}
	delete(b3.bal[usdc.VDebt], alice)

	rpc := &fakeRPC{pool: pool, provider: provider, conf: conf,
		state: map[string]*world{"0xb0": b0, "0xb1": b1, "0xb2": b2, "0xb3": b3}}
	rdu := func(r aave.Reserve) eth.Log {
		return eth.Log{Address: pool.String(), Topics: []string{aave.TopicReserveDataUpdated, tp(r.Asset)},
			Data: bytes.Join([][]byte{u256(&r.LiquidityRate), w32(0), u256(&r.VariableBorrowRate),
				u256(&r.LiquidityIndex), u256(&r.VariableBorrowIndex)}, nil)}
	}
	blockLogs := map[string][]eth.Log{
		"0xb1": {
			rdu(u1),
			{Address: pool.String(), Topics: []string{aave.TopicBorrow, tp(usdc.Asset), tp(carol), tp(aave.Addr{})}, Data: aw(carol)},
			{Address: usdc.VDebt.String(), Topics: []string{aave.TopicTransfer, tp(aave.Addr{}), tp(carol)}},
			{Address: weth.AToken.String(), Topics: []string{aave.TopicTransfer, tp(aave.Addr{}), tp(carol)}},
			{Address: weth.AToken.String(), Topics: []string{aave.TopicTransfer, tp(alice), tp(dave)}},
			{Address: ad(0x99).String(), Topics: []string{aave.TopicTransfer, tp(ad(0x98)), tp(ad(0x97))}}, // other token: ignored
		},
		"0xb2": {{Address: conf.String(), Topics: []string{"0x" + strings.Repeat("ee", 32)}}},
		"0xb3": {{Address: pool.String(), Topics: []string{aave.TopicRepay, tp(usdc.Asset), tp(alice), tp(alice)}}},
	}
	y := &Syncer{S: aave.NewState(), RPC: rpc, Hot: rpc, Pool: pool.String(), Provider: provider.String(),
		Multicall: "0xca11bde05977b3631167028862be2a173976ca11", Batch: 3, Parallel: 2,
		Logs: func(_ context.Context, h string) ([]eth.Log, error) { return blockLogs[h], nil }}
	ctx := context.Background()

	// 1. snapshot at block 0: alice tracked, bob dropped, debt sums match
	bad, err := y.Snapshot(ctx, []aave.Addr{alice, bob}, "0xb0", nil)
	if err != nil || len(bad) != 0 {
		t.Fatalf("snapshot: %v %+v", err, bad)
	}
	if len(y.S.Users) != 1 || y.S.Users[alice].String() != "cfg 0x6 emode 1 coll [0:5000] debt [1:3000]" {
		t.Fatalf("snapshot users: %d, alice %v", len(y.S.Users), y.S.Users[alice])
	}
	if y.Configurator != conf.String() || len(y.Addresses()) != 7 { // pool, provider, configurator, 2x2 tokens
		t.Fatalf("configurator %s addresses %v", y.Configurator, y.Addresses())
	}

	// 2. a borrower missing from discovery breaks the sum check
	y2 := &Syncer{S: aave.NewState(), RPC: rpc, Hot: rpc, Pool: y.Pool, Provider: y.Provider, Multicall: y.Multicall, Batch: 50}
	if bad, err := y2.Snapshot(ctx, []aave.Addr{bob}, "0xb1", nil); err != nil || len(bad) != 1 || bad[0].Ours != "0" || bad[0].Want != "3400" {
		t.Fatalf("missing borrowers must show in the sums: %v %+v", err, bad)
	}

	// 3. block 1: indexes from the event, carol + alice + dave re-read
	if err := y.ApplyBlock(ctx, chain.Header{Number: 1, Hash: "0xb1", Timestamp: 1002}); err != nil {
		t.Fatal(err)
	}
	if got := y.S.Reserves[usdc.Asset]; got.LiquidityIndex.Uint64() != 2_001 || got.VariableBorrowIndex.Uint64() != 2_009 || got.LastUpdate != 1002 {
		t.Fatalf("usdc after block 1: %+v", got)
	}
	if y.S.Users[carol].String() != "cfg 0x6 emode 0 coll [0:900] debt [1:400]" ||
		y.S.Users[alice].String() != "cfg 0x6 emode 1 coll [0:4000] debt [1:3000]" ||
		y.S.Users[dave].String() != "cfg 0x2 emode 0 coll [0:1007] debt []" || y.Stats.Reread != 3 {
		t.Fatalf("after block 1: carol %v alice %v dave %v reread %d", y.S.Users[carol], y.S.Users[alice], y.S.Users[dave], y.Stats.Reread)
	}

	// 4. drift check at block 1: exact, sums match; then catch planted errors
	r, err := y.PrepareDrift([]aave.Addr{alice, carol, dave, bob}, "0xb1").Run(ctx)
	if err != nil || len(r.Bad) != 0 || len(r.SumsBad) != 0 {
		t.Fatalf("drift: %v %+v", err, r)
	}
	y.S.Users[carol].Debt[0].Scaled.SetUint64(401)
	y.S.Reserves[weth.Asset].LastUpdate = 999
	r, _ = y.PrepareDrift([]aave.Addr{carol}, "0xb1").Run(ctx)
	if len(r.Bad) != 2 || len(r.SumsBad) != 1 || r.SumsBad[0].Ours != "3401" {
		t.Fatalf("planted errors not found: %+v", r)
	}
	y.S.Users[carol].Debt[0].Scaled.SetUint64(400)
	y.S.Reserves[weth.Asset].LastUpdate = 1000

	// 5. block 2: configurator log -> reserve list re-read, new tokens followed
	if err := y.ApplyBlock(ctx, chain.Header{Number: 2, Hash: "0xb2", Timestamp: 1004}); err != nil {
		t.Fatal(err)
	}
	if y.Stats.Reloads != 1 || len(y.S.Reserves) != 3 || len(y.Addresses()) != 9 || y.S.ReserveByToken(cbeth.AToken) == nil {
		t.Fatalf("reload: %d reloads, %d reserves", y.Stats.Reloads, len(y.S.Reserves))
	}

	// 6. block 3 with the node down: alice stays dirty, no error, then fixed on the next block
	rpc.fail = true
	if err := y.ApplyBlock(ctx, chain.Header{Number: 3, Hash: "0xb3", Timestamp: 1006}); err != nil {
		t.Fatalf("a failed re-read must not stop the bot: %v", err)
	}
	if y.Dirty() != 1 || y.Stats.RereadFailed != 1 || y.PrepareDrift(nil, "0xb3").SumsChecked() != 0 {
		t.Fatalf("dirty %d failed %d", y.Dirty(), y.Stats.RereadFailed)
	}
	rpc.fail = false
	rpc.state["0xb4"] = b3
	if err := y.ApplyBlock(ctx, chain.Header{Number: 4, Hash: "0xb4", Timestamp: 1008}); err != nil {
		t.Fatal(err)
	}
	if y.Dirty() != 0 || y.S.Users[alice].String() != "cfg 0x2 emode 1 coll [0:4000] debt []" {
		t.Fatalf("retry: dirty %d alice %v", y.Dirty(), y.S.Users[alice])
	}
	if r, err := y.PrepareDrift([]aave.Addr{alice, carol}, "0xb4").Run(ctx); err != nil || len(r.Bad) != 0 || len(r.SumsBad) != 0 {
		t.Fatalf("drift at block 4: %v %+v", err, r)
	}

	// 7. reorg: undo blocks 4..1, back to the snapshot exactly
	y.Revert([]chain.Header{{Number: 4}, {Number: 3}, {Number: 2}, {Number: 1}})
	if len(y.S.Users) != 1 || y.S.Users[alice].String() != "cfg 0x6 emode 1 coll [0:5000] debt [1:3000]" ||
		len(y.S.Reserves) != 2 || y.S.Reserves[usdc.Asset].LiquidityIndex.Uint64() != 2_000 || y.S.ReserveByToken(cbeth.AToken) != nil {
		t.Fatalf("after revert: %d users alice %v, %d reserves", len(y.S.Users), y.S.Users[alice], len(y.S.Reserves))
	}
	if r, err := y.PrepareDrift([]aave.Addr{alice, carol}, "0xb0").Run(ctx); err != nil || len(r.Bad) != 0 || len(r.SumsBad) != 0 {
		t.Fatalf("drift after revert: %v %+v", err, r)
	}
}

func TestReadReservesChecksUnderlying(t *testing.T) {
	weth := reserve(0x11, 0x12, 0x13, 0, 1_000)
	pool := ad(0xa0)
	w := &world{list: []aave.Addr{weth.Asset}, reserves: map[aave.Addr]aave.Reserve{weth.Asset: weth}}
	rpc := &fakeRPC{pool: pool, state: map[string]*world{"0xb0": w}}
	y := &Syncer{S: aave.NewState(), Pool: pool.String(), Multicall: "0xca11bde05977b3631167028862be2a173976ca11"}
	if _, err := y.ReadReserves(context.Background(), rpc, "0xb0"); err != nil {
		t.Fatal(err)
	}
	// a reserve whose tokens point elsewhere (wrong ABI layout, wrong pool): refuse
	w.under = map[aave.Addr]aave.Addr{weth.VDebt: ad(0x77)}
	if _, err := y.ReadReserves(context.Background(), rpc, "0xb0"); err == nil {
		t.Fatal("token -> asset mismatch must fail")
	}
}

func TestDiscovery(t *testing.T) {
	pool := ad(0xa0)
	borrow := func(onBehalf aave.Addr) eth.Log {
		return eth.Log{Topics: []string{aave.TopicBorrow, tp(ad(0x11)), tp(onBehalf)}}
	}
	d := &Discovery{ChainID: 8453, Pool: pool.String(), FromBlock: 2_000}
	other := eth.Log{Topics: []string{aave.TopicSupply, tp(ad(0x11)), tp(ad(0xee))}}
	if n := d.Add([]eth.Log{borrow(ad(1)), borrow(ad(2)), borrow(ad(1)), other}); n != 2 {
		t.Fatalf("new users %d, want 2", n)
	}
	d.ToBlock = 9_000
	path := filepath.Join(t.TempDir(), "x", "aave.json")
	if err := d.Save(path); err != nil {
		t.Fatal(err)
	}
	got, err := LoadDiscovery(path, 8453, strings.ToUpper(pool.String()[2:]))
	if err != nil || len(got.Users) != 0 { // pool not 0x-prefixed lowercase: treated as another pool
		t.Fatalf("other pool: %+v %v", got, err)
	}
	if got, err = LoadDiscovery(path, 8453, pool.String()); err != nil || len(got.Users) != 2 || got.NextFrom() != 8_701 {
		t.Fatalf("reload: %+v %v", got, err)
	}
	if n := got.Add([]eth.Log{borrow(ad(2)), borrow(ad(3))}); n != 1 {
		t.Fatalf("after reload new %d, want 1", n)
	}
	addrs, err := got.Addrs()
	if err != nil || len(addrs) != 3 || addrs[2] != ad(3) {
		t.Fatalf("addrs %v %v", addrs, err)
	}
	if o, err := LoadDiscovery(path+".nope", 8453, pool.String()); err != nil || o.ToBlock != 0 || o.NextFrom() != 0 {
		t.Fatalf("missing: %+v %v", o, err)
	}
}

// An account names a reserve id we have not loaded (listed after our
// read): reload the list once on the next block, then re-read the account.
func TestUnknownReserveIDReloadsOnce(t *testing.T) {
	weth, usdc := reserve(0x11, 0x12, 0x13, 0, 1_000), reserve(0x21, 0x22, 0x23, 1, 2_000)
	alice, pool, provider, conf := ad(0xa1), ad(0xa0), ad(0xa9), ad(0xaf)
	old := &world{list: []aave.Addr{weth.Asset}, reserves: map[aave.Addr]aave.Reserve{weth.Asset: weth, usdc.Asset: usdc},
		accts: map[aave.Addr]acct{alice: {cfg: 0x2 | 0x4}},
		bal:   map[aave.Addr]map[aave.Addr]uint64{weth.AToken: {alice: 5}, usdc.VDebt: {alice: 3}}}
	now := old.clone()
	now.list = append(now.list, usdc.Asset)
	rpc := &fakeRPC{pool: pool, provider: provider, conf: conf, state: map[string]*world{"0xb0": old, "0xb1": old, "0xb2": now, "0xb3": now}}
	touch := []eth.Log{{Address: weth.AToken.String(), Topics: []string{aave.TopicTransfer, tp(alice), tp(ad(0x55))}}}
	y := &Syncer{S: aave.NewState(), RPC: rpc, Hot: rpc, Pool: pool.String(), Provider: provider.String(),
		Multicall: "0xca11bde05977b3631167028862be2a173976ca11", Batch: 10,
		Logs: func(_ context.Context, h string) ([]eth.Log, error) {
			if h == "0xb1" || h == "0xb3" {
				return touch, nil
			}
			return nil, nil
		}}
	ctx := context.Background()
	if bad, err := y.Snapshot(ctx, []aave.Addr{alice}, "0xb0", nil); err != nil || len(bad) != 0 || y.Stats.UnknownBits != 1 {
		t.Fatalf("snapshot: %v %+v unknown %d", err, bad, y.Stats.UnknownBits)
	}
	for n, h := range []string{"0xb1", "0xb2", "0xb3"} {
		if err := y.ApplyBlock(ctx, chain.Header{Number: uint64(n + 1), Hash: h}); err != nil {
			t.Fatal(err)
		}
	}
	// b1: still unknown -> reload planned; b2: reload finds USDC, alice re-read; b3: no extra reload
	if y.Stats.Reloads != 1 || y.Dirty() != 0 || y.S.Users[alice].String() != "cfg 0x6 emode 0 coll [0:5] debt [1:3]" {
		t.Fatalf("reloads %d dirty %d alice %v", y.Stats.Reloads, y.Dirty(), y.S.Users[alice])
	}
}
