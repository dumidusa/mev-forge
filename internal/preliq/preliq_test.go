package preliq

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/dumidu/mev-sim/internal/hypersync"
)

func wad(s string) *big.Int { // "0.86" -> 0.86e18
	r, ok := new(big.Rat).SetString(s)
	if !ok {
		panic(s)
	}
	r.Mul(r, new(big.Rat).SetInt(WAD))
	return new(big.Int).Quo(r.Num(), r.Denom())
}

func bi(s string) *big.Int { v, _ := new(big.Int).SetString(s, 10); return v }

func exp10(n int64) *big.Int { return new(big.Int).Exp(big.NewInt(10), big.NewInt(n), nil) }

// USDC (6) loan, WETH (18) collateral, 3000 USDC/WETH.
// Morpho price scale: 1e36 * 10^(loanDec - collDec).
var priceWETHUSDC = new(big.Int).Mul(big.NewInt(3000), exp10(36+6-18))

var testParams = Params{PreLltv: wad("0.80"), PreLCF1: wad("0.1"), PreLCF2: wad("0.5"), PreLIF1: wad("1.01"), PreLIF2: wad("1.05")}

// market with the initial share ratio: shares = assets * 1e6, so
// toAssetsUp(shares) == ceil(shares / 1e6) exactly.
var testMarket = MarketState{TotalBorrowAssets: bi("1000000000000"), TotalBorrowShares: bi("1000000000000000000")}

func usdcShares(usdc string) *big.Int { // "2550" USDC -> borrow shares
	v := new(big.Int).Mul(bi(usdc), exp10(6))
	return v.Mul(v, exp10(6))
}

func TestQuoteMaxInZone(t *testing.T) {
	// 1 WETH = 3000 USDC collateral, 2550 USDC debt -> LTV 85% (pre 80%, LLTV 86%)
	pos := Position{BorrowShares: usdcShares("2550"), Collateral: exp10(18)}
	q := QuoteMax(testParams, wad("0.86"), testMarket, pos, priceWETHUSDC)
	if q.Zone != ZonePreLiq {
		t.Fatalf("zone %s, want PRE-LIQ", q.Zone)
	}
	if q.LTV.Cmp(wad("0.85")) != 0 {
		t.Fatalf("ltv %s", q.LTV)
	}
	// quotient = 0.05/0.06 = 0.833..; LIF = 1.01 + q*0.04; LCF = 0.1 + q*0.4
	if want := bi("1043333333333333333"); q.PreLIF.Cmp(want) != 0 {
		t.Fatalf("preLIF %s want %s", q.PreLIF, want)
	}
	if want := bi("433333333333333333"); q.PreLCF.Cmp(want) != 0 {
		t.Fatalf("preLCF %s want %s", q.PreLCF, want)
	}
	// repay ~ 2550 * 0.4333 = 1105 USDC
	if q.RepaidAssets.Cmp(bi("1104990000")) < 0 || q.RepaidAssets.Cmp(bi("1105010000")) > 0 {
		t.Fatalf("repaid %s", q.RepaidAssets)
	}
	// value of seized == repaid * LIF (within rounding of 1 unit)
	got := mulDivDown(q.SeizedAssets, priceWETHUSDC, OraclePriceScale)
	want := wMulDown(q.RepaidAssets, q.PreLIF)
	if d := new(big.Int).Sub(got, want); d.CmpAbs(big.NewInt(2)) > 0 {
		t.Fatalf("seized value %s vs repaid*LIF %s", got, want)
	}
	// bonus ~ 1105 * 0.0433 = 47.88 USDC
	if q.Bonus.Cmp(bi("47800000")) < 0 || q.Bonus.Cmp(bi("47950000")) > 0 {
		t.Fatalf("bonus %s", q.Bonus)
	}
}

