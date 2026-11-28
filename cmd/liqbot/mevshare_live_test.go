package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/dexquote"
	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/dumidu/mev-sim/internal/mevshare"
	"github.com/dumidu/mev-sim/internal/modules/backrun"
	"github.com/dumidu/mev-sim/internal/monitor"
	"github.com/dumidu/mev-sim/internal/signer"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/holiman/uint256"
)

// Hand-computed: gas 350,000 x base 2 gwei = 7e14 wei; x 1.125 = 7.875e14; x 1.3 = 1.02375e15 = minProfit.
// profit 0.01 ETH (1e16): bid = 0.9 x (1e16 - 1.02375e15) = 8.078625e15 wei; the owner keeps 1.921375e15 wei,
// the bot pays ~350k x 2 gwei = 7e14 wei of gas -> +1.22e15 wei net for us (ESTIMATED: gas used varies).
func TestMsBidPlan(t *testing.T) {
	minP, bid, ok := msBidPlan(big.NewInt(1e16), 350000, 2e9, 1.3, 9000)
	if !ok || minP.String() != "1023750000000000" || bid.String() != "8078625000000000" {
		t.Fatalf("min %s bid %s ok %v", minP, bid, ok)
	}
	if _, _, ok := msBidPlan(big.NewInt(1023750000000000), 350000, 2e9, 1.3, 9000); ok {
		t.Fatal("a profit equal to the gas floor must not be sent")
	}
}

func a20(s string) [20]byte { a, _ := dexquote.ParseAddr(s); return a }

func TestMsRouteFor(t *testing.T) {
	o := &backrun.Opp{Buy: "0x88e6a0c2ddd26feeb64f039a2c41296fcb3f5640", Sell: "0xb4e16d0168e52d35cacd2c6185b44281ec28c9dc"}
	x, y := a20("0xA0b86991c6218b36c1d19D4a2e9Eb0cE3606eB48"), a20("0xC02aaA39b223FE8D0A0e5C4F27eAD9083C756Cc2")
	r, err := msRouteFor(o, false, true, x, y)
	if err != nil || len(r) != 82 || hex.EncodeToString(r[:20]) != "88e6a0c2ddd26feeb64f039a2c41296fcb3f5640" || r[20] != 0 ||
		hex.EncodeToString(r[21:41]) != "a0b86991c6218b36c1d19d4a2e9eb0ce3606eb48" || r[61] != 1 ||
		hex.EncodeToString(r[62:82]) != "c02aaa39b223fe8d0a0e5c4f27ead9083c756cc2" {
		t.Fatalf("route %x %v", r, err)
	}
}

// liveDry: a WETH-counted pair (X = USDC-like token0, WETH token1), a fake relay, a live sender with tiny caps.
func liveDry(t *testing.T, relay string) (*msDry, *msLive) {
	weth := a20("0xC02aaA39b223FE8D0A0e5C4F27eAD9083C756Cc2")
	x := a20("0xA0b86991c6218b36c1d19D4a2e9Eb0cE3606eB48")
	dr := &msDry{head: chain.Header{Number: 100, BaseFee: 2e9}, weth: strings.ToLower(dexquote.Addr(weth).String())}
	dr.pairs = []m3Pair{{name: "USDC/WETH", t0: ckToken{a: x}, t1: ckToken{a: weth}, y: ckToken{a: weth}, yIs0: false}}
	dr.pools = []m3Pool{{addr: "0x88e6a0c2ddd26feeb64f039a2c41296fcb3f5640", label: "univ3 500"},
		{addr: "0xb4e16d0168e52d35cacd2c6185b44281ec28c9dc", label: "univ2", v2: true}}
	bot, _ := signer.NewRandom(1)
	auth, _ := signer.NewRandom(1)
	l := &msLive{cl: mevshare.NewClient(relay, auth), bot: bot, contract: a20("0x00000000000000000000000000000000000000c0"),
		weth: weth, gasLimit: 600000, gasEst: 350000, tipWei: new(big.Int), margin: 1.3, bidBps: 9000, ahead: 2,
		results: make(chan msSendResult, 4), sims: make(chan msSimResult, 4), simWhy: map[string]int{}, sentTx: map[string]*msRow{}, refused: map[string]int{}, keptWei: new(big.Int),
		gasWei: new(big.Int), bidWei: new(big.Int), ctx: context.Background(), notify: &monitor.Notifier{},
		builders: []string{"flashbots"}}
	l.guard = mevshare.NewGuard(mevshare.Limits{MaxSizeUSD: 5000, MaxBundlesDay: 10, MaxReverted: 0})
	l.guard.SetBotBalance(big.NewInt(1e17))
	l.nonce.Store(7)
	l.nonceOK.Store(true)
	dr.live = l
	return dr, l
}

