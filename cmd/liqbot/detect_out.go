package main

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/hex"
	"fmt"
	"math"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/dexquote"
	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/dumidu/mev-sim/internal/liq"
	"github.com/dumidu/mev-sim/internal/multicall"
	"github.com/dumidu/mev-sim/internal/oracle"
	"github.com/dumidu/mev-sim/internal/protocols/morpho"
	"github.com/holiman/uint256"
)

// asyncOut prints lines and writes CSV rows from ONE writer goroutine, so
// the block loop never waits on the terminal or the disk
// (ENGINEERING_GUIDELINES: async logging). A full queue drops the line and
// counts it, it never blocks.
type asyncOut struct {
	Tap     func(string) // dashboard: every printed text, as printed (nil = off); must not block
	Silent  bool         // `liqbot drill`: nothing goes to the terminal (the Tap still gets every line)
	ch      chan func()
	done    chan struct{}
	files   map[string]*os.File
	csvs    map[string]*csv.Writer
	Dropped atomic.Int64
}

func newAsyncOut(dir, stamp string, tables map[string][]string) (*asyncOut, error) {
	o := &asyncOut{ch: make(chan func(), 8192), done: make(chan struct{}), files: map[string]*os.File{}, csvs: map[string]*csv.Writer{}}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	for name, header := range tables {
		f, err := os.Create(filepath.Join(dir, fmt.Sprintf("detect_%s_%s.csv", stamp, name)))
		if err != nil {
			return nil, err
		}
		w := csv.NewWriter(f)
		w.Write(header)
		o.files[name], o.csvs[name] = f, w
	}
	go func() {
		defer close(o.done)
		for f := range o.ch {
			f()
		}
	}()
	return o, nil
}

func (o *asyncOut) do(f func()) {
	select {
	case o.ch <- f:
	default:
		o.Dropped.Add(1)
	}
}

func (o *asyncOut) Printf(format string, a ...any) {
	s := fmt.Sprintf(format, a...)
	if o.Tap != nil {
		o.Tap(s)
	}
	if o.Silent {
		return
	}
	o.do(func() { fmt.Print(s) })
}

// Row appends to a CSV table; a table that was not declared in newAsyncOut is ignored (never a crash).
func (o *asyncOut) Row(table string, fields ...string) {
	w := o.csvs[table]
	if w == nil {
		o.Dropped.Add(1)
		return
	}
	o.do(func() { w.Write(fields) })
}

// Close flushes everything (graceful shutdown).
func (o *asyncOut) Close() {
	close(o.ch)
	<-o.done
	for name, w := range o.csvs {
		w.Flush()
		o.files[name].Close()
	}
}

// ---- display helpers ---------------------------------------------------

func amount(x *uint256.Int, dec uint8) float64 { return liq.Float(x) / math.Pow10(int(dec)) }

func short(a [20]byte) string { s := fmt.Sprintf("%x", a[:]); return "0x" + s[:4] + "…" + s[36:] }

func usd(v float64, known bool) string {
	if !known || math.IsNaN(v) {
		return "$?"
	}
	if math.Abs(v) >= 1000 {
		return fmt.Sprintf("$%.0f", v)
	}
	return fmt.Sprintf("$%.2f", v)
}

func f6(v float64) string { return fmt.Sprintf("%.6g", v) }

// ---- NET (W2.3): sell the seized collateral, best size -------------------

var netBps = []uint64{10000, 7500, 5000, 2500, 1000} // R1 sizes: 100% + 75/50/25/10%

type netJob struct {
	key        string
	block      chain.Header
	label      string // "cbXRP/USDC"
	coll, loan dexquote.Addr
	collSym    string
	collDec    uint8
	loanDec    uint8
	loanUSD    float64 // AaveOracle price of the loan token (ESTIMATED); NaN = unknown
	ethUSD     float64
	grossUSD   float64
	sizes      []liq.NetSize
	sym        func(dexquote.Addr) string
}

type netWorker struct {
	q         *dexquote.Quoter
	rpc       multicall.Caller
	mc        string
	gasOracle string // OP GasPriceOracle ("" = no L1 fee)
	gasUsed   uint64 // ASSUMED
	txBytes   uint64 // ASSUMED
	out       *asyncOut
	ch        chan netJob
	Done      atomic.Int64
	Failed    atomic.Int64
	Dropped   atomic.Int64
	Positive  atomic.Int64
	stopped   chan struct{} // closed when run returns
	gasObs    atomic.Uint64 // B5: median gasUsed of real winning liquidation txs (0 = none yet -> gasUsed ASSUMED)
}

// selector of getL1FeeUpperBound(uint256) (OP Stack Fjord GasPriceOracle),
// checked with pycryptodome: 0xf1c7a58b.
var selL1FeeUpperBound = []byte{0xf1, 0xc7, 0xa5, 0x8b}

func (w *netWorker) submit(j netJob) {
	select {
	case w.ch <- j:
	default:
		w.Dropped.Add(1) // never wait: the next hit still gets quoted
	}
}

