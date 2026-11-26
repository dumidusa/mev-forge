package main

import (
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/dumidu/mev-sim/internal/mevshare"
	"github.com/dumidu/mev-sim/internal/monitor"
	"github.com/holiman/uint256"
)

// the real path: a WOULD SEND row is sent (fake relay), lands in a block = WON; another is refused by the size cap.
// The snapshot shows the win (kept = 0.01 - bid 0.008078625 = 0.001921375 WETH, hand-computed in TestMsBidPlan),
// the funnel's SENT / WON steps and both rows with the right status.
func TestMsDashFlow(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"result": map[string]string{"bundleHash": "0xbb"}})
	}))
	defer srv.Close()
	dr, l := liveDry(t, srv.URL)
	dr.usd = map[string]float64{dr.weth: 2000}
	dr.wanted, dr.started = map[string]int{}, time.Now().Add(-time.Hour)
	dr.stats = msDryStats{hints: 1000, swapHints: 400, hidden: 200, otherDex: 50, unwatched: 30, evaluated: 120, noGap: 100, wouldSend: 2}
	won := liveRow(1e16)
	won.pair, won.grossUSD, won.recv = "USDC/WETH", 20, time.Now()
	if why := l.trySend(dr, won); why != "" {
		t.Fatal(why)
	}
	l.onResult(<-l.results)
	big1 := liveRow(1e16)
	big1.sizeUSD, big1.pair = 9000, "USDC/WETH"
	if why := l.trySend(dr, big1); !strings.HasPrefix(why, "size") {
		t.Fatal(why)
	}
	dr.recent = []*msRow{won, big1}
	l.onBlock(chain.Header{Number: 101}, []eth.Receipt{{TxHash: won.txHash, Status: 1, GasUsed: 330000, EffectiveGasPrice: big.NewInt(2e9)}})
	dr.head.Number = 101

	s := dr.dashSnapshot(time.Now(), "running")
	if s.Mode != "live" || s.Money.Won != 1 || s.Money.WonDay != 1 || math.Abs(s.Money.KeptEth-0.001921375) > 1e-12 ||
		math.Abs(s.Money.KeptDayEth-0.001921375) > 1e-12 || s.Money.LastWin == nil || s.Money.LastWin.Tx != won.txHash {
		t.Fatalf("money %+v", s.Money)
	}
	f := map[string]msDashStep{}
	for _, st := range s.Funnel {
		f[st.Key] = st
	}
	if len(s.Funnel) != 7 || f["hints"].N != 1000 || f["pools"].N != 120 || f["gap"].N != 20 || f["sent"].N != 1 || f["won"].N != 1 ||
		f["pools"].Why[0].Label != "swap amounts hidden" || f["sent"].Why[0].Label != "size above cap" {
		t.Fatalf("funnel %+v", s.Funnel)
	}
	if len(s.Rows) != 2 || s.Rows[0].Status != "refused" || s.Rows[0].Why != "size above cap" || s.Rows[1].Status != "won" ||
		s.Rows[1].Tx != won.txHash || math.Abs(s.Rows[1].BidUSD-8078625e9/1e18*2000) > 1e-9 {
		t.Fatalf("rows %+v", s.Rows)
	}
	if s.Health.BotEth != 0.1 || s.Health.RelayOK != 1 || s.Health.LastHintS != -1 {
		t.Fatalf("health %+v", s.Health)
	}
}

func TestMsDashRowStatus(t *testing.T) {
	dr, _ := liveDry(t, "https://127.0.0.1:1")
	dr.head.Number = 200
	for _, c := range []struct {
		r       msRow
		st, why string
	}{
		{msRow{refused: "bot balance 1 wei < floor 2"}, "refused", "bot balance below floor"},
		{msRow{sent: true, sendErr: "post https://relay.example/x: timeout", maxBlock: 300}, "relay-error", ""},
		{msRow{sent: true, maxBlock: 300}, "pending", ""},
		{msRow{sent: true, maxBlock: 150}, "not-included", ""},
		{msRow{sent: true, maxBlock: 150, landed: true, backrun: true, backTo: "0x1111111111111111111111111111111111112222"}, "not-included",
			"rival 0x1111…2222 backran it"},
		{msRow{sent: true, won: true, maxBlock: 150}, "won", ""},
		{msRow{sent: true, wonGasWei: big.NewInt(1), maxBlock: 150}, "reverted", "landed reverted"},
	} {
		if st, why := dr.rowStatus(&c.r); st != c.st || why != c.why {
			t.Errorf("%+v -> %s %q, want %s %q", c.r, st, why, c.st, c.why)
		}
	}
	dr.live = nil
	if st, _ := dr.rowStatus(&msRow{}); st != "dry" {
		t.Fatal(st)
	}
}