func liveRow(profitWei uint64) *msRow {
	o := &backrun.Opp{Buy: "0x88e6a0c2ddd26feeb64f039a2c41296fcb3f5640", Sell: "0xb4e16d0168e52d35cacd2c6185b44281ec28c9dc",
		In: uint256.NewInt(1e18), Profit: uint256.NewInt(profitWei)}
	return &msRow{hash: "0x" + strings.Repeat("ab", 32), opp: o, profit: o.Profit, in: o.In, sizeUSD: 3000, send: true}
}

// a WOULD SEND row becomes the exact bundle: [hint hash, our signed tx] for blocks 101..103, the tx calls our contract
// with backrun(WETH, 1e18, minProfit, bid, 103, route), nonce 7, tip 0, maxFee 2 x base; a landed tx = WON.
func TestTrySendAndLand(t *testing.T) {
	var body []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ = io.ReadAll(r.Body)
		_ = json.NewEncoder(w).Encode(map[string]any{"result": map[string]string{"bundleHash": "0xbb"}})
	}))
	defer srv.Close()
	dr, l := liveDry(t, srv.URL)
	r := liveRow(1e16)
	if why := l.trySend(dr, r); why != "" {
		t.Fatal(why)
	}
	select {
	case sr := <-l.results:
		l.onResult(sr)
	case <-time.After(3 * time.Second):
		t.Fatal("no relay answer")
	}
	if r.bundleHash != "0xbb" || l.accepted != 1 || r.bidWei.String() != "8078625000000000" || r.maxBlock != 103 {
		t.Fatalf("row %+v", r)
	}
	var req struct {
		Params []struct {
			Inclusion struct{ Block, MaxBlock string }
			Body      []struct {
				Hash, Tx  string
				CanRevert *bool
			}
		}
	}
	if err := json.Unmarshal(body, &req); err != nil {
		t.Fatal(err)
	}
	p := req.Params[0]
	if p.Inclusion.Block != "0x65" || p.Inclusion.MaxBlock != "0x67" || p.Body[0].Hash != r.hash || p.Body[1].CanRevert == nil ||
		*p.Body[1].CanRevert {
		t.Fatalf("bundle %s", body)
	}
	raw, _ := hex.DecodeString(strings.TrimPrefix(p.Body[1].Tx, "0x"))
	var tx types.Transaction
	if err := tx.UnmarshalBinary(raw); err != nil {
		t.Fatal(err)
	}
	route, _ := msRouteFor(r.opp, false, true, dr.pairs[0].t0.a, l.weth)
	want := mevshare.Calldata(l.weth, big.NewInt(1e18), big.NewInt(1023750000000000), big.NewInt(8078625000000000), 103, route)
	if tx.Nonce() != 7 || tx.GasTipCap().Sign() != 0 || tx.GasFeeCap().Uint64() != 4e9 || tx.Gas() != 600000 ||
		hex.EncodeToString(tx.Data()) != hex.EncodeToString(want) || "0x"+hex.EncodeToString(tx.Hash().Bytes()) != r.txHash {
		t.Fatalf("tx nonce %d tip %v fee %v gas %d data ok %v", tx.Nonce(), tx.GasTipCap(), tx.GasFeeCap(), tx.Gas(),
			hex.EncodeToString(tx.Data()) == hex.EncodeToString(want))
	}
	// the block with our tx: WON, gas counted, kept = profit - bid
	l.onBlock(chain.Header{Number: 101}, []eth.Receipt{{TxHash: r.txHash, Status: 1, GasUsed: 330000, EffectiveGasPrice: big.NewInt(2e9)}})
	if !r.won || l.won != 1 || l.keptWei.String() != "1921375000000000" || l.gasWei.String() != "660000000000000" {
		t.Fatalf("won %v kept %s gas %s", r.won, l.keptWei, l.gasWei)
	}
}

