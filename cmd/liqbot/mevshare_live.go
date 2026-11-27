package main

// mevshare-dry -live (track #3 step 3): turns a WOULD SEND row into a real MEV-Share bundle. OFF by default; needs
// -live -confirm-live ethereum -contract 0x.. -bot-key FILE. Never sends to the public mempool: only mev_sendBundle.
//
//	WOULD SEND (cycle in WETH) ─► minProfit = gas × base fee × 1.125 × margin (the owner's WETH pays the bot's gas)
//	   ─► bid = bid-share × (profit − minProfit) wei, paid by the CONTRACT to block.coinbase (from the profit)
//	   ─► calldata backrun(WETH, in, minProfit, bid, maxBlock, route) ─► EIP-1559 tx (bot key, nonce read every block,
//	      tip 0, maxFee 2 × base) ─► {[hint hash, our tx], blocks N+1..N+1+ahead} ─► relay (async, 2 s timeout)
//	block ─► our tx hash in it? WON (gas, kept) · reverted? KILL (canRevert false: must never happen)
//
// Every send passes mevshare.Guard (size cap, bundles/day, gas/day, bot balance floor, kill file, error pause).
// A bundle that does not land costs nothing. Keys: the bot keystore + BOT_KEY_PW from the env; the Flashbots auth key
// is a fresh in-memory key per run (it only names us to the relay, holds nothing).

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math/big"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/chainconf"
	"github.com/dumidu/mev-sim/internal/dexquote"
	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/dumidu/mev-sim/internal/keccak"
	"github.com/dumidu/mev-sim/internal/mevshare"
	"github.com/dumidu/mev-sim/internal/modules/backrun"
	"github.com/dumidu/mev-sim/internal/monitor"
	"github.com/dumidu/mev-sim/internal/signer"
	"github.com/holiman/uint256"
)

type msLiveFlags struct {
	live, confirm, contract, botKey, pwEnv, relay, builders, hookEnv, killFile, liveRPC *string
	ahead, gasLimit, tipGwei                                                            *uint64
	margin, maxSizeUSD, maxGasEthDay, minBotEth                                         *float64
	maxBundlesDay, maxErrRun                                                            *int
}

func msLiveFlagSet(fs *flag.FlagSet) *msLiveFlags {
	return &msLiveFlags{
		live:          fs.String("live", "", "set to 'on' to SEND bundles (default: dry run, sends nothing)"),
		confirm:       fs.String("confirm-live", "", "must equal the config's chain name (ethereum) with -live on"),
		contract:      fs.String("contract", "", "-live: the deployed EthBackrun address"),
		botKey:        fs.String("bot-key", "", "-live: bot keystore file (outside the repo), password from -bot-key-pw-env"),
		pwEnv:         fs.String("bot-key-pw-env", "BOT_KEY_PW", "env variable with the keystore password"),
		relay:         fs.String("relay", "https://relay.flashbots.net", "MEV-Share bundle endpoint (flashbots mev-share-client-ts)"),
		builders:      fs.String("builders", "flashbots,beaverbuild.org,rsync,Titan", "privacy.builders (flashbots-docs example; Flashbots is always added)"),
		hookEnv:       fs.String("alert-webhook-env", "ALERT_WEBHOOK", "env variable with a Discord / Slack webhook (unset = terminal only)"),
		liveRPC:       fs.String("live-rpc", "", "RPC for the live gates + the bot's nonce / balance (default: -rpc)"),
		killFile:      fs.String("kill-file", "data/mevshare.KILL", "if this file exists, nothing is sent (touch it to stop at once)"),
		ahead:         fs.Uint64("blocks-ahead", 2, "bundle valid for blocks N+1 .. N+1+this (the contract's maxBlock too)"),
		gasLimit:      fs.Uint64("gas-limit", 600000, "tx gas limit (fork test: 308k-474k used incl. a 100-WETH 0.05 % V3 leg)"),
		tipGwei:       fs.Uint64("tip-gwei", 0, "priority fee (the bid is the coinbase transfer; 0 = none)"),
		margin:        fs.Float64("gas-margin", 1.3, "minProfit = gas estimate x base fee x 1.125 x this"),
		maxSizeUSD:    fs.Float64("cap-size-usd", 5000, "largest flash-loan input per bundle, USD"),
		maxGasEthDay:  fs.Float64("cap-gas-eth-day", 0.01, "gas the bot wallet may pay per UTC day, ETH (only landed txs pay)"),
		minBotEth:     fs.Float64("min-bot-eth", 0.002, "stop sending below this bot balance (a tx needs gas-limit x 2 x base fee to be valid: 600k x 2 x 1.5 gwei = 0.0018)"),
		maxBundlesDay: fs.Int("cap-bundles-day", 5000, "bundles per UTC day"),
		maxErrRun:     fs.Int("pause-after-errors", 10, "this many relay errors in a row -> pause 5 min"),
	}
}

