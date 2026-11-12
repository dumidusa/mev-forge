package morphosync

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/dumidu/mev-sim/internal/protocols/morpho"
	"github.com/holiman/uint256"
)

// ---- a fake Morpho behind a fake Multicall3 ---------------------------------

type truth struct {
	markets   map[morpho.ID]morpho.Market
	positions map[morpho.PosKey]morpho.Position
}

type fakeRPC struct {
	params morpho.MarketParams
	state  map[string]truth // block hash -> chain state after that block

	subcalls atomic.Int64 // view calls answered (inside the multicalls)
}

func w32(n uint64) []byte        { b := make([]byte, 32); binary.BigEndian.PutUint64(b[24:], n); return b }
func u256(x *uint256.Int) []byte { b := x.Bytes32(); return b[:] }
func at(b []byte, i int) int     { return int(binary.BigEndian.Uint64(b[i+24 : i+32])) }

func (f *fakeRPC) Call(_ context.Context, method string, params []any, out any) error {
	if method != "eth_call" {
		return fmt.Errorf("unexpected %s", method)
	}
	data, _ := hex.DecodeString(params[0].(map[string]string)["data"][2:])
	st := f.state[params[1].(map[string]any)["blockHash"].(string)]
	b := data[4:] // aggregate3 calldata, layout as in multicall.Encode
	arr := at(b, 0)
	n := at(b, arr)
	f.subcalls.Add(int64(n))
	heads := arr + 32
	var results [][]byte
	for i := 0; i < n; i++ {
		t := heads + at(b, heads+32*i)
		l := at(b, t+at(b, t+64))
		cd := b[t+at(b, t+64)+32:][:l]
		var id morpho.ID
		copy(id[:], cd[4:36])
		switch {
		case bytes.Equal(cd[:4], morpho.SelectorMarket):
			m := st.markets[id]
			results = append(results, bytes.Join([][]byte{u256(&m.TotalSupplyAssets), u256(&m.TotalSupplyShares),
				u256(&m.TotalBorrowAssets), u256(&m.TotalBorrowShares), w32(m.LastUpdate), w32(0)}, nil))
		case bytes.Equal(cd[:4], morpho.SelectorPosition):
			var k morpho.PosKey
			k.Market = id
			copy(k.User[:], cd[48:68])
			p := st.positions[k]
			results = append(results, bytes.Join([][]byte{w32(0), u256(&p.BorrowShares), u256(&p.Collateral)}, nil))
		case bytes.Equal(cd[:4], morpho.SelectorIdToMarketParams):
			p := f.params
			addrW := func(a morpho.Addr) []byte { w := make([]byte, 32); copy(w[12:], a[:]); return w }
			results = append(results, bytes.Join([][]byte{addrW(p.LoanToken), addrW(p.CollateralToken),
				addrW(p.Oracle), addrW(p.IRM), u256(&p.LLTV)}, nil))
		default:
			return fmt.Errorf("unknown selector %x", cd[:4])
		}
	}
	// encode (bool,bytes)[]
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

// ---- helpers ----------------------------------------------------------------

func u(s string) *uint256.Int { return uint256.MustFromDecimal(s) }

func addr(b byte) (a morpho.Addr) {
	for i := range a {
		a[i] = b
	}
	return
}

func aTopic(a morpho.Addr) string { var w [32]byte; copy(w[12:], a[:]); return eth.Hex(w[:]) }

func words(ws ...[]byte) []byte { return bytes.Join(ws, nil) }

func market(sa, ss, ba, bs string, last uint64) morpho.Market {
	return morpho.Market{TotalSupplyAssets: *u(sa), TotalSupplyShares: *u(ss), TotalBorrowAssets: *u(ba), TotalBorrowShares: *u(bs), LastUpdate: last}
}

func TestSnapshotLiveRepairDriftRevert(t *testing.T) {
	p := morpho.MarketParams{LoanToken: addr(0x11), CollateralToken: addr(0x22), Oracle: addr(0x33), IRM: addr(0x44), LLTV: *u("860000000000000000")}
	id := p.ID()
	alice, bob := morpho.PosKey{Market: id, User: addr(0xa1)}, morpho.PosKey{Market: id, User: addr(0xb0)}
	addrW := func(a morpho.Addr) []byte { w := make([]byte, 32); copy(w[12:], a[:]); return w }
	create := eth.Log{Topics: []string{morpho.TopicCreateMarket, id.String()},
		Data: words(addrW(p.LoanToken), addrW(p.CollateralToken), addrW(p.Oracle), addrW(p.IRM), u256(&p.LLTV))}

	rpc := &fakeRPC{params: p, state: map[string]truth{
		"0xb0": {markets: map[morpho.ID]morpho.Market{id: market("10000000000", "10000000000000000", "1000000000", "1000000000000000", 100)},
			positions: map[morpho.PosKey]morpho.Position{alice: {BorrowShares: *u("1000000000000000"), Collateral: *u("2000000000000000000")}}},
		// after block 1: interest of 10 accrued, bob withdrew collateral we never saw him supply
		"0xb1": {markets: map[morpho.ID]morpho.Market{id: market("10010000000", "10000000000000000", "1010000000", "1000000000000000", 102)},
			positions: map[morpho.PosKey]morpho.Position{
				alice: {BorrowShares: *u("1000000000000000"), Collateral: *u("2000000000000000000")},
				bob:   {Collateral: *u("1000000000000000000")}}},
	}}
	block1 := []eth.Log{
		{LogIndex: 0, Topics: []string{morpho.TopicWithdrawCollateral, id.String(), aTopic(bob.User), aTopic(bob.User)},
			Data: words(addrW(bob.User), u256(u("5")))},
		{LogIndex: 1, Topics: []string{morpho.TopicAccrueInterest, id.String()},
			Data: words(u256(u("317")), u256(u("10000000")), u256(u("0")))},
	}
	y := &Syncer{S: morpho.NewState(), RPC: rpc, Morpho: "0xbbbbbbbbbb9cc5e90e3b3af64bdaf62c37eeffcb",
		Multicall: "0xca11bde05977b3631167028862be2a173976ca11", Batch: 2, Parallel: 2,
		Logs: func(_ context.Context, h string) ([]eth.Log, error) {
			if h == "0xb1" {
				return block1, nil
			}
			return nil, nil
		}}
	ctx := context.Background()

	// 1. snapshot at block 0 (batches of 2 calls, 2 in parallel)
	if err := y.Snapshot(ctx, []eth.Log{create}, []morpho.PosKey{alice, bob}, "0xb0", nil); err != nil {
		t.Fatal(err)
	}
	if len(y.S.Positions) != 1 || y.S.Markets[id].TotalBorrowAssets.Dec() != "1000000000" {
		t.Fatalf("snapshot: %d positions, market %+v", len(y.S.Positions), y.S.Markets[id])
	}

	// 2. block 1: bob's withdraw does not fit (we think he has 0) -> repair
	if err := y.ApplyBlock(ctx, chain.Header{Number: 1, Hash: "0xb1", Timestamp: 102}); err != nil {
		t.Fatal(err)
	}
	if y.Stats.Repairs != 1 || y.S.Positions[bob].Collateral.Dec() != "1000000000000000000" {
		t.Fatalf("repair: stats %+v bob %+v", y.Stats, y.S.Positions[bob])
	}
	if m := y.S.Markets[id]; m.TotalBorrowAssets.Dec() != "1010000000" || m.LastUpdate != 102 {
		t.Fatalf("market after repair %+v", m)
	}

	// 3. drift check: exact, then catch a planted error
	bad, err := y.DriftCheck(ctx, []morpho.PosKey{alice, bob}, "0xb1")
	if err != nil || len(bad) != 0 {
		t.Fatalf("drift: %v %+v", err, bad)
	}
	y.S.Positions[alice].Collateral.SetUint64(1)
	if bad, _ = y.DriftCheck(ctx, []morpho.PosKey{alice}, "0xb1"); len(bad) != 1 {
		t.Fatalf("planted error not found: %+v", bad)
	}
	y.S.Positions[alice].Collateral = *u("2000000000000000000")

	// 4. block 1 is reorged away: back to the snapshot
	y.Revert([]chain.Header{{Number: 1}})
	if _, ok := y.S.Positions[bob]; ok {
		t.Fatal("bob should be gone after revert")
	}
	if m := y.S.Markets[id]; m.TotalBorrowAssets.Dec() != "1000000000" || m.LastUpdate != 100 {
		t.Fatalf("market after revert %+v", m)
	}
}