func TestQuoteZones(t *testing.T) {
	cases := []struct {
		debt string
		want Zone
	}{{"0", ZoneNoDebt}, {"1000", ZoneHealthy}, {"2400", ZoneHealthy}, {"2401", ZonePreLiq}, {"2580", ZonePreLiq}, {"2581", ZoneLiquidatable}}
	for _, c := range cases {
		pos := Position{BorrowShares: usdcShares(c.debt), Collateral: exp10(18)}
		if got := QuoteMax(testParams, wad("0.86"), testMarket, pos, priceWETHUSDC).Zone; got != c.want {
			t.Errorf("debt %s: zone %s, want %s", c.debt, got, c.want)
		}
	}
	// no collateral value with debt -> liquidatable
	if z := QuoteMax(testParams, wad("0.86"), testMarket, Position{BorrowShares: usdcShares("1"), Collateral: new(big.Int)}, priceWETHUSDC).Zone; z != ZoneLiquidatable {
		t.Errorf("zero collateral: %s", z)
	}
}

func TestQuoteFullCloseFactor(t *testing.T) {
	// preLCF2 > 1 near LLTV: whole position closable, never more than the debt
	p := testParams
	p.PreLCF2 = wad("2")
	pos := Position{BorrowShares: usdcShares("2580"), Collateral: exp10(18)}
	q := QuoteMax(p, wad("0.86"), testMarket, pos, priceWETHUSDC)
	if q.RepaidShares.Cmp(pos.BorrowShares) != 0 {
		t.Fatalf("repaid shares %s, want all %s", q.RepaidShares, pos.BorrowShares)
	}
	if q.SeizedAssets.Cmp(pos.Collateral) > 0 {
		t.Fatalf("seized %s > collateral", q.SeizedAssets)
	}
}

func TestTopics(t *testing.T) {
	// cross-check against well-known Morpho Blue topics
	if TopicSetAuthorization != "0xd5e969f01efe921d3f766bdebad25f0a05e3f237311f56482bf132d0326309c0" {
		t.Errorf("SetAuthorization topic %s", TopicSetAuthorization)
	}
	if TopicLiquidate != "0xa4946ede45d0c6f06a0f5ce92c9ad3b4751452d2fe0e25010783bcab57a67e41" {
		t.Errorf("Liquidate topic %s", TopicLiquidate)
	}
}

// ---- fake chain ------------------------------------------------------------

type fakeChain struct {
	head  uint64
	logs  []eth.Log
	calls map[string][]byte // to|calldata-hex -> return
}

func (f *fakeChain) ChainID(context.Context) (uint64, error)     { return 8453, nil }
func (f *fakeChain) BlockNumber(context.Context) (uint64, error) { return f.head, nil }
func (f *fakeChain) BlockByNumber(context.Context, uint64) (*eth.Block, error) {
	return nil, fmt.Errorf("unused")
}
func (f *fakeChain) BlockReceipts(context.Context, uint64) ([]eth.Receipt, error) {
	return nil, fmt.Errorf("unused")
}

func (f *fakeChain) GetLogs(_ context.Context, q eth.LogFilter) ([]eth.Log, error) {
	if q.ToBlock-q.FromBlock+1 > 50 { // provider limit, forces the adaptive splitting
		return nil, &eth.RPCError{Code: -32005, Message: "query exceeds max block range 50"}
	}
	var out []eth.Log
	for _, l := range f.logs {
		if l.BlockNumber < q.FromBlock || l.BlockNumber > q.ToBlock {
			continue
		}
		if len(q.Addresses) > 0 && !contains(q.Addresses, l.Address) {
			continue
		}
		ok := true
		for i, set := range q.Topics {
			if len(set) == 0 {
				continue
			}
			if i >= len(l.Topics) || !contains(set, l.Topics[i]) {
				ok = false
				break
			}
		}
		if ok {
			out = append(out, l)
		}
	}
	return out, nil
}

func (f *fakeChain) CallAt(_ context.Context, to string, data []byte, _ uint64) ([]byte, error) {
	if r, ok := f.calls[strings.ToLower(to)+"|"+hex.EncodeToString(data)]; ok {
		return r, nil
	}
	return nil, &eth.RPCError{Code: 3, Message: "execution reverted"}
}

// fake block time: 2026-01-01 00:00 UTC + 6 hours per block (block 150 -> 2026-02-07, 300 -> 2026-03-17)
func fakeTime(b uint64) uint64 { return 1767225600 + b*86400/4 }

