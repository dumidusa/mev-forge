package dexquote

// W5.1d: a quoted Route -> the hop bytes our Liquidator executes (contracts/src/Liquidator.sol _sellNew):
// pool (20) | flags (1) | tokenOut (20) per hop. The quoter only knows tokens + fee tier / tick spacing /
// stable flag, so every hop's pool is looked up on-chain:
//   Uniswap V3 / Slipstream: factory = quoter.factory() (PeripheryImmutableState: read, not hard-coded),
//                            then UniswapV3Factory.getPool(a, b, uint24 fee) / CLFactory.getPool(a, b, int24 ts)
//   Aerodrome V2:            the venue's PoolFactory.getPool(a, b, bool stable)
// A zero pool = the quote came from a pool that does not exist at that key: refused (never sent).

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/dumidu/mev-sim/internal/liqtx"
	"github.com/dumidu/mev-sim/internal/multicall"
	"github.com/dumidu/mev-sim/internal/protocols/morpho"
)

// Selectors, checked with pycryptodome (router_test.go pins them).
var (
	selFactory     = []byte{0xc4, 0x5a, 0x01, 0x55} // factory()
	selGetPoolV3   = []byte{0x16, 0x98, 0xee, 0x82} // getPool(address,address,uint24)   UniswapV3Factory
	selGetPoolCL   = []byte{0x28, 0xaf, 0x8d, 0x0b} // getPool(address,address,int24)    Slipstream CLFactory
	selGetPoolAero = []byte{0x79, 0xbc, 0x57, 0xd5} // getPool(address,address,bool)     Aerodrome PoolFactory
)

var ErrNoPool = errors.New("dexquote: no pool at this route key")

type poolKey struct {
	venue string
	a, b  Addr // sorted
	param int64
}

// PoolRouter resolves and caches pool addresses (pools never move: cached for the whole run).
type PoolRouter struct {
	RPC       multicall.Caller
	Multicall string

	mu        sync.Mutex
	factories map[string]Addr // quoter address -> its factory
	pools     map[poolKey]Addr
}

func sorted(a, b Addr) (Addr, Addr) {
	for i := range a {
		if a[i] != b[i] {
			if a[i] < b[i] {
				return a, b
			}
			return b, a
		}
	}
	return a, b
}

// getPoolCall is the factory call for one hop (the token order does not matter to the factories;
// sorted keeps the cache key unique).
func getPoolCall(kind Kind, factory Addr, h Hop) multicall.Call {
	a, b := sorted(h.In, h.Out)
	sel := selGetPoolV3
	switch kind {
	case CL:
		sel = selGetPoolCL
	case Solidly:
		sel = selGetPoolAero
	}
	data := append(append(append(append([]byte{}, sel...), wAddr(a)...), wAddr(b)...), wU(h.Param)...)
	return multicall.Call{Target: factory.String(), Data: data}
}

func word20(b []byte) (Addr, bool) {
	var a Addr
	if len(b) < 32 {
		return a, false
	}
	copy(a[:], b[12:32])
	return a, a != Addr{}
}

// factoryOf reads (once) the factory behind a V3 / CL quoter.
func (p *PoolRouter) factoryOf(ctx context.Context, v *Venue) (Addr, error) {
	if v.Kind == Solidly {
		if v.Factory == (Addr{}) {
			return Addr{}, fmt.Errorf("dexquote: venue %s has no factory", v.Name)
		}
		return v.Factory, nil
	}
	p.mu.Lock()
	f, ok := p.factories[v.Quoter]
	p.mu.Unlock()
	if ok {
		return f, nil
	}
	res, err := multicall.Do(ctx, p.RPC, p.Multicall, []multicall.Call{{Target: v.Quoter, Data: selFactory}}, "latest")
	if err != nil {
		return Addr{}, err
	}
	f, ok = word20(res[0].Data)
	if !res[0].OK || !ok {
		return Addr{}, fmt.Errorf("dexquote: %s quoter %s has no factory()", v.Name, v.Quoter)
	}
	p.mu.Lock()
	if p.factories == nil {
		p.factories = map[string]Addr{}
	}
	p.factories[v.Quoter] = f
	p.mu.Unlock()
	return f, nil
}

