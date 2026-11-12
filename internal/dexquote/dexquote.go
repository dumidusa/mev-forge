// Package dexquote prices the sale of seized collateral on Base DEXes with
// the DEXes' own quoter contracts (eth_call = the real swap math, ticks
// included). It is the Go copy of tools/liq_net_stage2.py (R1, study 07):
// same venues, same routes (direct + 2 hops via WETH / USDC), same sizes.
//
// Quoters are not views (they revert internally), but eth_call never
// commits, so they are safe to batch through Multicall3 with allowFailure.
// Not on the hot path: the detector hands hits to a worker goroutine.
package dexquote

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync/atomic"

	"github.com/dumidu/mev-sim/internal/multicall"
	"github.com/holiman/uint256"
)

type Addr [20]byte

func (a Addr) String() string { return "0x" + hex.EncodeToString(a[:]) }

func ParseAddr(s string) (Addr, error) {
	var a Addr
	b, err := hex.DecodeString(strings.TrimPrefix(strings.ToLower(s), "0x"))
	if err != nil || len(b) != 20 {
		return a, fmt.Errorf("bad address %q", s)
	}
	copy(a[:], b)
	return a, nil
}

type Kind uint8

const (
	V3      Kind = iota // Uniswap V3 QuoterV2, param = fee tier (uint24)
	CL                  // Aerodrome Slipstream QuoterV2, param = tick spacing (int24)
	Solidly             // Aerodrome V2 Router.getAmountsOut, param = stable (0/1)
)

// Selectors, checked with pycryptodome (dexquote_test.go) and equal to
// tools/liq_net_stage2.py SEL_*.
var (
	selV3Single = []byte{0xc6, 0xa5, 0x02, 0x6a} // quoteExactInputSingle((address,address,uint256,uint24,uint160))
	selCLSingle = []byte{0x9e, 0x7d, 0xef, 0xe6} // quoteExactInputSingle((address,address,uint256,int24,uint160))
	selPath     = []byte{0xcd, 0xca, 0x17, 0x53} // quoteExactInput(bytes,uint256)
	selSolidly  = []byte{0x55, 0x09, 0xa1, 0xac} // getAmountsOut(uint256,(address,address,bool,address)[])
)

type Venue struct {
	Name    string
	Kind    Kind
	Quoter  string // quoter / router address
	Factory Addr   // Solidly only: the pool factory in each route hop
	Params  []int64
}

// BaseVenues lists the R1 venues; addresses come from the chain config. Fee tiers and tick spacings are protocol
// constants (same as R1). A venue whose config key is absent is left out (chain #2 has other DEXes: a Uniswap V3
// fork goes under "univ3_quoter_v2"); no venue at all = an error (no sale can be priced).
func BaseVenues(addr func(name string) string) ([]Venue, error) {
	cl := []int64{1, 10, 50, 100, 200, 2000}
	var out []Venue
	if q := addr("univ3_quoter_v2"); q != "" {
		out = append(out, Venue{Name: "univ3", Kind: V3, Quoter: q, Params: []int64{100, 500, 3000, 10000}})
	}
	for _, v := range []struct{ name, key string }{{"slip", "slipstream_quoter"}, {"slip-caps", "slipstream_caps_quoter"},
		{"slip-g3", "slipstream_g3_quoter"}} {
		if q := addr(v.key); q != "" {
			out = append(out, Venue{Name: v.name, Kind: CL, Quoter: q, Params: cl})
		}
	}
	if r, f := addr("aerodrome_router"), addr("aerodrome_pool_factory"); r != "" || f != "" {
		fac, err := ParseAddr(f)
		if err != nil || r == "" {
			return nil, fmt.Errorf("dexquote: Aerodrome V2 needs aerodrome_router + aerodrome_pool_factory (%v)", err)
		}
		out = append(out, Venue{Name: "aero-v2", Kind: Solidly, Quoter: r, Factory: fac, Params: []int64{0, 1}})
	}
	if len(out) == 0 {
		return nil, errors.New("dexquote: no DEX quoter address in the config")
	}
	return out, nil
}

type Hop struct {
	In, Out Addr
	Param   int64
}

type Route struct {
	Venue *Venue
	Hops  []Hop
}

