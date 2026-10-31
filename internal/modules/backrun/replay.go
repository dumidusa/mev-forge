package backrun

// Replay walks ONE block's pool logs tx by tx on copies of the pools (state before the block) and records every
// two-pool gap a tx opens, plus which later tx of the same block closed it (a rival's backrun) or that it stayed
// open. R9: 94-98 % of Base arbs are same-block backruns, so the block's end state alone would show almost nothing.
//
//	pre-block pools ── tx 0 logs ── tx 1 logs ── ... ── tx n logs        (Swap / Mint / Burn / Sync, in log order)
//	                      │            │
//	           after each tx: pools it touched vs the pair's other pools → gap ≥ MinGross? → Opp (open)
//	                                   └─ an open Opp whose pools this tx touched: profit < 1/5 of its peak → closed by it

import (
	"sort"

	"github.com/dumidu/mev-sim/internal/clmm"
	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/holiman/uint256"
)

type Pool struct {
	Addr  string // lowercase
	Label string
	Pair  int
	CL    *clmm.Snapshot // one of the two
	V2    *clmm.V2Pool
	bad   bool // a log did not fit (left the loaded ticks ...): not used for the rest of the block
}

// Pair: every pool of one token pair (token0 / token1 = the lower / higher address, the same for all its pools).
// Y is the token the cycle starts and ends with (USDC, else WETH, else token0); amounts below are in Y's units.
type Pair struct {
	Name     string
	YIs0     bool
	Probe    *uint256.Int // a small input: a cycle that loses on it is skipped (no gap after fees)
	Max      *uint256.Int // the largest input searched (our size cap)
	MinGross *uint256.Int // record gaps worth at least this
}

type Opp struct {
	Block        uint64
	TxIndex      uint64 // the tx that opened it
	TxHash       string
	Pair         int
	Buy, Sell    string       // pools: buy X with Y on Buy, sell X for Y on Sell
	In, Profit   *uint256.Int // best input and its GROSS profit (Y units), at the moment it opened
	ClosedBy     int64        // tx index that closed it in this block · -1 = still open at the block end · -2 = unknown (a pool's log did not fit)
	ClosedNext   bool         // closed by the first later tx that touched its pools (a backrun)
	ClosedTxHash string
	nextTxSeen   bool
}

type Replay struct {
	Pairs []*Pair
	Pools []*Pool // index = position; Pool.Pair indexes Pairs
	// filled by Block:
	Txs, Evals int
	Top        []*uint256.Int // per pair: the biggest profit any search found, even below MinGross
}

// legs of the cycle Y -> X on buy, X -> Y on sell
func (r *Replay) legs(buy, sell *Pool) (Leg, Leg) {
	yIs0 := r.Pairs[buy.Pair].YIs0
	return leg(buy, yIs0), leg(sell, !yIs0)
}

func leg(p *Pool, zeroForOne bool) Leg {
	if p.V2 != nil {
		return V2Leg(p.V2, zeroForOne)
	}
	return CLLeg(p.CL, zeroForOne)
}

func (r *Replay) best(buy, sell *Pool) Result {
	pr := r.Pairs[buy.Pair]
	b, s := r.legs(buy, sell)
	r.Evals++
	if pr.Probe != nil && !cycle(b, s, pr.Probe).Gt(pr.Probe) {
		return Result{In: new(uint256.Int), Out: new(uint256.Int), Profit: new(uint256.Int)}
	}
	res := Best(b, s, pr.Max)
	if len(r.Top) < len(r.Pairs) {
		r.Top = append(r.Top, make([]*uint256.Int, len(r.Pairs)-len(r.Top))...)
	}
	if t := r.Top[buy.Pair]; t == nil || res.Profit.Gt(t) {
		r.Top[buy.Pair] = res.Profit
	}
	return res
}

// Block replays one block. logs: every log of the block's txs for our pools (any order; sorted here by log index).
// The pools are changed in place (they end at the block's state); bad = logs that did not fit a pool.
func (r *Replay) Block(number uint64, logs []eth.Log) (opps []*Opp, bad int) {
	by := map[string]*Pool{}
	for _, p := range r.Pools {
		by[p.Addr] = p
	}
	logs = append([]eth.Log(nil), logs...)
	sort.SliceStable(logs, func(i, j int) bool { return logs[i].LogIndex < logs[j].LogIndex })
	open := map[[2]*Pool]*Opp{}
	peak := map[*Opp]*uint256.Int{}
	for i := 0; i < len(logs); {
		tx := logs[i].TxIndex
		touched := map[*Pool]bool{}
		hash := logs[i].TxHash
		for ; i < len(logs) && logs[i].TxIndex == tx; i++ {
			p := by[logs[i].Address]
			if p == nil || p.bad {
				continue
			}
			var ch bool
			var err error
			if p.V2 != nil {
				ch, err = p.V2.Apply(logs[i])
			} else {
				ch, err = p.CL.Apply(logs[i])
			}
			if err != nil {
				p.bad = true
				bad++
				continue
			}
			if ch {
				touched[p] = true
			}
		}
		if len(touched) == 0 {
			continue
		}
		r.Txs++
		// open gaps this tx touched: closed?
		for k, o := range open {
			if !touched[k[0]] && !touched[k[1]] {
				continue
			}
			first := !o.nextTxSeen
			o.nextTxSeen = true
			now := r.best(k[0], k[1]).Profit
			if k[0].bad || k[1].bad || new(uint256.Int).Mul(now, uint256.NewInt(5)).Lt(peak[o]) {
				o.ClosedBy, o.ClosedTxHash, o.ClosedNext = int64(tx), hash, first
				delete(open, k)
			} else if now.Gt(peak[o]) {
				peak[o] = now
			}
		}
		// new gaps: each touched pool against the pair's other pools, both ways
		for p := range touched {
			for _, q := range r.Pools {
				if q == p || q.Pair != p.Pair || q.bad || p.bad {
					continue
				}
				for _, k := range [][2]*Pool{{p, q}, {q, p}} {
					if open[k] != nil {
						continue
					}
					res := r.best(k[0], k[1])
					if res.Profit.IsZero() || res.Profit.Lt(r.Pairs[p.Pair].MinGross) {
						continue
					}
					o := &Opp{Block: number, TxIndex: tx, TxHash: hash, Pair: p.Pair, Buy: k[0].Addr, Sell: k[1].Addr,
						In: res.In, Profit: res.Profit, ClosedBy: -1}
					open[k] = o
					peak[o] = res.Profit
					opps = append(opps, o)
				}
			}
		}
	}
	for k, o := range open {
		if k[0].bad || k[1].bad {
			o.ClosedBy = -2
		}
	}
	for _, p := range r.Pools {
		p.bad = false
	}
	return opps, bad
}