func TestMsTopWhy(t *testing.T) {
	got := msTopWhy(map[string]int{"a": 5, "b": 9, "c": 1, "d": 2, "z": 0}, 2)
	if len(got) != 3 || got[0] != (msDashWhy{"b", 9}) || got[1] != (msDashWhy{"a", 5}) || got[2] != (msDashWhy{"other", 3}) {
		t.Fatalf("%+v", got)
	}
}

// no key, no URL, no file path in what the dashboard serves, even when every secret-looking setting is set
func TestMsDashNoSecrets(t *testing.T) {
	dr, l := liveDry(t, "https://relay.example/SECRET-relay-path")
	dr.rpc = eth.NewClient("https://rpc.example/v2/SECRET-rpc-key")
	l.rpc = dr.rpc
	l.notify = &monitor.Notifier{Webhook: "https://discord.com/api/webhooks/SECRET-hook"}
	l.guard = mevshare.NewGuard(mevshare.Limits{KillFile: "/keys/SECRET-dir/mevshare.KILL", MaxGasWeiDay: big.NewInt(6e15)})
	l.refused["sign: keystore /keys/SECRET-dir/eth-bot"] = 1 // a refusal text that names a path: the page shows only the group
	dr.usd = map[string]float64{dr.weth: 2000}
	r := liveRow(1e16)
	r.refused = "sign: keystore /keys/SECRET-dir/eth-bot"
	dr.recent = []*msRow{r}
	mux := http.NewServeMux()
	snap := dr.dashSnapshot(time.Now(), "running")
	msDashHandlers(mux, func() *msDashState { return snap })
	for _, path := range []string{"/state", "/dash"} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		b := rec.Body.String()
		for _, bad := range []string{"SECRET", "BOT_KEY_PW", "keystore", "/keys/", "discord.com/api", "rpc.example", "relay.example"} {
			if strings.Contains(b, bad) {
				t.Fatalf("%s leaks %q", path, bad)
			}
		}
		if path == "/state" && strings.Contains(b, "://") {
			t.Fatalf("/state carries a URL: %s", b)
		}
	}
}

// /state is JSON, /dash is the page, nothing external loads (CSP + no remote src), writes are refused.
func TestMsDashHTTP(t *testing.T) {
	mux := http.NewServeMux()
	var st *msDashState
	msDashHandlers(mux, func() *msDashState { return st })
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", "/state", nil))
	var got msDashState
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || got.Phase != "starting" {
		t.Fatalf("starting state %v %s", err, rec.Body)
	}
	st = &msDashState{Phase: "running", Mode: "dry", Head: 26312480, Funnel: []msDashStep{{Key: "hints", N: 7}}}
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", "/state", nil))
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || got.Head != 26312480 || got.Funnel[0].N != 7 ||
		rec.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("state %v %+v", err, got)
	}
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", "/dash", nil))
	b := rec.Body.String()
	if !strings.Contains(b, "<title>MEV-Share backrun</title>") || !strings.Contains(b, `fetch("state"`) ||
		!strings.Contains(rec.Header().Get("Content-Security-Policy"), "default-src 'none'") {
		t.Fatal("page / CSP")
	}
	for _, ext := range []string{"<script src", "stylesheet", "@import", "@font-face", "fonts.g", "cdn", "googletagmanager"} {
		if strings.Contains(strings.ToLower(b), strings.ToLower(ext)) {
			t.Fatalf("the page loads something external: %q", ext)
		}
	}
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("POST", "/state", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST -> %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/dash" {
		t.Fatalf("/ -> %d %s", rec.Code, rec.Header().Get("Location"))
	}
}