func (r Route) Key() string {
	var b strings.Builder
	b.WriteString(r.Venue.Name)
	for _, h := range r.Hops {
		fmt.Fprintf(&b, ":%s-%d", h.In, h.Param)
	}
	b.WriteString(">" + r.Hops[len(r.Hops)-1].Out.String())
	return b.String()
}

// Label is a short readable route, e.g. "univ3 cbXRP -3000-> WETH -500-> USDC".
func (r Route) Label(sym func(Addr) string) string {
	s := r.Venue.Name + " " + sym(r.Hops[0].In)
	for _, h := range r.Hops {
		s += fmt.Sprintf(" -%d-> %s", h.Param, sym(h.Out))
	}
	return s
}

func w32(v *uint256.Int) []byte { b := v.Bytes32(); return b[:] }
func wAddr(a Addr) []byte       { var b [32]byte; copy(b[12:], a[:]); return b[:] }
func wU(n int64) []byte {
	var x uint256.Int
	if n < 0 { // two's complement (int24 tick spacings are positive in practice)
		x.SetUint64(uint64(-n))
		x.Neg(&x)
	} else {
		x.SetUint64(uint64(n))
	}
	return w32(&x)
}

// Calldata quotes `amount` of Hops[0].In along the route.
func (r Route) Calldata(amount *uint256.Int) []byte {
	v := r.Venue
	var out []byte
	switch {
	case v.Kind == Solidly:
		out = append(out, selSolidly...)
		out = append(out, w32(amount)...)
		out = append(out, wU(0x40)...)
		out = append(out, wU(int64(len(r.Hops)))...)
		for _, h := range r.Hops {
			out = append(out, wAddr(h.In)...)
			out = append(out, wAddr(h.Out)...)
			out = append(out, wU(h.Param)...)
			out = append(out, wAddr(v.Factory)...)
		}
	case len(r.Hops) == 1:
		sel := selV3Single
		if v.Kind == CL {
			sel = selCLSingle
		}
		h := r.Hops[0]
		out = append(out, sel...)
		out = append(out, wAddr(h.In)...)
		out = append(out, wAddr(h.Out)...)
		out = append(out, w32(amount)...)
		out = append(out, wU(h.Param)...)
		out = append(out, wU(0)...) // sqrtPriceLimitX96 = 0: no limit
	default:
		path := append([]byte{}, r.Hops[0].In[:]...)
		for _, h := range r.Hops {
			p := uint32(h.Param) & 0xFFFFFF
			path = append(path, byte(p>>16), byte(p>>8), byte(p))
			path = append(path, h.Out[:]...)
		}
		out = append(out, selPath...)
		out = append(out, wU(0x40)...)
		out = append(out, w32(amount)...)
		out = append(out, wU(int64(len(path)))...)
		out = append(out, path...)
		out = append(out, make([]byte, (32-len(path)%32)%32)...)
	}
	return out
}

// Decode reads amountOut from a quoter answer (ok = false: no answer).
func (r Route) Decode(b []byte) (*uint256.Int, bool) {
	word := func(i int) *uint256.Int {
		if len(b) < 32*(i+1) {
			return nil
		}
		return new(uint256.Int).SetBytes32(b[32*i : 32*i+32])
	}
	if r.Venue.Kind == Solidly { // (offset, n, amounts[0..n-1]) -> last amount
		n := word(1)
		if n == nil || !n.IsUint64() || n.Uint64() < 2 || n.Uint64() > 8 {
			return nil, false
		}
		out := word(1 + int(n.Uint64()))
		return out, out != nil && !out.IsZero()
	}
	out := word(0)
	return out, out != nil && !out.IsZero()
}

// maxSwapGas: a quoter gas estimate above this is not trusted (a swap that big would not fit our gas limit anyway).
const maxSwapGas = 3_000_000

// DecodeGas reads the quoter's gasEstimate (W6.7): head word 3 of a Uniswap V3 / Slipstream QuoterV2 answer, for a
// single hop and a path alike. 0 = unknown (Aerodrome V2 has none, a short or implausible answer).
func (r Route) DecodeGas(b []byte) uint64 {
	if r.Venue.Kind == Solidly || len(b) < 128 {
		return 0
	}
	g := new(uint256.Int).SetBytes32(b[96:128])
	if !g.IsUint64() || g.Uint64() == 0 || g.Uint64() > maxSwapGas {
		return 0
	}
	return g.Uint64()
}