type msSendResult struct {
	row    *msRow
	bundle string
	err    error
	took   time.Duration
}

type msLive struct {
	cl       *mevshare.Client
	bot      *signer.Signer
	botHex   string
	contract [20]byte
	weth     [20]byte
	guard    *mevshare.Guard
	rpc      *eth.Client
	notify   *monitor.Notifier
	builders []string
	ahead    uint64
	gasLimit uint64
	gasEst   uint64
	tipWei   *big.Int
	margin   float64
	bidBps   int64
	nonce    atomic.Uint64
	nonceOK  atomic.Bool
	results  chan msSendResult
	sims     chan msSimResult
	// post-landing mev_simBundle (diagnostics only; nothing sent depends on it)
	simOK, simRevert, simErr, simNoLand int
	simWhy                              map[string]int
	bundleLog                           *os.File          // bundles-<UTC day>.jsonl in the out dir
	sentTx                              map[string]*msRow // our tx hash -> row (main goroutine only)
	ctx                                 context.Context

	// counters (main goroutine only)
	sent, accepted, errs, won, revertedWins int
	refused                                 map[string]int
	keptWei, gasWei, bidWei                 *big.Int
	// dashboard (main goroutine only): today's money (UTC day) + the last win
	day        string
	keptDayWei *big.Int
	wonDay     int
	lastWin    *msWin
}

// msWin is one landed, successful backrun (OBSERVED on-chain).
type msWin struct {
	at      time.Time
	block   uint64
	tx      string
	pair    string
	keptWei *big.Int
}

// rollDay: a new UTC day resets today's money counters (main goroutine).
func (l *msLive) rollDay(now time.Time) {
	if d := now.UTC().Format("2006-01-02"); d != l.day {
		l.day, l.keptDayWei, l.wonDay = d, new(big.Int), 0
	}
}

func ethToWei(x float64) *big.Int {
	w, _ := new(big.Float).Mul(big.NewFloat(x), big.NewFloat(1e18)).Int(nil)
	return w
}

