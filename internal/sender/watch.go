package sender

// W5.5b receipt watcher: turns every tx we sent into a strategy.Outcome for the Runner, so the kill switch
// and the daily gas / loss limits (W5.3) see REAL results, not plans.
//
//	receipt status 1  -> Landed:   NET = profit the Liquidator paid OWNER in this tx (ERC-20 Transfer logs)
//	                                     - gas (gasUsed x effectiveGasPrice incl. our tip + L1 data fee)
//	receipt status 0  -> Reverted: NET = - gas
//	no receipt after Timeout -> not included: cost 0 (a lost validity tx, or a tx that was dropped / replaced)

import (
	"context"
	"encoding/hex"
	"fmt"
	"math"
	"math/big"
	"strings"
	"sync"
	"time"

	"github.com/dumidu/mev-sim/internal/strategy"
)

// TopicTransfer = keccak256("Transfer(address,address,uint256)") (checked in watch_test.go).
const TopicTransfer = "0xddf252ad1be2c89b69c2b068fc378daa952ba7f163c4a11628f55a4df523b3ef"

// Watcher polls receipts of sent txs and records their outcome.
type Watcher struct {
	RPC        RPC
	Liquidator [20]byte
	Owner      [20]byte // profit receiver: the only Transfer that counts as profit
	Token      func(a [20]byte) (usd float64, decimals uint8, ok bool)
	NativeUSD  func() float64
	Record     func(module string, o strategy.Outcome) error
	Timeout    time.Duration // no receipt after this = not included (0 = 2 min)
	Now        func() time.Time

	mu      sync.Mutex
	pending []Pending
}

// Result is one finished tx (logs / report / the W6.3 PnL ledger).
type Result struct {
	Pending
	Outcome  strategy.Outcome
	Status   string // landed / reverted / not-included
	ProfitTx string // e.g. "512.30 USDC" (the token the owner received)

	// the money split of an included tx (cents, USD at the bot's snapshot prices)
	Block       uint64
	GasUsed     uint64
	ProfitCents int64 // what OWNER received in this tx
	TipCents    int64 // priority-fee part of the gas: gasUsed x (effectiveGasPrice - base fee); -1 = unknown
	L1Cents     int64 // OP Stack L1 data fee
}

func (w *Watcher) now() time.Time {
	if w.Now != nil {
		return w.Now()
	}
	return time.Now()
}

// Add queues sent txs (Sender.TakePending, or a validity.Result that was included).
func (w *Watcher) Add(ps ...Pending) {
	w.mu.Lock()
	w.pending = append(w.pending, ps...)
	w.mu.Unlock()
}

type rcLog struct {
	Address string   `json:"address"`
	Topics  []string `json:"topics"`
	Data    string   `json:"data"`
}

type rc struct {
	Status   string  `json:"status"`
	Block    string  `json:"blockNumber"`
	GasUsed  string  `json:"gasUsed"`
	GasPrice string  `json:"effectiveGasPrice"`
	L1Fee    string  `json:"l1Fee"`
	Logs     []rcLog `json:"logs"`
}

// baseFee of the tx's block (one call per FINISHED tx: a few per day in W6, not per block).
func (w *Watcher) baseFee(ctx context.Context, block string) (*big.Int, error) {
	if block == "" {
		return nil, fmt.Errorf("receipt without blockNumber")
	}
	var h struct {
		BaseFee string `json:"baseFeePerGas"`
	}
	if err := w.RPC.Call(ctx, "eth_getBlockByNumber", []any{block, false}, &h); err != nil {
		return nil, err
	}
	if h.BaseFee == "" {
		return nil, fmt.Errorf("block %s has no base fee", block)
	}
	return hexBig(h.BaseFee), nil
}

// weiUSD converts wei to dollars at the native price.
func weiUSD(wei *big.Int, nativeUSD float64) float64 {
	eth, _ := new(big.Float).Quo(new(big.Float).SetInt(wei), big.NewFloat(1e18)).Float64()
	return eth * nativeUSD
}

func hexBig(s string) *big.Int {
	v, ok := new(big.Int).SetString(strings.TrimPrefix(s, "0x"), 16)
	if !ok {
		return new(big.Int)
	}
	return v
}