func TestTrySendRefusals(t *testing.T) {
	dr, l := liveDry(t, "https://127.0.0.1:1")
	if why := l.trySend(dr, liveRow(1e14)); why != "profit below gas" {
		t.Fatalf("small: %q", why)
	}
	r := liveRow(1e16)
	r.sizeUSD = 6000
	if why := l.trySend(dr, r); !strings.Contains(why, "size") {
		t.Fatalf("size cap: %q", why)
	}
	dr.pairs[0].y, dr.pairs[0].yIs0 = dr.pairs[0].t0, true // a USDC-counted cycle: the contract can only bid in WETH
	if why := l.trySend(dr, liveRow(1e16)); !strings.Contains(why, "WETH") {
		t.Fatalf("non-WETH: %q", why)
	}
	dr.pairs[0].y, dr.pairs[0].yIs0 = dr.pairs[0].t1, false
	r = liveRow(1e16)
	r.unverified = true
	if why := l.trySend(dr, r); why != "unverified token" {
		t.Fatalf("unverified: %q", why)
	}
	l.nonceOK.Store(false)
	if why := l.trySend(dr, liveRow(1e16)); why != "nonce unknown" {
		t.Fatalf("nonce: %q", why)
	}
}

// our tx landed REVERTED (a builder broke canRevert=false): the guard kills all further sends
func TestLandedRevertKills(t *testing.T) {
	dr, l := liveDry(t, "https://127.0.0.1:1")
	r := liveRow(1e16)
	r.txHash, r.maxBlock, r.bidWei = "0xdead", 103, big.NewInt(0)
	l.sentTx[r.txHash] = r
	l.onBlock(chain.Header{Number: 101}, []eth.Receipt{{TxHash: "0xdead", Status: 0, GasUsed: 100000, EffectiveGasPrice: big.NewInt(1)}})
	if l.revertedWins != 1 || !strings.Contains(l.trySend(dr, liveRow(1e16)), "killed") {
		t.Fatalf("not killed: %s", l.report())
	}
}

// the WON row takes kept / bid from the contract's own Backrun event (OBSERVED), not from our prediction
func TestBackrunEvent(t *testing.T) {
	// = forge inspect EthBackrun events (2026-11-26)
	if topicBackrun != "0xcbf9eaf22e72b2c02345ab8a96af2fc3dd5f58c3b366503e665168b82283abfb" {
		t.Fatal("topic")
	}
	c := a20("0x00000000000000000000000000000000000000c0")
	w := func(v int64) []byte { b := make([]byte, 32); big.NewInt(v).FillBytes(b); return b }
	data := append(append(w(1e18), w(5e15)...), w(4e15)...)
	rc := eth.Receipt{Logs: []eth.Log{{Address: "0x00000000000000000000000000000000000000c0", Topics: []string{topicBackrun, "0x01"}, Data: data}}}
	p, b, ok := msBackrunEvent(rc, c)
	if !ok || p.Int64() != 5e15 || b.Int64() != 4e15 {
		t.Fatalf("%v %v %v", p, b, ok)
	}
	rc.Logs[0].Address = "0x00000000000000000000000000000000000000c1" // someone else's contract: ignored
	if _, _, ok := msBackrunEvent(rc, c); ok {
		t.Fatal("foreign log accepted")
	}
}

// 2026-11-27 live: a stale book (lag) and a gap that existed before the hint are refused; the same tx twice too;
// refusals do not use up the daily bundle cap
func TestTrySendStaleGuards(t *testing.T) {
	dr, l := liveDry(t, "https://127.0.0.1:1")
	r := liveRow(1e16)
	r.lag = 3
	if why := l.trySend(dr, r); why != "book behind the chain" {
		t.Fatalf("lag: %q", why)
	}
	r = liveRow(1e16)
	r.preProfit = uint256.NewInt(5e15) // half of the post-hint profit already there
	if why := l.trySend(dr, r); why != "gap was there before the hint" {
		t.Fatalf("pre-gap: %q", why)
	}
	r = liveRow(1e16)
	r.preProfit = uint256.NewInt(4e15) // 40 %: the hint made most of it -> allowed
	if why := l.trySend(dr, r); why != "" {
		t.Fatalf("hint-made gap refused: %q", why)
	}
	dup := liveRow(1e16)
	dup.hash = "0x" + strings.Repeat("cd", 32) // another hint, identical backrun
	if why := l.trySend(dr, dup); why != "same tx already sent" {
		t.Fatalf("duplicate: %q", why)
	}
	if sent, _, _ := l.guard.Snapshot(); sent != 1 {
		t.Fatalf("daily count %d: refusals must not count", sent)
	}
}

