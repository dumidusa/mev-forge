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
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"os"
	"path/filepath"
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

	// Path (AUDIT A9-1): the journal of txs not booked yet (waiting for a receipt, or parked in the sequencer).
	// Saved on every change, read back by Restore after a restart. "" = memory only (tests).
	Path string
	// Dropped (AUDIT A9-2): called for a tx booked as not-included (the normal sender re-reads its nonce).
	Dropped func(Pending)

	mu      sync.Mutex
	pending []Pending
	parked  []Pending // SetParked: validity txs still waiting; journal only, Poll never reads them
	saveErr error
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
	if len(ps) > 0 {
		w.save()
	}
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
			if w.Dropped != nil {
				w.Dropped(p) // A9-2: its nonce may be free again
			}
		default:
			used, price, l1 := hexBig(r.GasUsed), hexBig(r.GasPrice), hexBig(r.L1Fee)
			wei := new(big.Int).Mul(used, price)
			wei.Add(wei, l1)
			native := w.NativeUSD()
			if native <= 0 { // A7-1: no ETH price = the gas would be booked as $0; wait for the next snapshot
				if firstErr == nil {
					firstErr = fmt.Errorf("no native price yet: tx 0x%x stays pending", p.Hash[:6])
				}
				keep = append(keep, p)
				continue
			}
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
	w.mu.Lock()
	w.pending = append(keep, w.pending...)
	if len(todo) > 0 {
		w.save()
	}
	if firstErr == nil {
		firstErr, w.saveErr = w.saveErr, nil
	}
	w.mu.Unlock()
	return done, firstErr
}

// journalTx is one tx of the journal: what Poll needs to book it (the plan's payloads are not kept).
type journalTx struct {
	Hash   string   `json:"hash"`
	Nonce  uint64   `json:"nonce"`
	Module string   `json:"module"`
	SentNs int64    `json:"sent_ns"`
	Key    string   `json:"key,omitempty"`
	Groups []string `json:"groups,omitempty"`
}

// save writes pending + parked (temp file + rename: never half a file). Call with w.mu held.
func (w *Watcher) save() {
	if w.Path == "" {
		return
	}
	out := make([]journalTx, 0, len(w.pending)+len(w.parked))
	for _, p := range append(append([]Pending(nil), w.pending...), w.parked...) {
		m := p.Module
		if m == "" {
			m = p.Plan.Opp.Module
		}
		out = append(out, journalTx{Hash: hex.EncodeToString(p.Hash[:]), Nonce: p.Nonce, Module: m, SentNs: p.SentAt.UnixNano(),
			Key: p.Plan.Opp.Key, Groups: p.Plan.Opp.Groups})
	}
	b, err := json.Marshal(out)
	if err == nil {
		err = os.MkdirAll(filepath.Dir(w.Path), 0o755)
	}
	if err == nil {
		err = os.WriteFile(w.Path+".tmp", b, 0o600)
	}
	if err == nil {
		err = os.Rename(w.Path+".tmp", w.Path)
	}
	if err != nil {
		w.saveErr = fmt.Errorf("pending journal %s: %w", w.Path, err)
	}
}

// SetParked tells the journal which validity txs wait in the sequencer now (call every tick). A parked tx can
// fire after a restart; the next run then looks for its receipt like any sent tx (none = not included, $0).
func (w *Watcher) SetParked(ps []Pending) {
	w.mu.Lock()
	defer w.mu.Unlock()
	same := len(ps) == len(w.parked)
	for i := 0; same && i < len(ps); i++ {
		same = ps[i].Hash == w.parked[i].Hash
	}
	if same {
		return
	}
	w.parked = append([]Pending(nil), ps...)
	w.save()
}

// Restore puts the journal's txs back into the pending list (call once at start, before the first Poll).
// Missing file = fresh start. A broken file is an error (the live loop logs it: those txs are not booked).
func (w *Watcher) Restore() (int, error) {
	if w.Path == "" {
		return 0, nil
	}
	b, err := os.ReadFile(w.Path)
	if os.IsNotExist(err) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	var in []journalTx
	if err := json.Unmarshal(b, &in); err != nil {
		return 0, fmt.Errorf("pending journal %s: %w", w.Path, err)
	}
	seen := map[[32]byte]bool{}
	var ps []Pending
	for _, j := range in {
		h, err := hex.DecodeString(j.Hash)
		if err != nil || len(h) != 32 {
			return 0, fmt.Errorf("pending journal %s: bad hash %q", w.Path, j.Hash)
		}
		p := Pending{Hash: [32]byte(h), Nonce: j.Nonce, Module: j.Module, SentAt: time.Unix(0, j.SentNs),
			Plan: strategy.Plan{Opp: strategy.Opportunity{Module: j.Module, Key: j.Key, Groups: j.Groups}}}
		if !seen[p.Hash] {
			seen[p.Hash] = true
			ps = append(ps, p)
		}
	}
	w.mu.Lock()
	w.pending = append(ps, w.pending...)
	w.save()
	w.mu.Unlock()
	return len(ps), nil
}