func addrTopic(t string) (a [20]byte, ok bool) {
	b, err := hex.DecodeString(strings.TrimPrefix(t, "0x"))
	if err != nil || len(b) != 32 {
		return a, false
	}
	copy(a[:], b[12:])
	return a, true
}

func cents(usd float64) int64 { return int64(math.Round(usd * 100)) }

// Poll checks every pending tx once; finished ones are recorded and returned. A failed receipt read keeps the
// tx pending (checked again next time): an RPC hiccup must never be booked as "not included".
func (w *Watcher) Poll(ctx context.Context) ([]Result, error) {
	w.mu.Lock()
	todo := w.pending
	w.pending = nil
	w.mu.Unlock()
	timeout := w.Timeout
	if timeout == 0 {
		timeout = 2 * time.Minute
	}
	var done []Result
	var keep []Pending
	var firstErr error
	for _, p := range todo {
		var r *rc
		err := w.RPC.Call(ctx, "eth_getTransactionReceipt", []any{"0x" + hex.EncodeToString(p.Hash[:])}, &r)
		if err != nil && !strings.Contains(err.Error(), "null result") {
			if firstErr == nil {
				firstErr = err
			}
			keep = append(keep, p)
			continue
		}
		module := p.Module
		if module == "" {
			module = p.Plan.Opp.Module
		}
		var res Result
		switch {
		case r == nil || err != nil: // not mined (yet)
			if w.now().Sub(p.SentAt) < timeout {
				keep = append(keep, p)
				continue
			}
			res = Result{Pending: p, Status: "not-included"}
		default:
			used, price, l1 := hexBig(r.GasUsed), hexBig(r.GasPrice), hexBig(r.L1Fee)
			wei := new(big.Int).Mul(used, price)
			wei.Add(wei, l1)
			native := w.NativeUSD()
			gasUSD := weiUSD(wei, native)
			res = Result{Pending: p, Block: hexBig(r.Block).Uint64(), GasUsed: used.Uint64(), TipCents: -1,
				L1Cents: cents(weiUSD(l1, native))}
			if base, err := w.baseFee(ctx, r.Block); err == nil && price.Cmp(base) >= 0 {
				res.TipCents = cents(weiUSD(new(big.Int).Mul(used, new(big.Int).Sub(price, base)), native))
			}
			res.Outcome.GasCostCents = cents(gasUSD)
			if res.TipCents > 0 {
				res.Outcome.TipCents = res.TipCents
			}
			if hexBig(r.Status).Sign() == 0 {
				res.Status, res.Outcome.Reverted = "reverted", true
				res.Outcome.NetCents = -res.Outcome.GasCostCents
				break
			}
			res.Status, res.Outcome.Landed = "landed", true
			profitUSD := 0.0
			for _, l := range r.Logs {
				if len(l.Topics) < 3 || strings.ToLower(l.Topics[0]) != TopicTransfer {
					continue
				}
				from, ok1 := addrTopic(l.Topics[1])
				to, ok2 := addrTopic(l.Topics[2])
				if !ok1 || !ok2 || from != w.Liquidator || to != w.Owner {
					continue
				}
				tok, _ := hex.DecodeString(strings.TrimPrefix(strings.ToLower(l.Address), "0x"))
				var ta [20]byte
				copy(ta[:], tok)
				usd, dec, ok := w.Token(ta)
				amt := hexBig(l.Data)
				f, _ := new(big.Float).Quo(new(big.Float).SetInt(amt), new(big.Float).SetFloat64(math.Pow10(int(dec)))).Float64()
				if ok {
					profitUSD += f * usd
				}
				res.ProfitTx = fmt.Sprintf("%.6g of 0x%x", f, ta[:4])
			}
			res.ProfitCents = cents(profitUSD)
			res.Outcome.NetCents = cents(profitUSD - gasUSD)
		}
		res.Outcome.Groups = p.Plan.Opp.Groups // O5: the positions to cool if this reverted
		if len(res.Outcome.Groups) == 0 && p.Plan.Opp.Key != "" {
			res.Outcome.Groups = []string{p.Plan.Opp.Key}
		}
		if w.Record != nil {
			if err := w.Record(module, res.Outcome); err != nil && firstErr == nil {
				firstErr = err
			}
		}
		done = append(done, res)
	}
	if len(keep) > 0 {
		w.mu.Lock()
		w.pending = append(keep, w.pending...)
		w.mu.Unlock()
	}
	return done, firstErr
}