func (f *fakeChain) Call(_ context.Context, method string, params []any, out any) error {
	if method != "eth_getBlockByNumber" {
		return fmt.Errorf("unsupported %s", method)
	}
	n, err := eth.ParseQty(params[0].(string))
	if err != nil {
		return err
	}
	b, _ := json.Marshal(map[string]string{"timestamp": eth.Qty(fakeTime(n))})
	return json.Unmarshal(b, out)
}

func TestResultTimeInterpolation(t *testing.T) {
	r := &Result{Anchors: []Anchor{{100, 1000}, {200, 1200}, {300, 1300}}}
	for _, c := range []struct{ b, want uint64 }{{100, 1000}, {150, 1100}, {200, 1200}, {250, 1250}, {300, 1300}, {50, 900}, {400, 1400}} {
		if got, ok := r.Time(c.b); !ok || got != c.want {
			t.Errorf("Time(%d) = %d, want %d", c.b, got, c.want)
		}
	}
	if _, ok := (&Result{}).Time(5); ok {
		t.Error("no anchors must report ok=false")
	}
}

func contains(xs []string, x string) bool {
	for _, v := range xs {
		if strings.EqualFold(v, x) {
			return true
		}
	}
	return false
}

func a(n int) string { return fmt.Sprintf("0x%040x", n) }

func w(vs ...*big.Int) []byte {
	var b []byte
	for _, v := range vs {
		x := make([]byte, 32)
		v.FillBytes(x)
		b = append(b, x...)
	}
	return b
}

func aw(addr string) *big.Int { v, _ := new(big.Int).SetString(addr[2:], 16); return v }

func (f *fakeChain) on(to string, data []byte, ret []byte) {
	f.calls[strings.ToLower(to)+"|"+hex.EncodeToString(data)] = ret
}

func (f *fakeChain) log(block, idx uint64, addr string, data []byte, topics ...string) {
	f.logs = append(f.logs, eth.Log{Address: addr, Topics: topics, Data: data, BlockNumber: block, LogIndex: idx, TxHash: fmt.Sprintf("0x%064x", block*100+idx)})
}

func strRet(s string) []byte {
	b := w(big.NewInt(32), big.NewInt(int64(len(s))))
	pad := make([]byte, 32)
	copy(pad, s)
	return append(b, pad...)
}

func TestScannerPipeline(t *testing.T) {
	runPipeline(t, func(f *fakeChain) eth.Chain { return f }, Config{LogSpan: 40, MaxLogSpan: 1000})
}

// Same scenario, logs served by a fake HyperSync server that pages every 60
// blocks; the node behind it refuses eth_getLogs entirely.
func TestScannerPipelineHyperSync(t *testing.T) {
	var srv *httptest.Server
	runPipeline(t, func(f *fakeChain) eth.Chain {
		srv = fakeHyperSync(t, f)
		hs := hypersync.New(srv.URL, "tok")
		return &hypersync.Chain{Chain: noLogs{f}, HS: hs}
	}, Config{LogSpan: 1 << 40, MaxLogSpan: 1 << 40})
	srv.Close()
}

type noLogs struct{ *fakeChain }

func (noLogs) GetLogs(context.Context, eth.LogFilter) ([]eth.Log, error) {
	return nil, fmt.Errorf("node logs must not be used")
}

