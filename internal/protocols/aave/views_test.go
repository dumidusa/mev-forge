package aave

import (
	"bytes"
	"fmt"
	"testing"

	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/holiman/uint256"
)

// Expected values computed with a second, independent Keccak-256
// (pycryptodome, 2026-10-18). Transfer also matches every block explorer.
func TestViewSelectorsAndExtraTopics(t *testing.T) {
	for _, c := range []struct {
		name string
		got  string
		want string
	}{
		{SigGetReservesList, eth.Hex(SelectorGetReservesList), "0xd1946dbc"},
		{SigGetReserveData, eth.Hex(SelectorGetReserveData), "0x35ea6a75"},
		{SigGetUserConfiguration, eth.Hex(SelectorGetUserConfiguration), "0x4417a583"},
		{SigGetUserEMode, eth.Hex(SelectorGetUserEMode), "0xeddf1b79"},
		{SigScaledBalanceOf, eth.Hex(SelectorScaledBalanceOf), "0x1da24f3e"},
		{SigScaledTotalSupply, eth.Hex(SelectorScaledTotalSupply), "0xb1bf962d"},
		{SigUnderlyingAssetAddress, eth.Hex(SelectorUnderlyingAssetAddress), "0xb16a19de"},
		{SigGetPoolConfigurator, eth.Hex(SelectorGetPoolConfigurator), "0x631adfca"},
		{SigGetUserAccountData, eth.Hex(SelectorGetUserAccountData), "0xbf92857c"},   // pycryptodome 2026-10-20
		{SigGetEModeCollateralConfig, eth.Hex(SelectorGetEModeConfig), "0xb286f467"}, // pycryptodome
		{SigGetEModeCollateralBitmap, eth.Hex(SelectorGetEModeBitmap), "0xb0771dba"}, // pycryptodome
		{SigTransfer, TopicTransfer, "0xddf252ad1be2c89b69c2b068fc378daa952ba7f163c4a11628f55a4df523b3ef"},
		{SigDeficitCreated, TopicDeficitCreated, "0x2bccfb3fad376d59d7accf970515eb77b2f27b082c90ed0fb15583dd5a942699"},
		{SigUpgraded, TopicUpgraded, "0xbc7cd75a20ee27fd9adebab32041f755214dbc6bffa90cc0225b39da2e5c2d3b"},
	} {
		if c.got != c.want {
			t.Errorf("%s: got %s want %s", c.name, c.got, c.want)
		}
	}
}

func w32(n uint64) []byte  { var x uint256.Int; x.SetUint64(n); b := x.Bytes32(); return b[:] }
func wd(dec string) []byte { b := uint256.MustFromDecimal(dec).Bytes32(); return b[:] }
func aw(a Addr) []byte     { w := make([]byte, 32); copy(w[12:], a[:]); return w }
func ad(b byte) (a Addr) {
	for i := range a {
		a[i] = b
	}
	return
}
func at(a Addr) string { return eth.Hex(aw(a)) }

func TestCallEncoding(t *testing.T) {
	u := ad(0xab)
	got := UserConfigCall(u)
	want := append([]byte{0x44, 0x17, 0xa5, 0x83}, aw(u)...)
	if !bytes.Equal(got, want) {
		t.Fatalf("calldata %x\nwant     %x", got, want)
	}
}