// TestMsDashFixtures writes FAKE states for the design screenshots (MSDASH_FIXTURES=dir go test -run Fixtures).
func TestMsDashFixtures(t *testing.T) {
	dir := os.Getenv("MSDASH_FIXTURES")
	if dir == "" {
		t.Skip("set MSDASH_FIXTURES=dir to write the screenshot fixtures")
	}
	now := time.Now()
	write := func(name string, s *msDashState) {
		b, _ := json.MarshalIndent(s, "", " ")
		if err := os.WriteFile(filepath.Join(dir, name+".json"), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("starting", &msDashState{Phase: "starting", Now: now.UnixMilli(), Funnel: []msDashStep{}, Rows: []msDashRow{}})
	for _, mode := range []string{"live", "dry"} {
		for _, rich := range []bool{true, false} {
			dr, l := fakeDash(t, now, rich)
			if mode == "dry" {
				dr.live = nil
			}
			name := mode + map[bool]string{true: "-rich", false: "-empty"}[rich]
			write(name, dr.dashSnapshot(now, "running"))
			_ = l
		}
	}
	// risk: kill file set, bot balance just above the floor, hints stale, gas near the cap
	dr, l := fakeDash(t, now, true)
	kf := filepath.Join(t.TempDir(), "mevshare.KILL")
	_ = os.WriteFile(kf, nil, 0o644)
	l.guard = mevshare.NewGuard(mevshare.Limits{MaxSizeUSD: 2000, MaxGasWeiDay: ethToWei(0.006), MinBotWei: ethToWei(0.002), KillFile: kf})
	l.guard.SetBotBalance(ethToWei(0.0031))
	l.guard.Landed(ethToWei(0.0052), false)
	dr.lastHintNs.Store(now.Add(-48 * time.Second).UnixNano())
	write("live-risk", dr.dashSnapshot(now, "running"))
}

// fakeDash: a FAKE 6-hour live run for the screenshots (numbers invented, shaped like the dry-run logs).
func fakeDash(t *testing.T, now time.Time, rich bool) (*msDry, *msLive) {
	dr, l := liveDry(t, "https://127.0.0.1:1")
	dr.usd = map[string]float64{dr.weth: 1694}
	dr.started = now.Add(-6*time.Hour - 12*time.Minute)
	dr.head = chain.Header{Number: 26312480, BaseFee: 124e6, Timestamp: uint64(now.Add(-7 * time.Second).Unix())}
	dr.minNet, dr.minUSD, dr.bidShare = 0.10, 0.50, 0.90
	dr.pools, dr.pairs = make([]m3Pool, 214), make([]m3Pair, 61)
	dr.lastHintNs.Store(now.Add(-600 * time.Millisecond).UnixNano())
	l.guard = mevshare.NewGuard(mevshare.Limits{MaxSizeUSD: 2000, MaxGasWeiDay: ethToWei(0.006), MinBotWei: ethToWei(0.002)})
	l.guard.SetBotBalance(ethToWei(0.0081))
	dr.wanted = map[string]int{}
	if !rich {
		dr.started = now.Add(-4 * time.Minute)
		dr.stats = msDryStats{hints: 3120, swapHints: 1205, hidden: 640, otherDex: 280, unwatched: 251, evaluated: 34, noGap: 34, blocks: 19}
		for i := 0; i < 34; i++ {
			dr.stats.decide = append(dr.stats.decide, time.Duration(180+i*7)*time.Microsecond)
		}
		return dr, l
	}
	dr.stats = msDryStats{hints: 318_440, swapHints: 121_907, hidden: 63_118, otherDex: 31_402, unwatched: 17_545, evaluated: 9_842,
		noGap: 8_904, wouldSend: 214, blocks: 1_853, blockFails: 2}
	for i := 0; i < 4096; i++ {
		dr.stats.decide = append(dr.stats.decide, time.Duration(150+(i*37)%900)*time.Microsecond)
	}
	l.guard.Landed(ethToWei(0.00113), false)
	for i := 0; i < 4; i++ {
		l.guard.Allow(100)
	}
	l.sent, l.accepted, l.errs, l.won = 61, 60, 1, 4
	l.refused = map[string]int{"not a WETH cycle (bid needs WETH)": 97, "size $2400 > cap $2000": 31, "unverified token": 19,
		"profit below gas": 6}
	l.keptWei, l.bidWei, l.gasWei = ethToWei(0.01734), ethToWei(0.1491), ethToWei(0.00262)
	l.rollDay(now)
	l.keptDayWei, l.wonDay = ethToWei(0.00611), 2
	l.lastWin = &msWin{at: now.Add(-23 * time.Minute), block: 26312366, tx: "0x6c1e0f5a9b2d47e3c8a1f09d2b7e64a3c5d8e1f20a9b3c4d5e6f708192a3b4c5",
		pair: "USDC/WETH", keptWei: ethToWei(0.00402)}
	dr.wantedLanded, dr.wantedBack = 163, 131
	dr.wanted = map[string]int{"0x1f2f10d1c40777ae1da742455c65828ff36df387": 52, "0xa69babef1ca67a37ffaf7a485dfff3382056e78c": 31,
		"0x0000e0ca771e21bd00057f54a68c30d400000000": 19, "0x6b75d8af000000e20b7a7ddf000ba900b4009a80": 11,
		"0x00000000003b3cc22af3ae1eac0440bcee416b40": 8, "0x51c72848c68a965f66fa7a88855f9f7784502a7f": 6, "0x3d71d79c224998e608d03c5ec9b405e7a38505f0": 4}
	pairs := []string{"USDC/WETH", "WETH/USDT", "WBTC/WETH", "wstETH/WETH", "DAI/WETH", "PEPE/WETH"}
	type st struct {
		sent, won, err, landed bool
		refused                string
		ahead                  int64
	}
	plan := []st{{sent: true, ahead: 2}, {refused: "not a WETH cycle (bid needs WETH)"}, {sent: true, ahead: 1}, {sent: true, landed: true},
		{sent: true, won: true}, {sent: true}, {refused: "size $2400 > cap $2000"}, {sent: true, landed: true}, {sent: true},
		{sent: true, err: true}, {sent: true, landed: true}, {refused: "unverified token"}, {sent: true, won: true}, {sent: true}}
	gross := []float64{2.41, 0.83, 14.9, 1.27, 6.02, 0.61, 38.5, 3.3, 0.95, 1.8, 9.7, 0.72, 22.4, 1.1}
	for i := 0; i < msDashRecent; i++ {
		p := plan[i%len(plan)]
		g := gross[i%len(gross)] * (1 + float64(i%5)/7)
		r := &msRow{recv: now.Add(-time.Duration(i*397+40) * time.Second), pair: pairs[(i*7)%len(pairs)], grossUSD: g,
			sizeUSD: 180 + g*61, refused: p.refused, sent: p.sent, won: p.won, maxBlock: 26312470 - uint64(i),
			unverified: (i*7)%len(pairs) == 5, profit: new(uint256.Int), in: new(uint256.Int)}
		r.gasUSD = 350000 * 124e6 * 1694 / 1e18
		r.bidUSD, r.netUSD = msNet(g, r.gasUSD, 0.9)
		if p.sent {
			r.txHash = fmt.Sprintf("0x%064x", 0x9e3779b97f4a7c15*uint64(i+3))
			r.bidWei = ethToWei(r.bidUSD / 1694)
		}
		if p.ahead > 0 {
			r.maxBlock = dr.head.Number + uint64(p.ahead)
		}
		if p.err {
			r.sendErr = "timeout"
		}
		if p.landed {
			r.landed, r.backrun, r.backTo = true, true, "0x1f2f10d1c40777ae1da742455c65828ff36df387"
		}
		if p.won {
			r.landBlock = r.maxBlock - 1
		}
		dr.recent = append([]*msRow{r}, dr.recent...) // oldest first, like onHint
		dr.wouldNetUSD += r.netUSD
	}
	return dr, l
}