func fakeHyperSync(t *testing.T, f *fakeChain) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(401)
			return
		}
		var q struct {
			From    uint64 `json:"from_block"`
			ToBlock uint64 `json:"to_block"`
			Logs    []struct {
				Address []string   `json:"address"`
				Topics  [][]string `json:"topics"`
			} `json:"logs"`
		}
		if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
			t.Errorf("bad query: %v", err)
		}
		end := q.ToBlock - 1
		next := q.From + 60
		if next > q.ToBlock {
			next = q.ToBlock
		}
		if end >= next {
			end = next - 1
		}
		var topics [][]string
		for _, ts := range q.Logs[0].Topics {
			if len(ts) == 0 {
				ts = nil
			}
			topics = append(topics, ts)
		}
		var logs []map[string]any
		for _, l := range f.logs {
			if l.BlockNumber < q.From || l.BlockNumber > end || !match(l, q.Logs[0].Address, topics) {
				continue
			}
			m := map[string]any{"block_number": l.BlockNumber, "log_index": fmt.Sprintf("0x%x", l.LogIndex),
				"transaction_index": 0, "transaction_hash": l.TxHash, "address": l.Address,
				"data": "0x" + hex.EncodeToString(l.Data)}
			for i, tp := range l.Topics {
				m[fmt.Sprintf("topic%d", i)] = tp
			}
			logs = append(logs, m)
		}
		json.NewEncoder(w).Encode(map[string]any{"data": []any{map[string]any{"logs": logs}}, "next_block": next, "archive_height": 400})
	}))
}

func match(l eth.Log, addrs []string, topics [][]string) bool {
	if len(addrs) > 0 && !contains(addrs, l.Address) {
		return false
	}
	for i, set := range topics {
		if len(set) > 0 && (i >= len(l.Topics) || !contains(set, l.Topics[i])) {
			return false
		}
	}
	return true
}

