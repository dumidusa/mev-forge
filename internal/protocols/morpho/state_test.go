package morpho

import (
	"errors"
	"testing"

	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/holiman/uint256"
)

// All expected numbers below were computed by hand (Python big integers) from
// the SharesMathLib formulas: up(x,y,d) = (x*y + d-1) / d, with virtual
// shares 1e6 and virtual assets 1.

func u(s string) *uint256.Int { return uint256.MustFromDecimal(s) }

func TestSharesMath(t *testing.T) {
	// 250e9 shares of a market with 1,000,000 assets / 1e12 shares.
	got, _ := ToAssetsUp(u("250000000000"), u("1000000"), u("1000000000000"))
	if got.Dec() != "250000" {
		t.Fatalf("toAssetsUp = %s, want 250000", got.Dec())
	}
	// After 1,000 of interest the same shares owe more; up and down differ by 1.
	up, _ := ToAssetsUp(u("250000000000"), u("1001000"), u("1000000000000"))
	dn, _ := ToAssetsDown(u("250000000000"), u("1001000"), u("1000000000000"))
	if up.Dec() != "250250" || dn.Dec() != "250249" {
		t.Fatalf("up %s down %s, want 250250 / 250249", up.Dec(), dn.Dec())
	}
	// Empty market: 1 asset = 1e6 shares.
	sh, _ := ToSharesUp(u("1000000000"), u("0"), u("0"))
	if sh.Dec() != "1000000000000000" {
		t.Fatalf("toSharesUp on empty market = %s", sh.Dec())
	}
}

// ---- a tiny log builder -----------------------------------------------------

var (
	usdc   = addr(0x11)
	weth   = addr(0x22)
	oracle = addr(0x33)
	irm    = addr(0x44)
	alice  = addr(0xa1)
	bob    = addr(0xb0)
	bot    = addr(0xbb)
)

func addr(b byte) Addr {
	var a Addr
	for i := range a {
		a[i] = b
	}
	return a
}

func aTopic(a Addr) string { var w [32]byte; copy(w[12:], a[:]); return eth.Hex(w[:]) }
func addrWord(a Addr) *uint256.Int {
	var w [32]byte
	copy(w[12:], a[:])
	return new(uint256.Int).SetBytes32(w[:])
}

func data(ws ...*uint256.Int) []byte {
	var out []byte
	for _, w := range ws {
		b := w.Bytes32()
		out = append(out, b[:]...)
	}
	return out
}

func mkLog(topic string, id ID, topics []string, ws ...*uint256.Int) eth.Log {
	return eth.Log{Topics: append([]string{topic, id.String()}, topics...), Data: data(ws...)}
}

func params() MarketParams {
	return MarketParams{LoanToken: usdc, CollateralToken: weth, Oracle: oracle, IRM: irm, LLTV: *u("860000000000000000")}
}

func mustApply(t *testing.T, s *State, l eth.Log, ts uint64) {
	t.Helper()
	if err := s.Apply(l, ts); err != nil {
		t.Fatal(err)
	}
}

func createLog(p MarketParams) eth.Log {
	return mkLog(TopicCreateMarket, p.ID(), nil, addrWord(p.LoanToken), addrWord(p.CollateralToken),
		addrWord(p.Oracle), addrWord(p.IRM), &p.LLTV)
}