func (w *netWorker) run(ctx context.Context) {
	defer close(w.stopped)
	for {
		select {
		case <-ctx.Done():
			return
		case j := <-w.ch:
			c, cancel := context.WithTimeout(ctx, 20*time.Second)
			err := w.quote(c, j)
			cancel()
			if err != nil {
				w.Failed.Add(1)
				if ctx.Err() == nil {
					w.out.Printf("NET    %s %s: quote failed: %v\n", j.label, j.key, err)
				}
			}
		}
	}
}

func (w *netWorker) quote(ctx context.Context, j netJob) error {
	t0 := time.Now()
	full := &j.sizes[0].Seized
	routes, err := w.q.Routes(ctx, j.coll, j.loan, full, j.block.Hash)
	if err != nil {
		return err
	}
	if len(routes) == 0 {
		w.Done.Add(1)
		w.out.Printf("NET    %-18s %s: NO DEX ROUTE answers for %s at block %d (collateral cannot be sold on UniV3 / Slipstream / Aerodrome V2)\n",
			j.label, j.key, j.collSym, j.block.Number)
		w.out.Row("net", j.key, fmt.Sprint(j.block.Number), j.label, "", "", "", "", "", "", "no route")
		return nil
	}
	amounts := make([]*uint256.Int, len(j.sizes))
	for i := range j.sizes {
		amounts[i] = &j.sizes[i].Seized
	}
	best, err := w.q.BestOut(ctx, routes, amounts, j.block.Hash)
	if err != nil {
		return err
	}
	for i := range j.sizes {
		j.sizes[i].Out = best[i].Out
	}
	// gas: L2 = gasUsed (ASSUMED) x block base fee (OBSERVED), priority fee 0
	// (the bid is R5/R6); L1 data fee from the chain's GasPriceOracle.
	gasUsed, gasLabel := w.gasUsed, "gas size ASSUMED"
	if g := w.gasObs.Load(); g > 0 {
		gasUsed, gasLabel = g, "gas = winners' median OBSERVED"
	}
	gasWei := float64(gasUsed) * float64(j.block.BaseFee)
	if w.gasOracle != "" {
		size := uint256.NewInt(w.txBytes).Bytes32()
		data := append(append([]byte{}, selL1FeeUpperBound...), size[:]...)
		res, err := multicall.Do(ctx, w.rpc, w.mc, []multicall.Call{{Target: w.gasOracle, Data: data}}, map[string]any{"blockHash": j.block.Hash})
		if err == nil && res[0].OK && len(res[0].Data) >= 32 {
			gasWei += liq.Float(new(uint256.Int).SetBytes32(res[0].Data[:32]))
		}
	}
	gasUSD := gasWei / 1e18 * j.ethUSD
	loanUSD := j.loanUSD
	priced := !math.IsNaN(loanUSD)
	if !priced {
		loanUSD = 1 // show loan-token units instead of USD
	}
	b := liq.PickNet(j.sizes, j.loanDec, loanUSD, gasUSD)
	w.Done.Add(1)
	if b < 0 {
		w.out.Printf("NET    %-18s %s: routes found but no size could be quoted\n", j.label, j.key)
		return nil
	}
	s := j.sizes[b]
	if s.NetUSD > 0 {
		w.Positive.Add(1)
	}
	unit := "USD"
	if !priced {
		unit = "loan units"
	}
	full0 := j.sizes[0]
	w.out.Printf("NET    %-18s %s: best %d%%: sell %s %s -> %s via %s · NET %s (100%%: %s) · GROSS %s · gas %s  [quotes OBSERVED at block %d, %s, %s, %s]\n",
		j.label, j.key, s.Bps/100, f6(amount(&s.Seized, j.collDec)), j.collSym, f6(amount(s.Out, j.loanDec)), best[b].Route.Label(j.sym),
		usd(s.NetUSD, true), usd(full0.NetUSD, full0.Out != nil), usd(j.grossUSD, !math.IsNaN(j.grossUSD)), usd(gasUSD, true),
		j.block.Number, gasLabel, unit, ms(time.Since(t0)))
	w.out.Row("net", j.key, fmt.Sprint(j.block.Number), j.label, fmt.Sprint(s.Bps), s.Seized.Dec(), s.Repaid.Dec(), s.Out.Dec(),
		fmt.Sprintf("%.4f", s.NetUSD), fmt.Sprintf("%.4f", full0.NetUSD), best[b].Route.Key())
	return nil
}

// ---- W2.6: did we see each real liquidation first? -----------------------