// Quoter finds and caches routes per (collateral, loan) pair.
type Quoter struct {
	RPC       multicall.Caller
	Multicall string
	Venues    []Venue
	Mids      []Addr      // WETH, USDC
	Chunk     int         // quotes per multicall (each can use ~100-300k gas)
	Keep      int         // routes kept per pair
	Local     LocalQuoter // X5: answered locally first when set (nil = every quote via eth_call)

	routes map[[2]Addr][]Route

	learned atomic.Int64 // largest batch that worked after an "out of gas" refusal (0 = none yet)
}

// outOfGas: the provider's eth_call gas cap refused the whole multicall (2026-11-09 Oracle dry run, dRPC free:
// "rpc error -32003: out of gas" on 364 of 419 simulate skips with 40 quotes per call). Not a revert of one quote:
// those come back per call (allowFailure).
func outOfGas(err error) bool {
	m := strings.ToLower(err.Error())
	return strings.Contains(m, "out of gas") || strings.Contains(m, "gas required exceeds") || strings.Contains(m, "-32003")
}

// doSplit runs one multicall; if the provider refuses it for gas, it splits it in halves (at most log2(n)
// levels, each half retried once per level) and remembers the size that worked for the next calls.
func (x *Quoter) doSplit(ctx context.Context, calls []multicall.Call, block any) ([]multicall.Result, error) {
	res, err := multicall.Do(ctx, x.RPC, x.Multicall, calls, block)
	if err == nil || len(calls) < 2 || !outOfGas(err) {
		return res, err
	}
	half := len(calls) / 2
	if l := x.learned.Load(); l == 0 || int64(half) < l {
		x.learned.Store(int64(half))
	}
	a, err := x.doSplit(ctx, calls[:half], block)
	if err != nil {
		return nil, err
	}
	b, err := x.doSplit(ctx, calls[half:], block)
	if err != nil {
		return nil, err
	}
	return append(a, b...), nil
}

type q struct {
	r   Route
	amt *uint256.Int
}

// run quotes qs at blockHash; local = ask x.Local first (BestOut: the same few routes again and again).
// Route discovery (Routes, once per pair, ~70 candidates) always uses the quoter contracts: it would make
// the book load every candidate pool.
func (x *Quoter) run(ctx context.Context, qs []q, blockHash string, local bool) ([]*uint256.Int, []uint64, error) {
	out := make([]*uint256.Int, len(qs))
	gas := make([]uint64, len(qs)) // W6.7: the quoter's swap gas estimate (0 = unknown: local quote, Aerodrome V2)
	idx := make([]int, 0, len(qs)) // the quotes that still need the quoter contract
	for i, c := range qs {
		if local && x.Local != nil {
			if v, ok := x.Local.QuoteRoute(ctx, c.r, c.amt, blockHash); ok {
				out[i] = v
				continue
			}
		}
		idx = append(idx, i)
	}
	chunk := x.Chunk
	if chunk <= 0 {
		chunk = 40
	}
	for at := 0; at < len(idx); at += chunk {
		if l := int(x.learned.Load()); l > 0 && l < chunk {
			chunk = l // a provider refused bigger batches ("out of gas"): use what worked, also mid-run
		}
		end := min(at+chunk, len(idx))
		calls := make([]multicall.Call, 0, end-at)
		for _, i := range idx[at:end] {
			calls = append(calls, multicall.Call{Target: qs[i].r.Venue.Quoter, Data: qs[i].r.Calldata(qs[i].amt)})
		}
		res, err := x.doSplit(ctx, calls, map[string]any{"blockHash": blockHash})
		if err != nil {
			return nil, nil, err
		}
		for k, r := range res {
			i := idx[at+k]
			if r.OK {
				if v, ok := qs[i].r.Decode(r.Data); ok {
					out[i], gas[i] = v, qs[i].r.DecodeGas(r.Data)
				}
			}
		}
	}
	return out, gas, nil
}