// One market's whole life: create, lend, collateral, borrow, interest, repay,
// two liquidations (the second leaves bad debt).
func TestLifecycle(t *testing.T) {
	s := NewState()
	p := params()
	id := p.ID()
	k := PosKey{id, alice}
	z := u("0")

	mustApply(t, s, createLog(p), 1000)
	mustApply(t, s, mkLog(TopicSupply, id, []string{aTopic(bob), aTopic(bob)}, u("10000000000"), u("10000000000000000")), 1002)
	mustApply(t, s, mkLog(TopicSupplyCollateral, id, []string{aTopic(alice), aTopic(alice)}, u("2000000000000000000")), 1004)
	// borrow 1,000 USDC (6 decimals) on an empty borrow side -> 1e15 shares
	mustApply(t, s, mkLog(TopicBorrow, id, []string{aTopic(alice), aTopic(alice)}, addrWord(alice), u("1000000000"), u("1000000000000000")), 1006)
	// 10 USDC of interest
	mustApply(t, s, mkLog(TopicAccrueInterest, id, nil, u("317097919"), u("10000000"), z), 1008)

	owe, _ := s.BorrowAssets(k)
	if owe.Dec() != "1010000000" {
		t.Fatalf("after interest alice owes %s, want 1010000000", owe.Dec())
	}
	if m := s.Markets[id]; m.LastUpdate != 1008 || m.TotalSupplyAssets.Dec() != "10010000000" {
		t.Fatalf("market %+v", m)
	}

	// repay 500 USDC = toSharesDown(500e6, 1010e6, 1e15) = 495049504955396 shares
	mustApply(t, s, mkLog(TopicRepay, id, []string{aTopic(alice), aTopic(alice)}, u("500000000"), u("495049504955396")), 1010)
	owe, _ = s.BorrowAssets(k)
	if owe.Dec() != "510000000" {
		t.Fatalf("after repay alice owes %s, want 510000000", owe.Dec())
	}

	// liquidation 1: repay 104950495044604 shares (= 106 USDC), seize 1.5 WETH
	mustApply(t, s, mkLog(TopicLiquidate, id, []string{aTopic(bot), aTopic(alice)},
		u("106000000"), u("104950495044604"), u("1500000000000000000"), z, z), 1012)
	m := s.Markets[id]
	if m.TotalBorrowAssets.Dec() != "404000000" || m.TotalBorrowShares.Dec() != "400000000000000" {
		t.Fatalf("after liq 1: assets %s shares %s", m.TotalBorrowAssets.Dec(), m.TotalBorrowShares.Dec())
	}

	// liquidation 2 takes the last 0.5 WETH: 3e14 shares repaid (303 USDC),
	// the remaining 1e14 shares (101 USDC) are bad debt paid by lenders
	mustApply(t, s, mkLog(TopicLiquidate, id, []string{aTopic(bot), aTopic(alice)},
		u("303000000"), u("300000000000000"), u("500000000000000000"), u("101000000"), u("100000000000000")), 1014)
	m = s.Markets[id]
	if !m.TotalBorrowAssets.IsZero() || !m.TotalBorrowShares.IsZero() || m.TotalSupplyAssets.Dec() != "9909000000" {
		t.Fatalf("after liq 2: borrow %s/%s supply %s", m.TotalBorrowAssets.Dec(), m.TotalBorrowShares.Dec(), m.TotalSupplyAssets.Dec())
	}
	if _, ok := s.Positions[k]; ok {
		t.Fatal("empty position should be removed")
	}
}

func TestRevertRestoresExactState(t *testing.T) {
	s := NewState()
	p := params()
	id := p.ID()
	k := PosKey{id, alice}

	s.BeginBlock(10)
	mustApply(t, s, createLog(p), 1000)
	mustApply(t, s, mkLog(TopicSupplyCollateral, id, []string{aTopic(alice), aTopic(alice)}, u("2000000000000000000")), 1000)
	s.BeginBlock(11)
	mustApply(t, s, mkLog(TopicBorrow, id, []string{aTopic(alice), aTopic(alice)}, addrWord(alice), u("1000000000"), u("1000000000000000")), 1002)
	mustApply(t, s, mkLog(TopicWithdrawCollateral, id, []string{aTopic(alice), aTopic(alice)}, addrWord(alice), u("500000000000000000")), 1002)

	s.Revert(11) // block 11 was dropped by a reorg
	pos := s.Positions[k]
	if pos == nil || !pos.BorrowShares.IsZero() || pos.Collateral.Dec() != "2000000000000000000" {
		t.Fatalf("after revert 11: %+v", pos)
	}
	if mk := s.Markets[id]; !mk.TotalBorrowAssets.IsZero() || mk.LastUpdate != 1000 {
		t.Fatalf("market after revert 11: %+v", mk)
	}
	s.Revert(10)
	if len(s.Markets) != 0 || len(s.Positions) != 0 {
		t.Fatalf("after revert 10: %d markets %d positions", len(s.Markets), len(s.Positions))
	}
}

func TestErrors(t *testing.T) {
	s := NewState()
	p := params()
	id := p.ID()

	err := s.Apply(mkLog(TopicBorrow, id, []string{aTopic(alice), aTopic(alice)}, addrWord(alice), u("1"), u("1")), 1)
	if !errors.Is(err, ErrUnknownMarket) {
		t.Fatalf("borrow on unknown market: %v", err)
	}
	mustApply(t, s, createLog(p), 1)
	err = s.Apply(mkLog(TopicWithdrawCollateral, id, []string{aTopic(alice), aTopic(alice)}, addrWord(alice), u("5")), 2)
	if !errors.Is(err, ErrInconsistent) {
		t.Fatalf("withdraw more than we know: %v", err)
	}
	bad := createLog(p)
	bad.Topics[1] = ID{1}.String()
	if err := s.Apply(bad, 1); err == nil {
		t.Fatal("CreateMarket with wrong id must fail")
	}
	short := mkLog(TopicRepay, id, []string{aTopic(alice), aTopic(alice)}, u("1"))
	if err := s.Apply(short, 2); err == nil {
		t.Fatal("Repay with 1 data word must fail")
	}
}