// Pools returns the pool of every hop of r (one multicall for the hops not cached yet).
func (p *PoolRouter) Pools(ctx context.Context, r Route) ([]Addr, error) {
	if r.Venue == nil || len(r.Hops) == 0 {
		return nil, errors.New("dexquote: empty route")
	}
	fac, err := p.factoryOf(ctx, r.Venue)
	if err != nil {
		return nil, err
	}
	out := make([]Addr, len(r.Hops))
	var calls []multicall.Call
	var miss []int
	p.mu.Lock()
	for i, h := range r.Hops {
		a, b := sorted(h.In, h.Out)
		if pool, ok := p.pools[poolKey{r.Venue.Name, a, b, h.Param}]; ok {
			out[i] = pool
			continue
		}
		calls, miss = append(calls, getPoolCall(r.Venue.Kind, fac, h)), append(miss, i)
	}
	p.mu.Unlock()
	if len(calls) > 0 {
		res, err := multicall.Do(ctx, p.RPC, p.Multicall, calls, "latest")
		if err != nil {
			return nil, err
		}
		p.mu.Lock()
		if p.pools == nil {
			p.pools = map[poolKey]Addr{}
		}
		for j, i := range miss {
			pool, ok := word20(res[j].Data)
			if !res[j].OK || !ok {
				p.mu.Unlock()
				h := r.Hops[i]
				return nil, fmt.Errorf("%w: %s %s -%d-> %s", ErrNoPool, r.Venue.Name, h.In, h.Param, h.Out)
			}
			a, b := sorted(r.Hops[i].In, r.Hops[i].Out)
			p.pools[poolKey{r.Venue.Name, a, b, r.Hops[i].Param}] = pool
			out[i] = pool
		}
		p.mu.Unlock()
	}
	return out, nil
}

// Encode is the Liquidator route: pool | flags | tokenOut per hop (FlagAeroV2 for Aerodrome V2 pools).
func (p *PoolRouter) Encode(ctx context.Context, r Route) ([]byte, error) {
	pools, err := p.Pools(ctx, r)
	if err != nil {
		return nil, err
	}
	return EncodeHops(r, pools), nil
}

// EncodeHops is the pure part of Encode (offline-tested).
func EncodeHops(r Route, pools []Addr) []byte {
	var flags byte
	if r.Venue.Kind == Solidly {
		flags = liqtx.FlagAeroV2
	}
	out := make([]byte, 0, 41*len(r.Hops))
	for i, h := range r.Hops {
		out = liqtx.AppendHop(out, morpho.Addr(pools[i]), flags, morpho.Addr(h.Out))
	}
	return out
}

// PoolCall is the factory call that returns the pool of one hop (zero address = no pool); for batch discovery.
func PoolCall(kind Kind, factory Addr, h Hop) multicall.Call { return getPoolCall(kind, factory, h) }

// PoolAt decodes a PoolCall answer (false = no pool).
func PoolAt(r multicall.Result) (Addr, bool) {
	if !r.OK {
		return Addr{}, false
	}
	return word20(r.Data)
}

// Factory is the factory behind a V3 / CL quoter (read once, cached); the venue's own factory for Solidly.
func (p *PoolRouter) Factory(ctx context.Context, v *Venue) (Addr, error) { return p.factoryOf(ctx, v) }

// Cached returns the pools of r only if every hop is cached (no RPC: for the local quote hot path).
func (p *PoolRouter) Cached(r Route) ([]Addr, bool) {
	if r.Venue == nil || len(r.Hops) == 0 {
		return nil, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]Addr, len(r.Hops))
	for i, h := range r.Hops {
		a, b := sorted(h.In, h.Out)
		pool, ok := p.pools[poolKey{r.Venue.Name, a, b, h.Param}]
		if !ok {
			return nil, false
		}
		out[i] = pool
	}
	return out, true
}