func runPipeline(t *testing.T, mk func(*fakeChain) eth.Chain, base Config) {
	var (
		morpho, factory   = a(0xB0), a(0xFA)
		usdc, weth, oracl = a(0xA1), a(0xA2), a(0x0C)
		c1, c2            = a(0xC1), a(0xC2)
		liq               = a(0x1111)
		inZone, far, bad  = a(0xB1), a(0xB2), a(0xB3)
		left, empty, near = a(0xB4), a(0xB5), a(0xB6)
		stranger          = a(0xB9)
		idA               = "0x" + strings.Repeat("a", 64)
		idB               = "0x" + strings.Repeat("b", 64)
	)
	f := &fakeChain{head: 400, calls: map[string][]byte{}}

	// two pre-liq contracts (c2 on market B, nobody uses it)
	create := func(block uint64, c, id string) {
		idb, _ := hex.DecodeString(id[2:])
		data := append(idb, w(testParams.PreLltv, testParams.PreLCF1, testParams.PreLCF2, testParams.PreLIF1, testParams.PreLIF2, aw(oracl))...)
		f.log(block, 0, factory, data, TopicCreatePreLiquidation, AddrTopic(c))
	}
	create(100, c1, idA)
	create(105, c2, idB)

	// opt-ins: five stay, one leaves
	auth := func(block uint64, borrower, c string, on bool) {
		v := big.NewInt(0)
		if on {
			v = big.NewInt(1)
		}
		f.log(block, 1, morpho, w(v), TopicSetAuthorization, AddrTopic(borrower), AddrTopic(borrower), AddrTopic(c))
	}
	for i, b := range []string{inZone, far, bad, left, empty, near} {
		auth(110+uint64(i), b, c1, true)
	}
	auth(200, left, c1, false)

	// history: one pre-liquidation of 1000 USDC repaid for 0.35 WETH
	f.log(150, 2, c1, w(bi("1000000000"), usdcShares("1000"), bi("350000000000000000")),
		TopicPreLiquidate, idA, AddrTopic(liq), AddrTopic(inZone))
	// normal liquidations: one of an opted-in borrower (counts), one stranger (ignored)
	f.log(300, 3, morpho, w(bi("500000000"), usdcShares("500"), bi("180000000000000000"), new(big.Int), new(big.Int)),
		TopicLiquidate, idA, AddrTopic(liq), AddrTopic(bad))
	f.log(301, 3, morpho, w(bi("1"), bi("1"), bi("1"), new(big.Int), new(big.Int)),
		TopicLiquidate, idA, AddrTopic(liq), AddrTopic(stranger))

	// eth_calls
	idw := func(id string) []byte { b, _ := hex.DecodeString(id[2:]); return b }
	for _, id := range []string{idA, idB} {
		f.on(morpho, call("idToMarketParams(bytes32)", idw(id)), w(aw(usdc), aw(weth), aw(oracl), aw(a(0x1A)), wad("0.86")))
		f.on(morpho, call("market(bytes32)", idw(id)), w(new(big.Int), new(big.Int), testMarket.TotalBorrowAssets, testMarket.TotalBorrowShares, big.NewInt(1), new(big.Int)))
	}
	f.on(usdc, call("symbol()"), strRet("USDC"))
	f.on(usdc, call("decimals()"), w(big.NewInt(6)))
	f.on(weth, call("symbol()"), strRet("WETH"))
	f.on(weth, call("decimals()"), w(big.NewInt(18)))
	f.on(oracl, call("price()"), w(priceWETHUSDC))
	debts := map[string]string{inZone: "2550", far: "1000", bad: "2700", empty: "0", near: "2360"}
	for b, d := range debts {
		f.on(morpho, call("isAuthorized(address,address)", addrWord(b), addrWord(c1)), w(big.NewInt(1)))
		f.on(morpho, call("position(bytes32,address)", idw(idA), addrWord(b)), w(new(big.Int), usdcShares(d), exp10(18)))
	}

	base.Morpho, base.Factory, base.From, base.Workers, base.PriceEvents = morpho, factory, 90, 3, true
	r, err := New(mk(f), base).Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	if len(r.Contracts) != 2 || r.Contracts[0].Address != c1 || r.Contracts[0].MarketID != idA {
		t.Fatalf("contracts %+v", r.Contracts)
	}
	if r.Contracts[0].Params.PreLIF2.Cmp(wad("1.05")) != 0 || r.Contracts[0].Params.Oracle != oracl {
		t.Fatalf("params %+v", r.Contracts[0].Params)
	}
	if got := len(r.OptIns[c1]); got != 5 || r.EverOptedIn != 6 {
		t.Fatalf("opted in now %d (want 5), ever %d (want 6)", got, r.EverOptedIn)
	}
	if m := r.Markets[idA]; m.Label() != "WETH/USDC" || m.LoanDecimals != 6 {
		t.Fatalf("market %+v", m)
	}
	if len(r.Events) != 1 || r.Events[0].Borrower != inZone || r.Events[0].Liquidator != liq {
		t.Fatalf("events %+v", r.Events)
	}
	// 0.35 WETH * 3000 = 1050 USDC seized value - 1000 repaid = 50 USDC
	if r.Events[0].Bonus.Cmp(bi("50000000")) != 0 {
		t.Fatalf("event bonus %s", r.Events[0].Bonus)
	}
	if len(r.MissedLiquidations) != 1 || r.MissedLiquidations[0].Borrower != bad {
		t.Fatalf("missed %+v", r.MissedLiquidations)
	}
	zones := map[string]Zone{}
	for _, s := range r.Snapshots {
		zones[s.Borrower] = s.Quote.Zone
	}
	want := map[string]Zone{inZone: ZonePreLiq, far: ZoneHealthy, bad: ZoneLiquidatable, empty: ZoneNoDebt, near: ZoneHealthy}
	for b, z := range want {
		if zones[b] != z {
			t.Errorf("%s: zone %s want %s", b, zones[b], z)
		}
	}
	if _, ok := zones[left]; ok {
		t.Errorf("opted-out borrower should not be in the snapshot")
	}

	var buf bytes.Buffer
	WriteReport(&buf, "test", r)
	out := buf.String()
	for _, s := range []string{"PRE-LIQ NOW 1", "PreLiquidate events = 1", "opted-in borrowers = 1", "97-100% of preLLTV",
		"MONTH BY MONTH", "2026-02            1         1,000           50", "2026-03            0", "TOTAL              1         1,000           50"} {
		if !strings.Contains(out, s) {
			t.Errorf("report missing %q\n%s", s, out)
		}
	}
	dir := t.TempDir()
	files, err := WriteCSVs(dir, r)
	if err != nil || len(files) != 4 {
		t.Fatalf("csv %v %v", files, err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "positions.csv"))
	if strings.Count(string(b), "\n") != 6 {
		t.Errorf("positions.csv rows:\n%s", b)
	}
	if testing.Verbose() {
		fmt.Println(out)
	}
}
