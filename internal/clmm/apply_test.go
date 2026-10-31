package clmm

import (
	"errors"
	"math/rand"
	"testing"

	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/holiman/uint256"
)

// Known topic0 of the Uniswap V3 pool events (the same in every v3 indexer / Etherscan).
func TestTopics(t *testing.T) {
	for got, want := range map[string]string{
		TopicSwap: "0xc42079f94a6350d7e6235f29174924f928cc2ac818eb64fed8004e115fbcca67",
		TopicMint: "0x7a53080ba414158be7ec69b987b5fb7d07dee101fe85488f0853ae16239d0bde",
		TopicBurn: "0x0c396cd989a39f4459b5fa1aed6a9a8dcdbc45908acfd67e028cd568da98982c",
	} {
		if got != want {
			t.Fatalf("%s want %s", got, want)
		}
	}
}

func hexWord(v int) string { return eth.Hex(word32(v)) }

func u256Word(v *uint256.Int) []byte { b := v.Bytes32(); return b[:] }

func swapLog(pool string, sp *uint256.Int, liq uint64, tick int) eth.Log {
	d := append(append(word32(-5), word32(7)...), u256Word(sp)...)
	d = append(append(d, word32(int(liq))...), word32(tick)...)
	return eth.Log{Address: pool, Topics: []string{TopicSwap, hexWord(1), hexWord(2)}, Data: d}
}

func mintLog(pool string, lower, upper int, amt uint64) eth.Log {
	d := append(append(append(word32(9), word32(int(amt))...), word32(1)...), word32(1)...)
	return eth.Log{Address: pool, Topics: []string{TopicMint, hexWord(3), hexWord(lower), hexWord(upper)}, Data: d}
}

func burnLog(pool string, lower, upper int, amt uint64) eth.Log {
	d := append(append(word32(int(amt)), word32(1)...), word32(1)...)
	return eth.Log{Address: pool, Topics: []string{TopicBurn, hexWord(3), hexWord(lower), hexWord(upper)}, Data: d}
}

type pos struct {
	lo, hi int
	l      uint64
}

// fromPositions builds a snapshot from scratch: the reference that Apply must reproduce
func fromPositions(ps []pos, sp *uint256.Int, tick, spacing, wlo, whi int) *Snapshot {
	s := &Snapshot{Tick: tick, FeePips: 3000, TickSpacing: spacing, WordLo: wlo, WordHi: whi,
		Net: map[int]Signed{}, Gross: map[int]uint256.Int{}}
	s.SqrtPriceX96.Set(sp)
	for _, p := range ps {
		if p.l == 0 {
			continue
		}
		a := uint256.NewInt(p.l)
		if p.lo <= tick && tick < p.hi {
			s.Liquidity.Add(&s.Liquidity, a)
		}
		for _, e := range []struct {
			t   int
			neg bool
		}{{p.lo, false}, {p.hi, true}} {
			if !s.inWords(e.t) {
				continue
			}
			g := s.Gross[e.t]
			g.Add(&g, a)
			s.Gross[e.t] = g
			s.Net[e.t] = addSigned(s.Net[e.t], e.neg, a)
		}
	}
	return s
}

// Hand case on the pool of clmm_test.go (spacing 60, [-600, 600] x 2e18 + [-60, 60] x 1e18, tick 0, L 3e18).
func TestApplyHand(t *testing.T) {
	ps := []pos{{-600, 600, 2e18}, {-60, 60, 1e18}}
	s := fromPositions(ps, q96, 0, 60, -1, 0)
	if s.Liquidity.Uint64() != 3e18 {
		t.Fatal(s.Liquidity.Dec())
	}
	// Mint [-60, 120] x 5e17 at tick 0: in range -> L 3.5e18; tick 120 is new (gross 5e17, net -5e17)
	if ch, err := s.Apply(mintLog("p", -60, 120, 5e17)); !ch || err != nil {
		t.Fatal(err)
	}
	g, n := s.Gross[120], s.Net[120]
	if s.Liquidity.Uint64() != 35e17 || g.Uint64() != 5e17 || !n.Neg || n.Abs.Uint64() != 5e17 {
		t.Fatalf("mint: L %s tick 120 %+v %+v", s.Liquidity.Dec(), g, n)
	}
	// Burn [-60, 60] x 1e18: L 2.5e18, tick 60 cleared (gross 1e18 - 1e18 = 0), -60 keeps 5e17
	if ch, err := s.Apply(burnLog("p", -60, 60, 1e18)); !ch || err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Net[60]; ok || s.Liquidity.Uint64() != 25e17 {
		t.Fatalf("burn: tick 60 must be cleared, L %s", s.Liquidity.Dec())
	}
	n = s.Net[-60]
	if n.Neg || n.Abs.Uint64() != 5e17 {
		t.Fatalf("tick -60 net %+v", n)
	}
	if ch, _ := s.Apply(burnLog("p", -600, 600, 0)); ch {
		t.Fatal("a burn of 0 is a poke: no change")
	}
	// a Swap log sets the state it carries
	r, _ := SqrtRatioAtTick(-169)
	if ch, err := s.Apply(swapLog("p", r, 2e18, -169)); !ch || err != nil || s.Tick != -169 || !s.SqrtPriceX96.Eq(r) {
		t.Fatal(err)
	}
	// a mint far away (word -4, not loaded): liquidity rule only, no tick tracked
	if _, err := s.Apply(mintLog("p", -60000, -59940, 1)); err != nil || len(s.Net) != 4 {
		t.Fatalf("%v %d", err, len(s.Net))
	}
	// burn more than the tick holds = our copy is wrong -> ErrBadLog (the Book reloads)
	if _, err := s.Apply(burnLog("p", -60, 120, 9e17)); !errors.Is(err, ErrBadLog) {
		t.Fatalf("want ErrBadLog, got %v", err)
	}
	for _, bad := range []eth.Log{
		{Topics: []string{TopicSwap}, Data: make([]byte, 64)},             // short
		{Topics: []string{TopicMint, hexWord(0), hexWord(60)}, Data: nil}, // no upper
		mintLog("p", 120, 60, 1),                                          // lower >= upper
	} {
		if _, err := s.Apply(bad); !errors.Is(err, ErrBadLog) {
			t.Fatalf("bad log accepted: %+v", bad)
		}
	}
	if ch, err := s.Apply(eth.Log{Topics: []string{"0x" + "11"}}); ch || err != nil {
		t.Fatal("other events are ignored")
	}
}