func TestParseReserveData(t *testing.T) {
	asset, aTok, sDebt, vDebt := ad(1), ad(2), ad(3), ad(4)
	ray := uint256.MustFromDecimal("1000000000000000000000000000")
	li := uint256.MustFromDecimal("1034567890123456789012345678") // 1.0345... ray
	b := bytes.Join([][]byte{
		w32(0x0105_0000_0000_1f40), // configuration word (any value)
		func() []byte { x := li.Bytes32(); return x[:] }(),
		wd("25000000000000000000000000"), // liquidity rate 2.5% = 0.025e27 (ray)
		func() []byte { x := ray.Bytes32(); return x[:] }(),
		wd("40000000000000000000000000"), // variable rate 4%
		w32(0),                           // stable rate (deprecated)
		w32(1_760_000_000),               // lastUpdateTimestamp
		w32(7),                           // id
		aw(aTok), aw(sDebt), aw(vDebt), aw(ad(5)), w32(0), w32(0), w32(0),
	}, nil)
	r, err := ParseReserveData(b, asset)
	if err != nil {
		t.Fatal(err)
	}
	if r.ID != 7 || r.LastUpdate != 1_760_000_000 || r.AToken != aTok || r.VDebt != vDebt || !r.LiquidityIndex.Eq(li) ||
		!r.VariableBorrowIndex.Eq(ray) || r.LiquidityRate.Dec() != "25000000000000000000000000" || r.VariableBorrowRate.Dec() != "40000000000000000000000000" {
		t.Fatalf("parsed %+v", r)
	}
	if _, err := ParseReserveData(b[:14*32], asset); err == nil {
		t.Fatal("short answer must fail")
	}
	bad := append([]byte{}, b...)
	copy(bad[7*32:], w32(128)) // id beyond MAX_RESERVES_COUNT
	if _, err := ParseReserveData(bad, asset); err == nil {
		t.Fatal("id 128 must fail")
	}
}

func TestParseReservesList(t *testing.T) {
	b := bytes.Join([][]byte{w32(0x20), w32(2), aw(ad(1)), aw(ad(2))}, nil)
	got, err := ParseReservesList(b)
	if err != nil || len(got) != 2 || got[0] != ad(1) || got[1] != ad(2) {
		t.Fatalf("%v %v", got, err)
	}
	if _, err := ParseReservesList(bytes.Join([][]byte{w32(0x20), w32(3), aw(ad(1))}, nil)); err == nil {
		t.Fatal("length past the end must fail")
	}
}

// Bit layout from UserConfiguration.sol: reserve id i -> bit 2i borrowing,
// bit 2i+1 collateral. Worked by hand:
//
//	cfg = 0b10_0000_0110 (= 0x206)
//	bit 1 -> id0 collateral; bit 2 -> id1 borrowing; bit 9 -> id4 collateral
func TestConfigBitsAndBuildUser(t *testing.T) {
	cfg := *uint256.NewInt(0x206)
	for _, c := range []struct {
		id         uint16
		borrow, cl bool
	}{{0, false, true}, {1, true, false}, {2, false, false}, {4, false, true}} {
		if IsBorrowing(&cfg, c.id) != c.borrow || IsCollateral(&cfg, c.id) != c.cl {
			t.Errorf("id %d: borrow %v coll %v", c.id, IsBorrowing(&cfg, c.id), IsCollateral(&cfg, c.id))
		}
	}
	high := new(uint256.Int).Lsh(uint256.NewInt(1), 254) // id 127 borrowing
	if !IsBorrowing(high, 127) || IsCollateral(high, 127) {
		t.Fatal("id 127 bits")
	}
	u := BuildUser(cfg, 1, []uint16{4, 2, 1, 0}, func(id uint16) uint256.Int { return *uint256.NewInt(uint64(100 + id)) },
		func(id uint16) uint256.Int { return *uint256.NewInt(uint64(200 + id)) })
	if fmt.Sprint(u.Coll) != "[{0 [100 0 0 0]} {4 [104 0 0 0]}]" || fmt.Sprint(u.Debt) != "[{1 [201 0 0 0]}]" || !u.Borrowing() {
		t.Fatalf("built %s", u.String())
	}
	collOnly := User{Config: *uint256.NewInt(0x2)}
	if collOnly.Borrowing() {
		t.Fatal("collateral-only user is not borrowing")
	}
}