// newLive: every live gate. Any doubt -> an error and nothing starts.
func newLive(ctx context.Context, f *msLiveFlags, cfg *chainconf.Config, rpc *eth.Client, gasEst uint64, bidShare float64, outDir string) (*msLive, error) {
	if *f.live != "on" {
		if *f.live != "" {
			return nil, fmt.Errorf("-live must be 'on' or empty, got %q", *f.live)
		}
		return nil, nil
	}
	if *f.liveRPC != "" {
		rpc = eth.NewClient(*f.liveRPC)
		rpc.MaxRetries = 3
		rpc.SetRPS(4)
		rpc.MaxThrottleRetries, rpc.MaxThrottleWait = 4, 8*time.Second
	}
	if *f.confirm != cfg.Chain {
		return nil, fmt.Errorf("-live needs -confirm-live %s (the config's chain)", cfg.Chain)
	}
	if id, err := rpc.ChainID(ctx); err != nil || id != cfg.ChainID {
		return nil, fmt.Errorf("RPC chain id %d (%v) != config %d", id, err, cfg.ChainID)
	}
	if !strings.HasPrefix(*f.relay, "https://") {
		return nil, errors.New("-relay must be https")
	}
	ca, err := dexquote.ParseAddr(*f.contract)
	if err != nil {
		return nil, fmt.Errorf("-contract: %w", err)
	}
	wa, err := dexquote.ParseAddr(cfg.Addr("weth"))
	if err != nil {
		return nil, fmt.Errorf("config weth: %w", err)
	}
	repo, _ := os.Getwd()
	bot, err := signer.Load(*f.botKey, *f.pwEnv, repo, cfg.ChainID)
	if err != nil {
		return nil, err
	}
	auth, err := signer.NewRandom(cfg.ChainID)
	if err != nil {
		return nil, err
	}
	l := &msLive{cl: mevshare.NewClient(*f.relay, auth), bot: bot, contract: ca, weth: wa, rpc: rpc, ahead: *f.ahead,
		gasLimit: *f.gasLimit, gasEst: gasEst, tipWei: new(big.Int).SetUint64(*f.tipGwei * 1e9), margin: *f.margin,
		bidBps: int64(bidShare*10000 + 0.5), results: make(chan msSendResult, 256), sims: make(chan msSimResult, 64), simWhy: map[string]int{}, sentTx: map[string]*msRow{},
		refused: map[string]int{}, keptWei: new(big.Int), gasWei: new(big.Int), bidWei: new(big.Int), ctx: ctx}
	ba := bot.Address()
	l.botHex = "0x" + hex.EncodeToString(ba[:])
	for _, b := range strings.Split(*f.builders, ",") {
		if b = strings.TrimSpace(b); b != "" {
			l.builders = append(l.builders, b)
		}
	}
	if l.margin < 1 || l.gasEst == 0 || l.gasLimit < l.gasEst {
		return nil, fmt.Errorf("gas: margin %.2f must be >= 1, gas estimate %d <= gas limit %d", l.margin, l.gasEst, l.gasLimit)
	}
	// the contract must be OUR EthBackrun: code, BOT() = our key, WETH() = the config's WETH, OWNER() != BOT
	for _, c := range []struct {
		sig  string
		want [20]byte
		eq   bool
	}{{"BOT()", ba, true}, {"WETH()", wa, true}, {"OWNER()", ba, false}} {
		out, err := callLatest(ctx, rpc, ca.String(), sel4(c.sig))
		if err != nil || len(out) < 32 {
			return nil, fmt.Errorf("contract %s: %s failed (not an EthBackrun?): %v", ca, c.sig, err)
		}
		var got [20]byte
		copy(got[:], out[12:32])
		if (got == c.want) != c.eq {
			return nil, fmt.Errorf("contract %s: %s = 0x%x (want %s 0x%x)", ca, c.sig, got, map[bool]string{true: "=", false: "!="}[c.eq], c.want)
		}
	}
	l.guard = mevshare.NewGuard(mevshare.Limits{MaxSizeUSD: *f.maxSizeUSD, MaxBundlesDay: *f.maxBundlesDay,
		MaxGasWeiDay: ethToWei(*f.maxGasEthDay), MinBotWei: ethToWei(*f.minBotEth), MaxReverted: 0,
		MaxSendErrRun: *f.maxErrRun, ErrPause: 5 * time.Minute, KillFile: *f.killFile})
	l.notify = &monitor.Notifier{Webhook: os.Getenv(*f.hookEnv), Print: func(s string) { fmt.Println(s) }}
	if bf, err := os.OpenFile(fmt.Sprintf("%s/bundles-%s.jsonl", outDir, time.Now().UTC().Format("20060102")),
		os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644); err == nil {
		l.bundleLog = bf
	}
	l.refresh(ctx)
	return l, nil
}