// Classes of a real liquidation, from our point of view.
const (
	ClsSeen        = "SEEN"        // we flagged it in an earlier block: we were in time
	ClsSameBlock   = "SAME-BLOCK"  // healthy before the block, unhealthy with the block's new price: needs pre-confirmation data (Flashblocks, R5)
	ClsMissed      = "MISSED"      // already liquidatable before the block, but not flagged: our bug / latency
	ClsMissedDust  = "MISSED-DUST" // MISSED, but its bonus cannot reach min-gross-usd: counted, no alert, not a FAIL
	ClsUnexplained = "UNEXPLAINED" // our math says healthy even after the block: investigate (price, interest, rule)
	ClsEarly       = "EARLY"       // before our first live check: not counted
	ClsUntracked   = "UNTRACKED"   // position or oracle not in our state
	ClsStuck       = "STUCK"       // was already unhealthy when we started (finally taken): not counted
	// AUDIT 2026-11-24 (A1 DAILY Nov 21: 1,640 of 2,367 were UNEXPLAINED; that crash = 95 % SVR-feed markets, OBSERVED):
	ClsAuction    = "AUCTION"    // the liquidation tx itself wrote the Chainlink SVR price (SecondaryRoundIdUpdated): the OEV auction (R2b), not our race
	ClsPolled     = "POLLED"     // healthy by our price, but the market is priced by a POLLED feed (SVR: no event), read once per range batch: this block cannot be judged
	ClsUnverified = "UNVERIFIED" // market's oracle does not match DefiLlama (mock / broken): not counted
)

type morphoLiq struct {
	key      morpho.PosKey
	caller   [20]byte
	repaid   uint256.Int // repaidAssets
	seized   uint256.Int // seizedAssets
	badDebt  uint256.Int
	pre      *morpho.Position // nil = not in our state
	preM     morpho.Market
	preRate  *big.Int // exact rateAtTarget before the block (nil = estimate)
	prePrice uint256.Int
	preOK    bool
	tx       string
	auction  bool // its tx carries a SecondaryRoundIdUpdated log (an SVR auction write)
}

// parseMorphoLiq reads Liquidate(id, caller, borrower; repaidAssets,
// repaidShares, seizedAssets, badDebtAssets, badDebtShares).
func parseMorphoLiq(l eth.Log) (morphoLiq, bool) {
	var x morphoLiq
	_, k, has, ok := morpho.LogKey(l)
	if !ok || !has || len(l.Topics) < 4 || len(l.Data) < 5*32 {
		return x, false
	}
	x.key, x.tx = k, l.TxHash
	c := topicWord(l.Topics[2])
	copy(x.caller[:], c[12:])
	x.repaid.SetBytes32(l.Data[0:32])
	x.seized.SetBytes32(l.Data[64:96])
	x.badDebt.SetBytes32(l.Data[96:128])
	return x, true
}

func topicWord(t string) [32]byte {
	var w [32]byte
	b, _ := hex.DecodeString(strings.TrimPrefix(strings.ToLower(t), "0x"))
	copy(w[32-min(32, len(b)):], b)
	return w
}

// ---- token metadata ---------------------------------------------------

func readMeta(ctx context.Context, read func(context.Context, []multicall.Call, string) ([]multicall.Result, error),
	list []oracle.Addr, blockHash string, into map[oracle.Addr]tokenMeta) error {
	var todo []oracle.Addr
	for _, t := range list {
		if _, ok := into[t]; !ok {
			todo = append(todo, t)
			into[t] = tokenMeta{symbol: t.String()[:8]}
		}
	}
	if len(todo) == 0 {
		return nil
	}
	var calls []multicall.Call
	for _, t := range todo {
		calls = append(calls, multicall.Call{Target: t.String(), Data: oracle.SelSymbol},
			multicall.Call{Target: t.String(), Data: oracle.SelDecimals})
	}
	res, err := read(ctx, calls, blockHash)
	if err != nil {
		return err
	}
	for i, t := range todo {
		m := into[t]
		if res[2*i].OK {
			if sym := oracle.ParseString(res[2*i].Data); sym != "" {
				m.symbol = sym
			}
		}
		if d, err := oracle.Word(res[2*i+1].Data, 0); res[2*i+1].OK && err == nil && d.IsUint64() && d.Uint64() <= 36 {
			m.decimals, m.ok = uint8(d.Uint64()), true
		}
		into[t] = m
	}
	return nil
}

// ---- W2.7 / B3: is a feed of ours updated by an SVR auction now? --------

// Chainlink update tx selectors (pycryptodome, same as tools/market_oracle_check.py).
var (
	selTransmit          = []byte{0xb1, 0xdc, 0x65, 0xa4} // transmit(bytes32[3],bytes,bytes32[],bytes32[],bytes32): normal push
	selTransmitSecondary = []byte{0xba, 0x0c, 0xb2, 0x9e} // transmitSecondary(...): Chainlink SVR (OEV auction)
	selForward           = []byte{0x6f, 0xad, 0xcf, 0x72} // forward(address,bytes): AuthorizedForwarder wrapper
)

// updateKind names how an oracle update tx was sent, from its calldata
// (unwraps one forward(address to, bytes data)).
func updateKind(input []byte) string {
	if len(input) >= 4 && bytes.Equal(input[:4], selForward) && len(input) >= 4+32*3+4 {
		input = input[4+32*3:] // to, offset, length, then the inner call
	}
	switch {
	case len(input) < 4:
		return "other"
	case bytes.Equal(input[:4], selTransmit):
		return "transmit"
	case bytes.Equal(input[:4], selTransmitSecondary):
		return "transmitSecondary"
	}
	return "other"
}