func TestLogUsers(t *testing.T) {
	r, onBehalf, caller := ad(0x11), ad(0xa1), ad(0xc0)
	borrow := eth.Log{Topics: []string{TopicBorrow, at(r), at(onBehalf), eth.Hex(w32(0))}, Data: aw(caller)}
	if got := PoolLogUsers(borrow); len(got) != 1 || got[0] != onBehalf {
		t.Fatalf("borrow users %v", got)
	}
	liq := eth.Log{Topics: []string{TopicLiquidationCall, at(ad(1)), at(ad(2)), at(onBehalf)}}
	if got := PoolLogUsers(liq); len(got) != 1 || got[0] != onBehalf {
		t.Fatalf("liquidation users %v", got)
	}
	emode := eth.Log{Topics: []string{TopicUserEModeSet, at(onBehalf)}}
	if got := PoolLogUsers(emode); len(got) != 1 || got[0] != onBehalf {
		t.Fatalf("emode users %v", got)
	}
	mint := eth.Log{Topics: []string{TopicTransfer, at(Addr{}), at(onBehalf)}}
	if got := TransferUsers(mint); len(got) != 1 || got[0] != onBehalf {
		t.Fatalf("mint users %v (zero address must be left out)", got)
	}
	if PoolLogUsers(eth.Log{Topics: []string{TopicTransfer, at(ad(1)), at(ad(2))}}) != nil {
		t.Fatal("Transfer is not a Pool event")
	}
}

func TestReserveUpdateAndRevert(t *testing.T) {
	s := NewState()
	base := Reserve{Asset: ad(1), AToken: ad(2), VDebt: ad(3), ID: 0, LastUpdate: 100}
	base.LiquidityIndex.SetUint64(10)
	if err := s.ReplaceReserves([]Reserve{base}); err != nil {
		t.Fatal(err)
	}
	s.BeginBlock(5)
	ev := eth.Log{Topics: []string{TopicReserveDataUpdated, at(ad(1))},
		Data: bytes.Join([][]byte{w32(1), w32(0), w32(3), w32(11), w32(22)}, nil)}
	if err := s.ApplyReserveDataUpdated(ev, 110); err != nil {
		t.Fatal(err)
	}
	r := s.Reserves[ad(1)]
	if r.LiquidityRate.Uint64() != 1 || r.VariableBorrowRate.Uint64() != 3 || r.LiquidityIndex.Uint64() != 11 ||
		r.VariableBorrowIndex.Uint64() != 22 || r.LastUpdate != 110 {
		t.Fatalf("after event %+v", r)
	}
	s.SetUser(ad(0xa1), User{Config: *uint256.NewInt(2), Coll: []Bal{{0, *uint256.NewInt(5)}}})
	if err := s.ReplaceReserves([]Reserve{base, {Asset: ad(9), AToken: ad(8), VDebt: ad(7), ID: 1}}); err != nil {
		t.Fatal(err)
	}
	if s.ReserveByToken(ad(8)) == nil || len(s.IDs()) != 2 {
		t.Fatal("new reserve not indexed")
	}
	unknown := eth.Log{Topics: []string{TopicReserveDataUpdated, at(ad(0x55))}, Data: make([]byte, 160)}
	if err := s.ApplyReserveDataUpdated(unknown, 110); err == nil {
		t.Fatal("unknown reserve must fail")
	}
	s.Revert(5)
	if r := s.Reserves[ad(1)]; r.LiquidityIndex.Uint64() != 10 || r.LastUpdate != 100 || len(s.Reserves) != 1 ||
		s.ReserveByToken(ad(8)) != nil || s.ReserveByToken(ad(2)) != r || len(s.Users) != 0 {
		t.Fatalf("after revert: %+v, %d reserves, %d users", r, len(s.Reserves), len(s.Users))
	}
	if err := s.ReplaceReserves([]Reserve{base, {Asset: ad(9), ID: 0}}); err == nil {
		t.Fatal("duplicate id must fail")
	}
}