// callLatest: eth_call at "latest" (eth.Client.CallAt takes a block NUMBER: 0 would be genesis).
func callLatest(ctx context.Context, rpc *eth.Client, to string, data []byte) ([]byte, error) {
	var s string
	if err := rpc.Call(ctx, "eth_call", []any{map[string]any{"to": to, "data": eth.Hex(data)}, "latest"}, &s); err != nil {
		return nil, err
	}
	return eth.ParseBytes(s)
}

// refresh: the bot's nonce + balance (once per block, in the background: never on the hint path).
func (l *msLive) refresh(ctx context.Context) {
	if l.rpc == nil {
		return // tests
	}
	go func() {
		c, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		var n, b string
		if err := l.rpc.Call(c, "eth_getTransactionCount", []any{l.botHex, "latest"}, &n); err == nil {
			if v, ok := new(big.Int).SetString(strings.TrimPrefix(n, "0x"), 16); ok {
				l.nonce.Store(v.Uint64())
				l.nonceOK.Store(true)
			}
		}
		if err := l.rpc.Call(c, "eth_getBalance", []any{l.botHex, "latest"}, &b); err == nil {
			if v, ok := new(big.Int).SetString(strings.TrimPrefix(b, "0x"), 16); ok {
				l.guard.SetBotBalance(v)
			}
		}
	}()
}

// msBidPlan: minProfit (wei) = gasEst x base x 1.125 x margin; bid = bps/10000 x (profit - minProfit). ok = false when
// the profit does not cover the gas. Pure: tested.
func msBidPlan(profit *big.Int, gasEst, baseFee uint64, margin float64, bidBps int64) (minProfit, bid *big.Int, ok bool) {
	gasWei := new(big.Int).Mul(new(big.Int).SetUint64(gasEst), new(big.Int).SetUint64(baseFee))
	gasWei.Mul(gasWei, big.NewInt(1125))
	gasWei.Div(gasWei, big.NewInt(1000)) // one block of base-fee rise
	m := new(big.Int).Mul(gasWei, big.NewInt(int64(margin*1000+0.5)))
	minProfit = m.Div(m, big.NewInt(1000))
	if profit.Cmp(minProfit) <= 0 {
		return minProfit, new(big.Int), false
	}
	bid = new(big.Int).Sub(profit, minProfit)
	bid.Mul(bid, big.NewInt(bidBps))
	bid.Div(bid, big.NewInt(10000))
	return minProfit, bid, true
}

// msRouteFor: the two hops of an opp (buy X with Y on Buy, sell X for Y on Sell). Pure: tested.
func msRouteFor(o *backrun.Opp, buyV2, sellV2 bool, x, y [20]byte) ([]byte, error) {
	b, err1 := dexquote.ParseAddr(o.Buy)
	s, err2 := dexquote.ParseAddr(o.Sell)
	if err1 != nil || err2 != nil {
		return nil, errors.New("bad pool address")
	}
	return mevshare.Route([]mevshare.Hop{{Pool: b, V2: buyV2, TokenOut: x}, {Pool: s, V2: sellV2, TokenOut: y}}), nil
}