// post-landing diagnostics: the user's raw tx is fetched by hash, then mev_simBundle [user tx, our tx] with
// parentBlock = landBlock - 1 is sent with the same auth; ok / revert / never-landed are counted
func TestPostLandingSim(t *testing.T) {
	var simBodies []string
	revert := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		switch {
		case strings.Contains(string(b), "eth_getRawTransactionByHash"):
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":"0x02aa"}`))
		case strings.Contains(string(b), "mev_simBundle"):
			if r.Header.Get("X-Flashbots-Signature") == "" {
				t.Error("sim without auth")
			}
			simBodies = append(simBodies, string(b))
			if revert {
				_, _ = w.Write([]byte(`{"result":{"success":false,"error":"execution reverted","stateBlock":"0x64"}}`))
			} else {
				_, _ = w.Write([]byte(`{"result":{"success":true,"stateBlock":"0x64","profit":"0x10","mevGasPrice":"0x1","gasUsed":"0x5208"}}`))
			}
		}
	}))
	defer srv.Close()
	_, l := liveDry(t, srv.URL)
	l.rpc = eth.NewClient(srv.URL)
	row := func() *msRow {
		r := liveRow(1e16)
		r.sent, r.landed, r.landBlock, r.landTxHash, r.rawTx, r.txHash = true, true, 101, "0xuser", []byte{0x02, 0xbb}, "0xours"
		return r
	}
	l.afterFinish(row())
	l.onSim(<-l.sims)
	revert = true
	l.afterFinish(row())
	l.onSim(<-l.sims)
	never := liveRow(1e16)
	never.sent = true
	l.afterFinish(never)
	if l.simOK != 1 || l.simRevert != 1 || l.simNoLand != 1 || l.simWhy["execution reverted"] != 1 {
		t.Fatalf("ok %d revert %d noland %d why %v", l.simOK, l.simRevert, l.simNoLand, l.simWhy)
	}
	if len(simBodies) != 2 || !strings.Contains(simBodies[0], `"body":[{"tx":"0x02aa","canRevert":false},{"tx":"0x02bb","canRevert":false}]`) ||
		!strings.Contains(simBodies[0], `{"parentBlock":"0x64"}`) || !strings.Contains(simBodies[0], `"inclusion":{"block":"0x65"}`) {
		t.Fatalf("sim body %v", simBodies)
	}
	if !strings.Contains(l.report(), "SIM after landing: ok 1 revert 1") {
		t.Fatal(l.report())
	}
}

// a hint that arrives while the book is one block behind waits, then is decided once the book caught up
// (too old: dropped); dry runs (live nil) never park
func TestParkedHints(t *testing.T) {
	dr, _ := liveDry(t, "https://127.0.0.1:1")
	dr.tip.Store(101) // chain has block 101, the book is at 100
	dr.onHint(msHint{recv: time.Now(), ev: msEvent{Hash: "0xa"}})
	dr.onHint(msHint{recv: time.Now().Add(-20 * time.Second), ev: msEvent{Hash: "0xb"}})
	if len(dr.parked) != 2 || dr.stats.hints != 0 || dr.stats.parked != 2 {
		t.Fatalf("parked %d hints %d", len(dr.parked), dr.stats.hints)
	}
	dr.drainParked() // still behind: nothing happens
	if len(dr.parked) != 2 {
		t.Fatal("drained while behind")
	}
	dr.head.Number = 101
	dr.drainParked()
	if len(dr.parked) != 0 || dr.stats.hints != 1 || dr.stats.parkedOld != 1 {
		t.Fatalf("after catch-up: parked %d hints %d old %d", len(dr.parked), dr.stats.hints, dr.stats.parkedOld)
	}
	dr.live, dr.tip = nil, atomic.Uint64{}
	dr.tip.Store(500)
	dr.onHint(msHint{recv: time.Now(), ev: msEvent{Hash: "0xc"}})
	if dr.stats.hints != 2 {
		t.Fatal("a dry run must not park")
	}
}