// Routes returns the best routes from coll to loan for selling `amount`
// (found once per pair at the first liquidation, then cached; same search
// as R1 discover(): every direct pool, plus per venue the best 2-hop path
// via each mid token).
func (x *Quoter) Routes(ctx context.Context, coll, loan Addr, amount *uint256.Int, blockHash string) ([]Route, error) {
	if x.routes == nil {
		x.routes = map[[2]Addr][]Route{}
	}
	key := [2]Addr{coll, loan}
	if r, ok := x.routes[key]; ok {
		return r, nil
	}
	// round 1: every direct pool + every first leg to a mid token
	var qs []q
	type leg struct {
		v   *Venue
		mid Addr
	}
	var legs []leg
	for i := range x.Venues {
		v := &x.Venues[i]
		for _, p := range v.Params {
			qs = append(qs, q{Route{v, []Hop{{coll, loan, p}}}, amount})
		}
	}
	nDirect := len(qs)
	for i := range x.Venues {
		v := &x.Venues[i]
		for _, mid := range x.Mids {
			if mid == coll || mid == loan {
				continue
			}
			legs = append(legs, leg{v, mid})
			for _, p := range v.Params {
				qs = append(qs, q{Route{v, []Hop{{coll, mid, p}}}, amount})
			}
		}
	}
	r1, _, err := x.run(ctx, qs, blockHash, false)
	if err != nil {
		return nil, err
	}
	type scored struct {
		r   Route
		out *uint256.Int
	}
	var found []scored
	for i := 0; i < nDirect; i++ {
		if r1[i] != nil {
			found = append(found, scored{qs[i].r, r1[i]})
		}
	}
	// round 2: best second leg after the best first leg
	type first struct {
		hop Hop
		out *uint256.Int
	}
	firsts := make([]first, len(legs))
	at := nDirect
	var qs2 []q
	var idx2 []int
	for li, l := range legs {
		for _, p := range l.v.Params {
			if o := r1[at]; o != nil && (firsts[li].out == nil || o.Gt(firsts[li].out)) {
				firsts[li] = first{Hop{coll, l.mid, p}, o}
			}
			at++
		}
		if firsts[li].out == nil {
			continue
		}
		for _, p := range l.v.Params {
			qs2 = append(qs2, q{Route{l.v, []Hop{{l.mid, loan, p}}}, firsts[li].out})
			idx2 = append(idx2, li)
		}
	}
	r2, _, err := x.run(ctx, qs2, blockHash, false)
	if err != nil {
		return nil, err
	}
	best2 := map[int]Hop{}
	bestOut := map[int]*uint256.Int{}
	for i, o := range r2 {
		li := idx2[i]
		if o != nil && (bestOut[li] == nil || o.Gt(bestOut[li])) {
			bestOut[li], best2[li] = o, qs2[i].r.Hops[0]
		}
	}
	// round 3: the real 2-hop quote of each candidate path (exact, one call)
	var qs3 []q
	for li := range legs {
		if h, ok := best2[li]; ok {
			qs3 = append(qs3, q{Route{legs[li].v, []Hop{firsts[li].hop, h}}, amount})
		}
	}
	r3, _, err := x.run(ctx, qs3, blockHash, false)
	if err != nil {
		return nil, err
	}
	for i, o := range r3 {
		if o != nil {
			found = append(found, scored{qs3[i].r, o})
		}
	}
	sort.Slice(found, func(i, j int) bool { return found[i].out.Gt(found[j].out) })
	keep := x.Keep
	if keep <= 0 {
		keep = 3
	}
	var routes []Route
	for i := 0; i < len(found) && i < keep; i++ {
		routes = append(routes, found[i].r)
	}
	if len(routes) > 0 { // no route at all: try again next time (pools can appear)
		x.routes[key] = routes
	}
	return routes, nil
}

// Best is the best sale of one amount.
type Best struct {
	Out   *uint256.Int // nil = no route answered
	Route Route
	Gas   uint64 // W6.7: the quoter's gas estimate for this swap (0 = unknown)
}

// BestOut quotes every amount on every route (one batched pass) and returns
// the best output per amount.
func (x *Quoter) BestOut(ctx context.Context, routes []Route, amounts []*uint256.Int, blockHash string) ([]Best, error) {
	var qs []q
	for _, a := range amounts {
		for _, r := range routes {
			qs = append(qs, q{r, a})
		}
	}
	res, gas, err := x.run(ctx, qs, blockHash, true)
	if err != nil {
		return nil, err
	}
	out := make([]Best, len(amounts))
	for i := range qs {
		ai := i / len(routes)
		if res[i] != nil && (out[ai].Out == nil || res[i].Gt(out[ai].Out)) {
			out[ai] = Best{res[i], qs[i].r, gas[i]}
		}
	}
	return out, nil
}