// trySend (main goroutine): a WOULD SEND row -> a signed bundle, sent in the background. Returns the refusal or "".
func (l *msLive) trySend(dr *msDry, r *msRow) string {
	refuse := func(why string) string {
		l.refused[why]++
		r.refused = why
		return why
	}
	o := r.opp
	pa := dr.pairs[r.pairIdx]
	if o == nil || pa.y.a != dexquote.Addr(l.weth) {
		return refuse("not a WETH cycle (bid needs WETH)")
	}
	if r.unverified && !dr.liveUnverified {
		return refuse("unverified token")
	}
	// 2026-11-27 live: 65 sent, 0 won; the relay said "current block > max block" (book 12 blocks behind) and two
	// different hints gave the SAME tx -> the gap was in a stale book, not made by the hint. Both refused now:
	if r.lag > 0 {
		return refuse("book behind the chain")
	}
	if r.preProfit != nil && new(uint256.Int).Mul(r.preProfit, uint256.NewInt(2)).Cmp(o.Profit) >= 0 {
		return refuse("gap was there before the hint")
	}
	minProfit, bid, ok := msBidPlan(o.Profit.ToBig(), l.gasEst, dr.head.BaseFee, l.margin, l.bidBps)
	if !ok {
		return refuse("profit below gas")
	}
	if !l.nonceOK.Load() { // before Allow: a refusal must not use up the daily bundle cap
		return refuse("nonce unknown")
	}
	if why := l.guard.Check(r.sizeUSD); why != "" { // caps / kill / floor first (no count); Allow counts at the end
		return refuse(why)
	}
	x := pa.t1.a // the token we buy and sell back: the pair's other token
	if !pa.yIs0 {
		x = pa.t0.a
	}
	route, err := msRouteFor(o, dr.isV2(o.Buy), dr.isV2(o.Sell), x, l.weth)
	if err != nil {
		return refuse(err.Error())
	}
	first := dr.head.Number + 1 // = the chain tip + 1 (lag 0 checked above)
	maxBlock := first + l.ahead
	data := mevshare.Calldata(l.weth, o.In.ToBig(), minProfit, bid, maxBlock, route)
	maxFee := new(big.Int).Mul(new(big.Int).SetUint64(dr.head.BaseFee), big.NewInt(2))
	maxFee.Add(maxFee, l.tipWei)
	raw, txh, err := l.bot.Sign(l.ctx, signer.TxParams{Nonce: l.nonce.Load(), To: l.contract, Data: data, GasLimit: l.gasLimit,
		MaxFeePerGas: maxFee, MaxPriorityFee: l.tipWei})
	if err != nil {
		return refuse("sign: " + err.Error())
	}
	body, err := mevshare.Body(r.hash, raw, first, maxBlock, l.builders)
	if err != nil {
		return refuse(err.Error())
	}
	txHex := "0x" + hex.EncodeToString(txh[:])
	if l.sentTx[txHex] != nil {
		return refuse("same tx already sent") // another hint gave the identical backrun: it is not this hint's gap
	}
	if why := l.guard.Allow(r.sizeUSD); why != "" { // last: only real sends count toward the daily cap
		return refuse(why)
	}
	l.logBundle(r, raw, txHex, first, maxBlock, dr.tip.Load(), dr.head.Number)
	r.rawTx = raw
	r.sent, r.txHash, r.bidWei, r.minProfitWei, r.maxBlock = true, "0x"+hex.EncodeToString(txh[:]), bid, minProfit, maxBlock
	l.sentTx[r.txHash] = r
	l.sent++
	t0 := time.Now()
	go func() {
		c, cancel := context.WithTimeout(l.ctx, 3*time.Second)
		defer cancel()
		h, err := l.cl.Send(c, body)
		select {
		case l.results <- msSendResult{row: r, bundle: h, err: err, took: time.Since(t0)}:
		case <-l.ctx.Done():
		}
	}()
	return ""
}

// logBundle: one JSON line per sent bundle (raw tx included: it is what the relay saw) for later replay / simulation.
func (l *msLive) logBundle(r *msRow, raw []byte, txHash string, first, maxBlock, tip, head uint64) {
	if l.bundleLog == nil {
		return
	}
	pre := ""
	if r.preProfit != nil {
		pre = r.preProfit.Dec()
	}
	b, _ := json.Marshal(map[string]any{"t": time.Now().UTC().Format(time.RFC3339Nano), "hint": r.hash, "tx_hash": txHash,
		"tx_raw": "0x" + hex.EncodeToString(raw), "block": first, "max_block": maxBlock, "tip": tip, "head": head,
		"pair": r.pair, "buy": r.buy, "sell": r.sell, "in": r.in.Dec(), "profit": r.profit.Dec(), "pre_profit": pre,
		"bid": bigStr(r.bidWei), "min_profit": bigStr(r.minProfitWei)})
	_, _ = l.bundleLog.Write(append(b, '\n'))
}

