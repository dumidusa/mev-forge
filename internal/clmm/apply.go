package clmm

// X5 step 2: keep a Snapshot exact from the pool's own logs, in (block, logIndex) order.
//
//   Swap  the event carries the state AFTER the swap: sqrtPriceX96, liquidity, tick -> copied as is
//   Mint  ticks lower / upper: liquidityGross += L, liquidityNet += L (lower) / -= L (upper);
//         active liquidity += L when lower <= tick < upper (UniswapV3Pool._modifyPosition)
//   Burn  the same with -L; liquidityGross 0 = the tick is cleared (its bitmap bit flips off); L = 0 is a poke
//   other events (Collect, Flash, fee / oracle settings, Slipstream staking) do not change what a swap reads,
//   except Slipstream's fee(), which can change with no pool event: the Book re-reads fees (book.go)
//
// Ticks outside the loaded bitmap words are not tracked (a swap there is refused anyway; a reload re-reads them).

import (
	"encoding/hex"
	"errors"
	"strconv"
	"strings"

	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/dumidu/mev-sim/internal/keccak"
	"github.com/holiman/uint256"
)

func topic(sig string) string {
	h := keccak.Sum256([]byte(sig))
	return "0x" + hex.EncodeToString(h[:])
}

// Event topics (keccak of the signature; identical for Uniswap V3 and Slipstream pools, apply_test.go pins them).
var (
	TopicSwap = topic("Swap(address,address,int256,int256,uint160,uint128,int24)")
	TopicMint = topic("Mint(address,address,int24,int24,uint128,uint256,uint256)")
	TopicBurn = topic("Burn(address,int24,int24,uint128,uint256,uint256)")
)

// ErrBadLog = a log that does not fit our copy (bad shape, liquidity underflow): reload the pool.
var ErrBadLog = errors.New("clmm: log does not fit the snapshot")

func topicInt(s string) (int, error) {
	b, err := eth.ParseBytes(s)
	if err != nil || len(b) != 32 {
		return 0, ErrBadLog
	}
	return smallInt(b)
}

func (s *Snapshot) inWords(tick int) bool {
	w := floorDiv(tick, s.TickSpacing) >> 8
	return w >= s.WordLo && w <= s.WordHi
}

func addSigned(a Signed, neg bool, d *uint256.Int) Signed { // a + (neg ? -d : d)
	if a.Neg == neg {
		a.Abs.Add(&a.Abs, d)
		return a
	}
	if !a.Abs.Lt(d) {
		a.Abs.Sub(&a.Abs, d)
		if a.Abs.IsZero() {
			a.Neg = false
		}
		return a
	}
	var r Signed
	r.Neg = neg
	r.Abs.Sub(d, &a.Abs)
	return r
}

// Apply updates the snapshot with one of its pool's logs (ignored = false: the log does not change swap state).
func (s *Snapshot) Apply(l eth.Log) (changed bool, err error) {
	if len(l.Topics) == 0 {
		return false, nil
	}
	switch strings.ToLower(l.Topics[0]) {
	case TopicSwap:
		if len(l.Data) < 160 {
			return false, ErrBadLog
		}
		var sp, liq uint256.Int
		sp.SetBytes32(l.Data[64:96])
		liq.SetBytes32(l.Data[96:128])
		tick, err := smallInt(l.Data[128:160])
		if err != nil || sp.Lt(MinSqrtRatio) || !sp.Lt(MaxSqrtRatio) || liq.Gt(maxU128) {
			return false, ErrBadLog
		}
		s.SqrtPriceX96, s.Liquidity, s.Tick = sp, liq, tick
		return true, nil
	case TopicMint, TopicBurn:
		mint := strings.ToLower(l.Topics[0]) == TopicMint
		if len(l.Topics) < 4 {
			return false, ErrBadLog
		}
		lower, err1 := topicInt(l.Topics[2])
		upper, err2 := topicInt(l.Topics[3])
		at := 0 // Burn data: (amount, amount0, amount1)
		if mint {
			at = 32 // Mint data: (sender, amount, amount0, amount1)
		}
		if err1 != nil || err2 != nil || lower >= upper || len(l.Data) < at+32 || s.Gross == nil {
			return false, ErrBadLog
		}
		var amt uint256.Int
		amt.SetBytes32(l.Data[at : at+32])
		if amt.IsZero() {
			return false, nil // a poke (fees only)
		}
		if err := s.modify(lower, upper, &amt, !mint); err != nil {
			return false, err
		}
		return true, nil
	}
	return false, nil
}