// Property: any sequence of Mint / Burn / Swap logs == the snapshot rebuilt from the final positions
// (same state, same quotes). 3,000 random steps on spacing 10 over words -2..1, fixed seed; half the burns
// empty a position, so ticks get cleared and re-initialized.
func TestApplyMatchesRebuild(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	const spacing = 10
	ps := []pos{{-5000, 5000, 1e18}}
	tick := 0
	sp := new(uint256.Int).Set(q96)
	s := fromPositions(ps, sp, tick, spacing, -2, 1)
	tickAt := func() int { return spacing * (rng.Intn(1200) - 600) } // inside words -2..1 (ticks -5120..5110)
	for i := 0; i < 3000; i++ {
		switch rng.Intn(3) {
		case 0: // mint a new position
			lo := tickAt()
			hi := lo + spacing*(1+rng.Intn(80))
			if rng.Intn(10) == 0 {
				hi = lo + spacing*(1+rng.Intn(400)) // some reach outside the loaded words
			}
			switch rng.Intn(4) { // edges: the price sits exactly on the new position's lower / upper tick
			case 0:
				lo = floorDiv(tick, spacing) * spacing
				hi = lo + spacing*(1+rng.Intn(80))
			case 1:
				hi = floorDiv(tick, spacing) * spacing
				lo = hi - spacing*(1+rng.Intn(80))
			}
			amt := uint64(1 + rng.Intn(1e9))
			ps = append(ps, pos{lo, hi, amt})
			if _, err := s.Apply(mintLog("p", lo, hi, amt)); err != nil {
				t.Fatalf("step %d mint: %v", i, err)
			}
		case 1: // burn part of an existing one
			k := rng.Intn(len(ps))
			if ps[k].l == 0 {
				continue
			}
			amt := 1 + uint64(rng.Int63n(int64(ps[k].l)))
			if rng.Intn(2) == 0 {
				amt = ps[k].l // burn it all: its ticks clear when no other position uses them
			}
			ps[k].l -= amt
			if _, err := s.Apply(burnLog("p", ps[k].lo, ps[k].hi, amt)); err != nil {
				t.Fatalf("step %d burn: %v", i, err)
			}
		case 2: // a swap moved the price: the event carries tick, price and the pool's active liquidity
			tick = tickAt()
			if rng.Intn(2) == 0 {
				tick += rng.Intn(spacing) // half the time exactly on a tick of the spacing
			}
			r, _ := SqrtRatioAtTick(tick)
			sp = new(uint256.Int).AddUint64(r, uint64(rng.Intn(1000)))
			want := fromPositions(ps, sp, tick, spacing, -2, 1)
			if _, err := s.Apply(swapLog("p", sp, want.Liquidity.Uint64(), tick)); err != nil {
				t.Fatalf("step %d swap: %v", i, err)
			}
		}
		if i%100 == 99 {
			want := fromPositions(ps, sp, tick, spacing, -2, 1)
			if len(want.Net) != len(want.Gross) {
				t.Fatal("reference broken")
			}
			if d := s.Diff(want); len(d) > 0 {
				t.Fatalf("step %d: %v", i, d[:min(5, len(d))])
			}
			for _, z := range []bool{true, false} {
				q1, e1 := s.Clone().ExactIn(uint256.NewInt(1e12), z)
				q2, e2 := want.ExactIn(uint256.NewInt(1e12), z)
				if (e1 == nil) != (e2 == nil) || (e1 == nil && !q1.Out.Eq(q2.Out)) {
					t.Fatalf("step %d quote: %v %v / %v %v", i, q1.Out, e1, q2.Out, e2)
				}
			}
		}
	}
}