type msSimResult struct {
	row *msRow
	res mevshare.SimResult
	err error
}

// afterFinish (main goroutine): a sent row is finished. User tx never landed -> nothing to simulate (counted);
// landed -> fetch its signed tx, then mev_simBundle [user tx, our tx] on the state before its block (background).
func (l *msLive) afterFinish(r *msRow) {
	if !r.landed || r.landTxHash == "" || len(r.rawTx) == 0 || l.rpc == nil {
		if !r.landed {
			l.simNoLand++
		}
		return
	}
	go func() {
		c, cancel := context.WithTimeout(l.ctx, 10*time.Second)
		defer cancel()
		out := msSimResult{row: r}
		var userHex string
		if err := l.rpc.Call(c, "eth_getRawTransactionByHash", []any{r.landTxHash}, &userHex); err != nil || len(userHex) < 4 {
			out.err = fmt.Errorf("user raw tx: %v", err)
		} else if user, err := hex.DecodeString(strings.TrimPrefix(userHex, "0x")); err != nil {
			out.err = err
		} else if body, err := mevshare.SimBody(user, r.rawTx, r.landBlock, r.landBlock, r.landBlock-1); err != nil {
			out.err = err
		} else {
			out.res, out.err = l.cl.Sim(c, body)
		}
		select {
		case l.sims <- out:
		case <-l.ctx.Done():
		}
	}()
}

// onSim (main goroutine): count + log. A revert reason tells why builders dropped the bundle.
func (l *msLive) onSim(sm msSimResult) {
	r := sm.row
	state, why := "ok", ""
	switch {
	case sm.err != nil:
		state, why = "error", sm.err.Error()
		l.simErr++
	case !sm.res.Success:
		state, why = "revert", sm.res.Error
		l.simRevert++
	default:
		l.simOK++
	}
	if why != "" {
		k := why
		if len(k) > 60 {
			k = k[:60]
		}
		l.simWhy[k]++
	}
	fmt.Printf("  SIM %s  hint %.12s tx %.14s user landed %d · profit %s wei · mevGasPrice %s · gas %d %s\n", state, r.hash, r.txHash,
		r.landBlock, bigStr(sm.res.Profit), bigStr(sm.res.MevGasPrice), sm.res.GasUsed, why)
	if l.bundleLog != nil {
		b, _ := json.Marshal(map[string]any{"t": time.Now().UTC().Format(time.RFC3339Nano), "sim": state, "tx_hash": r.txHash,
			"hint": r.hash, "user_tx": r.landTxHash, "land_block": r.landBlock, "max_block": r.maxBlock, "why": why,
			"profit": bigStr(sm.res.Profit), "mev_gas_price": bigStr(sm.res.MevGasPrice), "gas": sm.res.GasUsed})
		_, _ = l.bundleLog.Write(append(b, '\n'))
	}
}

// onResult (main goroutine): the relay's answer.
func (l *msLive) onResult(sr msSendResult) {
	l.guard.SendResult(sr.err)
	sr.row.bundleHash = sr.bundle
	if sr.err != nil {
		l.errs++
		sr.row.sendErr = sr.err.Error()
		l.notify.Alert("MEVSHARE_SEND_ERR", fmt.Sprintf("relay: %v", sr.err))
		return
	}
	l.accepted++
	fmt.Printf("  SENT  hint %.12s bundle %.14s tx %.14s bid %s wei minProfit %s wei (relay %v)\n", sr.row.hash, sr.bundle,
		sr.row.txHash, sr.row.bidWei, sr.row.minProfitWei, sr.took.Round(time.Millisecond))
}