func (s *Snapshot) modify(lower, upper int, amt *uint256.Int, burn bool) error {
	if lower <= s.Tick && s.Tick < upper {
		if burn {
			if s.Liquidity.Lt(amt) {
				return ErrBadLog
			}
			s.Liquidity.Sub(&s.Liquidity, amt)
		} else if s.Liquidity.Add(&s.Liquidity, amt); s.Liquidity.Gt(maxU128) {
			return ErrBadLog
		}
	}
	for _, e := range []struct {
		tick  int
		upper bool
	}{{lower, false}, {upper, true}} {
		if !s.inWords(e.tick) {
			continue
		}
		g := s.Gross[e.tick]
		if burn {
			if g.Lt(amt) {
				return ErrBadLog
			}
			g.Sub(&g, amt)
		} else {
			g.Add(&g, amt)
		}
		// net: +L at lower, -L at upper (mint); the opposite for burn
		n := addSigned(s.Net[e.tick], e.upper != burn, amt)
		if g.IsZero() {
			if !n.Abs.IsZero() {
				return ErrBadLog // a cleared tick must have no net liquidity
			}
			delete(s.Gross, e.tick)
			delete(s.Net, e.tick)
			s.sorted = nil
			continue
		}
		if _, had := s.Gross[e.tick]; !had {
			s.sorted = nil // a new initialized tick
		}
		s.Gross[e.tick] = g
		s.Net[e.tick] = n
	}
	return nil
}

// Clone is a deep copy (a reload candidate or a frozen copy for a long computation).
func (s *Snapshot) Clone() *Snapshot {
	c := *s
	c.Net = make(map[int]Signed, len(s.Net))
	for k, v := range s.Net {
		c.Net[k] = v
	}
	if s.Gross != nil {
		c.Gross = make(map[int]uint256.Int, len(s.Gross))
		for k, v := range s.Gross {
			c.Gross[k] = v
		}
	}
	if s.sorted != nil {
		c.sorted = append(make([]int, 0, len(s.sorted)), s.sorted...)
	}
	return &c
}

// Diff lists what differs from want (a fresh Load at the same block), on the words both have loaded.
func (s *Snapshot) Diff(want *Snapshot) []string {
	var d []string
	if !s.SqrtPriceX96.Eq(&want.SqrtPriceX96) {
		d = append(d, "sqrtPriceX96 "+s.SqrtPriceX96.Dec()+" vs "+want.SqrtPriceX96.Dec())
	}
	if s.Tick != want.Tick {
		d = append(d, "tick")
	}
	if !s.Liquidity.Eq(&want.Liquidity) {
		d = append(d, "liquidity "+s.Liquidity.Dec()+" vs "+want.Liquidity.Dec())
	}
	if s.FeePips != want.FeePips || s.TickSpacing != want.TickSpacing {
		d = append(d, "fee / tickSpacing")
	}
	lo, hi := max(s.WordLo, want.WordLo), min(s.WordHi, want.WordHi)
	in := func(t int) bool { w := floorDiv(t, s.TickSpacing) >> 8; return w >= lo && w <= hi }
	for t, n := range want.Net {
		if !in(t) {
			continue
		}
		ours, ok := s.Net[t]
		g, wg := s.Gross[t], want.Gross[t]
		if !ok || ours.Neg != n.Neg || !ours.Abs.Eq(&n.Abs) || (s.Gross != nil && !g.Eq(&wg)) {
			d = append(d, "tick "+strconv.Itoa(t))
		}
	}
	for t := range s.Net {
		if _, ok := want.Net[t]; !ok && in(t) {
			d = append(d, "tick "+strconv.Itoa(t)+" (extra)")
		}
	}
	return d
}