// onBlock (main goroutine): our txs in this block? Then refresh nonce + balance.
func (l *msLive) onBlock(nh chain.Header, rs []eth.Receipt) {
	for _, rc := range rs {
		r := l.sentTx[strings.ToLower(rc.TxHash)]
		if r == nil {
			continue
		}
		delete(l.sentTx, r.txHash)
		gas := new(big.Int).SetUint64(rc.GasUsed)
		if rc.EffectiveGasPrice != nil {
			gas.Mul(gas, rc.EffectiveGasPrice)
		}
		l.gasWei.Add(l.gasWei, gas)
		r.won, r.wonGasWei = rc.Status == 1, gas
		if rc.Status != 1 {
			l.revertedWins++
			if why := l.guard.Landed(gas, true); why != "" {
				l.notify.Alert("MEVSHARE_KILLED", why)
			}
			continue
		}
		l.guard.Landed(gas, false)
		l.won++
		kept := new(big.Int).Sub(r.profit.ToBig(), r.bidWei) // predicted; replaced by the contract's own event below
		if profit, bid, ok := msBackrunEvent(rc, l.contract); ok {
			kept = new(big.Int).Sub(profit, bid)
			r.bidWei = bid
		}
		l.keptWei.Add(l.keptWei, kept)
		l.bidWei.Add(l.bidWei, r.bidWei)
		l.rollDay(time.Now())
		l.keptDayWei.Add(l.keptDayWei, kept)
		l.wonDay++
		l.lastWin = &msWin{at: time.Now(), block: nh.Number, tx: r.txHash, pair: r.pair, keptWei: new(big.Int).Set(kept)}
		l.notify.Alert("MEVSHARE_WON", fmt.Sprintf("block %d tx %s kept %s wei WETH, gas %s wei, bid %s wei", nh.Number, r.txHash,
			kept, gas, r.bidWei))
	}
	for h, r := range l.sentTx { // expired: their maxBlock has passed
		if nh.Number > r.maxBlock {
			delete(l.sentTx, h)
		}
	}
	l.refresh(l.ctx)
}

// topicBackrun = keccak256("Backrun(address,uint256,uint256,uint256)") (EthBackrun.sol event; test pins it)
var topicBackrun = func() string {
	h := keccak.Sum256([]byte("Backrun(address,uint256,uint256,uint256)"))
	return "0x" + hex.EncodeToString(h[:])
}()

// msBackrunEvent: profit and bid from our contract's Backrun(token indexed, amountIn, profit, bid) log in a receipt
// (OBSERVED on-chain numbers instead of our prediction). Pure: tested.
func msBackrunEvent(rc eth.Receipt, contract [20]byte) (profit, bid *big.Int, ok bool) {
	want := "0x" + hex.EncodeToString(contract[:])
	for _, lg := range rc.Logs {
		if lg.Address == want && len(lg.Topics) == 2 && strings.EqualFold(lg.Topics[0], topicBackrun) && len(lg.Data) == 96 {
			return new(big.Int).SetBytes(lg.Data[32:64]), new(big.Int).SetBytes(lg.Data[64:96]), true
		}
	}
	return nil, nil, false
}

func (l *msLive) report() string {
	sent, gasDay, killed := l.guard.Snapshot()
	s := fmt.Sprintf("LIVE: sent %d (today %d) · relay ok %d err %d · WON %d (reverted %d) · kept %s wei WETH · bids %s wei · gas %s wei (today %s)",
		l.sent, sent, l.accepted, l.errs, l.won, l.revertedWins, l.keptWei, l.bidWei, l.gasWei, gasDay)
	if killed != "" {
		s += " · ❌ KILLED: " + killed
	}
	s += fmt.Sprintf(" · SIM after landing: ok %d revert %d error %d · user never landed %d", l.simOK, l.simRevert, l.simErr, l.simNoLand)
	if len(l.simWhy) > 0 {
		s += fmt.Sprintf(" · sim why %v", l.simWhy)
	}
	if len(l.refused) > 0 {
		s += fmt.Sprintf(" · refused %v", l.refused)
	}
	return s
}
