package eth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"math/rand"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// RPCError is a JSON-RPC error returned by the node.
type RPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *RPCError) Error() string { return fmt.Sprintf("rpc error %d: %s", e.Code, e.Message) }

// IsThrottle reports whether err is a provider rate-limit / capacity error.
func IsThrottle(err error) bool {
	var re *RPCError
	if !errors.As(err, &re) {
		return false
	}
	if re.Code == 429 {
		return true
	}
	m := strings.ToLower(re.Message)
	// "request limit reached" = mainnet.base.org (-32011, OBSERVED 2026-11-08)
	for _, k := range []string{"compute units", "rate limit", "too many requests", "capacity", "throughput", "request limit reached"} {
		if strings.Contains(m, k) {
			return true
		}
	}
	return false
}

// IsNodeLag reports a node-side failure that another endpoint may not have (X14): the node has not synced the
// block yet, pruned its state, or failed internally. A revert, bad params or a log-range limit are NOT: they
// would fail the same way anywhere.
func IsNodeLag(err error) bool {
	var re *RPCError
	if !errors.As(err, &re) || IsThrottle(err) {
		return false
	}
	m := strings.ToLower(re.Message)
	for _, k := range []string{"revert", "invalid", "insufficient", "nonce", "already known", "underpriced", "gas"} {
		if strings.Contains(m, k) {
			return false
		}
	}
	if re.Code == -32603 { // JSON-RPC internal error
		return true
	}
	// 2026-11-16: keyless / pruned endpoints (publicnode: "keyless requests are served for the most recent 100
	// blocks only ... use an API key for older blocks") cannot answer an older block: another endpoint can
	for _, k := range []string{"header not found", "unknown block", "block not found", "missing trie node",
		"not available", "unavailable", "timeout", "timed out", "syncing", "internal error",
		"most recent", "older blocks", "older than", "pruned", "archive"} {
		if strings.Contains(m, k) {
			return true
		}
	}
	return false
}

// IsLogLimit reports whether err is a provider "range/result too large" error.
// Providers word this differently; we match the common forms. Throttling is
// never a log limit (splitting the range would not help).
func IsLogLimit(err error) bool {
	var re *RPCError
	if !errors.As(err, &re) || IsThrottle(err) {
		return false
	}
	m := strings.ToLower(re.Message)
	for _, k := range []string{"range", "too many", "limit", "exceed", "10000", "response size", "query returned more than"} {
		if strings.Contains(m, k) {
			return true
		}
	}
	return re.Code == -32005
}

type Client struct {
	URL string
	// Fallback (W5.5): other endpoints of the same chain. A call that is throttled or fails on one URL
	// moves to the next one at once (no shared pause); only when all are refused does the normal wait
	// logic apply. Each call starts at URL again (the primary stays the primary).
	Fallback []string
	// Pool (2026-11-13): more endpoints of the same chain that SHARE the load with URL: each call starts at the
	// next one (round-robin over URL + Pool), then tries the others and Fallback. N free providers ≈ N x the
	// requests per second (one free provider at -rps 2 timed out 25 % of M1 decisions in a liquidation burst).
	Pool []string
	// PoolOverflow (2026-11-14): URL always first, the Pool (rotated) only for what URL refuses. Free pool plans
	// last much longer this way (round-robin used up a pool member's daily quota -> HTTP 402).
	PoolOverflow bool
	rr           atomic.Uint64
	bench        sync.Map // url -> time.Time: refused recently, tried after the others until then (2026-11-14)
	HTTP         *http.Client
	MaxRetries   int // transport / 5xx errors
	// MaxThrottleRetries: attempts after a 429 / capacity error. Waits grow
	// 1s, 2s, 4s ... capped at MaxThrottleWait, or follow Retry-After.
	MaxThrottleRetries int
	MaxThrottleWait    time.Duration
	BaseThrottleWait   time.Duration
	OnThrottle         func(method string, wait time.Duration)
	// HedgeAfter (X8): a read with no answer after this is also sent to Fallback[0]; 0 = off
	HedgeAfter time.Duration
	// Urgent (2026-11-14): this client's calls take the NEXT free slot of the shared -rps limiter, before the
	// waiting calls of clients that are not urgent (the bulk client: drift checks, NET quotes). For work with a
	// deadline (M1's quotes, the live loop). Same budget: not one request more per second.
	Urgent bool

	id      atomic.Uint64
	limiter *limiter
	pauseMu sync.Mutex
	pause   time.Time // all requests wait until this time (set on throttle)
	Stats   ClientStats
}

type ClientStats struct {
	Requests, Throttled, Retried atomic.Int64
	Fallbacks                    atomic.Int64 // calls moved to a fallback URL
	Hedged, HedgeWins            atomic.Int64 // X8: reads also sent to the fallback / won by it
	methods                      sync.Map     // method -> *atomic.Int64: HTTP requests sent (retries included)
}

// countMethod adds one sent request of this method (every attempt counts: a provider bills each one).
func (s *ClientStats) countMethod(method string) {
	v, ok := s.methods.Load(method)
	if !ok {
		v, _ = s.methods.LoadOrStore(method, new(atomic.Int64))
	}
	v.(*atomic.Int64).Add(1)
}

// Methods returns the requests sent per JSON-RPC method so far (2026-11-04: Alchemy's free 30M CU/month
// ran out in 3.5 days; this shows which calls burn the budget).
func (s *ClientStats) Methods() map[string]int64 {
	out := map[string]int64{}
	s.methods.Range(func(k, v any) bool {
		out[k.(string)] = v.(*atomic.Int64).Load()
		return true
	})
	return out
}

func NewClient(url string) *Client {
	return &Client{URL: url, HTTP: &http.Client{Timeout: 60 * time.Second}, MaxRetries: 5,
		MaxThrottleRetries: 20, MaxThrottleWait: 30 * time.Second, BaseThrottleWait: time.Second}
}

// SetRPS limits requests per second across all goroutines (0 = unlimited).
func (c *Client) SetRPS(rps float64) {
	if rps <= 0 {
		c.limiter = nil
		return
	}
	c.limiter = &limiter{interval: time.Duration(float64(time.Second) / rps)}
}

// limiter spaces requests evenly: at most one every interval. Callers that must wait stand in two lines, urgent
// and normal; each free slot goes to the first urgent caller, else to the first normal one.
// (Census 2026-11-14: one first-come line made M1's quotes wait behind every queued bulk call -> 1,462 quote
// timeouts.) A caller that gives up while it waits leaves the line: it takes no slot with it.
type limiter struct {
	mu       sync.Mutex
	next     time.Time // the earliest time the next request may go
	interval time.Duration
	hi, lo   []*turn // waiting callers, oldest first
	timer    bool    // a hand-out is scheduled
}

type turn struct {
	ch   chan struct{} // closed when the caller may go
	done bool
}

// wait blocks until this caller may send one request, or ctx ends (then no slot is used).
func (l *limiter) wait(ctx context.Context, urgent bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	l.mu.Lock()
	now := time.Now()
	if len(l.hi) == 0 && len(l.lo) == 0 && !now.Before(l.next) { // nobody waits and the slot is free: go now
		l.next = now.Add(l.interval)
		l.mu.Unlock()
		return nil
	}
	t := &turn{ch: make(chan struct{})}
	if urgent {
		l.hi = append(l.hi, t)
	} else {
		l.lo = append(l.lo, t)
	}
	l.schedule(now)
	l.mu.Unlock()
	select {
	case <-t.ch:
		return nil
	case <-ctx.Done():
		l.mu.Lock()
		defer l.mu.Unlock()
		if t.done { // the slot was handed over in this very moment: free it for the next caller
			l.next = time.Now()
			l.schedule(l.next)
			return ctx.Err()
		}
		l.hi, l.lo = drop(l.hi, t), drop(l.lo, t)
		return ctx.Err()
	}
}

func drop(q []*turn, t *turn) []*turn {
	for i, x := range q {
		if x == t {
			return append(q[:i], q[i+1:]...)
		}
	}
	return q
}

// schedule arms the hand-out for the next slot (call with l.mu held).
func (l *limiter) schedule(now time.Time) {
	if l.timer || len(l.hi)+len(l.lo) == 0 {
		return
	}
	l.timer = true
	time.AfterFunc(max(l.next.Sub(now), 0), l.handOut)
}

// handOut gives the slot that is free now to the first urgent caller, else the first normal one.
func (l *limiter) handOut() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.timer = false
	now := time.Now()
	if now.Before(l.next) { // an immediate caller took this slot meanwhile
		l.schedule(now)
		return
	}
	q := &l.hi
	if len(*q) == 0 {
		q = &l.lo
	}
	if len(*q) == 0 {
		return
	}
	t := (*q)[0]
	*q = (*q)[1:]
	t.done = true
	close(t.ch)
	l.next = now.Add(l.interval)
	l.schedule(now)
}

func sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (c *Client) waitTurn(ctx context.Context) error {
	c.pauseMu.Lock()
	p := time.Until(c.pause)
	c.pauseMu.Unlock()
	if err := sleep(ctx, p); err != nil {
		return err
	}
	if c.limiter != nil {
		return c.limiter.wait(ctx, c.Urgent)
	}
	return nil
}

// throttled pauses every worker, not only the one that was refused.
func (c *Client) throttled(method string, n int, retryAfter string) time.Duration {
	wait := c.BaseThrottleWait << n
	if s, err := strconv.Atoi(strings.TrimSpace(retryAfter)); err == nil && s >= 0 {
		wait = time.Duration(s) * time.Second
	}
	if wait > c.MaxThrottleWait || wait < 0 {
		wait = c.MaxThrottleWait
	}
	wait += time.Duration(rand.Int63n(int64(wait/4) + 1)) // jitter so workers don't stampede
	c.pauseMu.Lock()
	if until := time.Now().Add(wait); until.After(c.pause) {
		c.pause = until
	}
	c.pauseMu.Unlock()
	c.Stats.Throttled.Add(1)
	if c.OnThrottle != nil {
		c.OnThrottle(method, wait)
	}
	return wait
}

type request struct {
	JSONRPC string `json:"jsonrpc"`
	ID      uint64 `json:"id"`
	Method  string `json:"method"`
	Params  []any  `json:"params"`
}

type response struct {
	Result json.RawMessage `json:"result"`
	Error  *RPCError       `json:"error"`
}

// Call performs one JSON-RPC call.
//   - 429 / capacity errors: wait and retry (up to MaxThrottleRetries), pausing all workers
//   - transport errors and 5xx: retry with backoff (up to MaxRetries)
//   - other node errors (RPCError): returned at once, so the caller can react
//   - X8: with HedgeAfter > 0 and a Fallback, a READ that has no answer after HedgeAfter is sent to the
//     fallback too; the first good answer wins, the other is cancelled (never a send: see hedgeable)
func (c *Client) Call(ctx context.Context, method string, params []any, out any) error {
	body, _ := json.Marshal(request{"2.0", c.id.Add(1), method, params})
	urls := c.order()
	if c.HedgeAfter > 0 && len(urls) > 1 && hedgeable[method] {
		raw, err := c.hedged(ctx, method, body, urls)
		if err != nil {
			return err
		}
		return json.Unmarshal(raw, out)
	}
	return c.callURLs(ctx, method, body, urls, out)
}

// order: the endpoints for one call. Without a Pool: URL, then Fallback (the primary stays the primary). With a
// Pool: URL + Pool rotated by one per call (round-robin), then Fallback.
func (c *Client) order() []string {
	return c.benchLast(c.rawOrder())
}

// Bench times (2026-11-14): a 429 = busy right now; a 402 / 403 / non-JSON page = this endpoint's free quota is gone.
const (
	benchBusy = 2 * time.Second
	benchDry  = 30 * time.Minute
)

func (c *Client) benchURL(u string, d time.Duration) { c.bench.Store(u, time.Now().Add(d)) }

// Benched: pool endpoints benched right now (the dashboard shows the count, never the URLs).
func (c *Client) Benched() int {
	n := 0
	now := time.Now()
	c.bench.Range(func(_, v any) bool {
		if t, ok := v.(time.Time); ok && t.After(now) {
			n++
		}
		return true
	})
	return n
}

// benchLast keeps the order but moves endpoints that refused recently to the end: a burst skips a busy main RPC
// without a wasted round-trip per call, and a dry quota is not asked again for 30 min. They stay in the list
// (tried last), so a client never runs out of endpoints.
func (c *Client) benchLast(urls []string) []string {
	if len(urls) < 2 {
		return urls
	}
	now := time.Now()
	ok, later := make([]string, 0, len(urls)), []string(nil)
	for _, u := range urls {
		if t, b := c.bench.Load(u); b && now.Before(t.(time.Time)) {
			later = append(later, u)
			continue
		}
		ok = append(ok, u)
	}
	return append(ok, later...)
}

func (c *Client) rawOrder() []string {
	if len(c.Pool) == 0 {
		return append([]string{c.URL}, c.Fallback...)
	}
	if c.PoolOverflow {
		k := int(c.rr.Add(1)-1) % len(c.Pool)
		out := make([]string, 0, 1+len(c.Pool)+len(c.Fallback))
		out = append(append(append(out, c.URL), c.Pool[k:]...), c.Pool[:k]...)
		return append(out, c.Fallback...)
	}
	base := append([]string{c.URL}, c.Pool...)
	if c.Urgent { // 2026-11-18: urgent calls (M1 quotes) go to the fastest few endpoints, the bulk stays round-robin
		return append(fastestFirst(base, c.rr.Add(1)-1), c.Fallback...)
	}
	k := int(c.rr.Add(1)-1) % len(base)
	out := make([]string, 0, len(base)+len(c.Fallback))
	out = append(append(out, base[k:]...), base[:k]...)
	return append(out, c.Fallback...)
}

// hedgeable: reads only (sending twice is never hedged; a nonce read is a read).
var hedgeable = map[string]bool{"eth_call": true, "eth_getLogs": true, "eth_getBlockByHash": true,
	"eth_getBlockByNumber": true, "eth_blockNumber": true, "eth_getStorageAt": true, "eth_getBalance": true,
	"eth_getCode": true, "eth_getBlockReceipts": true, "eth_getTransactionReceipt": true, "eth_chainId": true}

func (c *Client) hedged(ctx context.Context, method string, body []byte, urls []string) (json.RawMessage, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type res struct {
		raw   json.RawMessage
		err   error
		hedge bool
	}
	ch := make(chan res, 2)
	run := func(us []string, hedge bool) {
		var r json.RawMessage
		err := c.callURLs(ctx, method, body, us, &r)
		ch <- res{r, err, hedge}
	}
	go run(urls, false)
	t := time.NewTimer(c.HedgeAfter)
	defer t.Stop()
	pending, started := 1, false
	var firstErr error
	for {
		select {
		case <-t.C:
			if !started {
				started = true
				pending++
				c.Stats.Hedged.Add(1)
				go run(urls[1:], true)
			}
		case r := <-ch:
			pending--
			if r.err == nil {
				if r.hedge {
					c.Stats.HedgeWins.Add(1)
				}
				return r.raw, nil
			}
			if firstErr == nil {
				firstErr = r.err
			}
			if !started || pending == 0 { // the primary path (with its own fallback) failed first, or both failed
				return nil, firstErr
			}
		}
	}
}

// hideURL drops the request URL from a net/http error. net/http answers `Post "<full URL>": <cause>`, and a
// provider URL holds the API key (Alchemy /v2/<key>, dRPC ?dkey=, Chainstack /<key>). These errors are printed
// to stdout, CSVs and alerts by many callers, so the key is removed HERE, once (AUDIT A8-1). The cause stays
// wrapped: errors.Is / errors.As on it still work.
func hideURL(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return fmt.Errorf("%s: %w", strings.ToLower(ue.Op), ue.Err)
	}
	return err
}

func (c *Client) callURLs(ctx context.Context, method string, body []byte, urls []string, out any) error {
	var lastErr error
	transport, throttles := 0, 0
	// busy / down (review 2026-11-14): an endpoint of THIS call was only throttled / unreachable. A dry endpoint
	// (402 / 403 / non-JSON) is benched = tried last, so without these a 429 on the main RPC ended the call on the dry
	// one's error instead of the short wait + retry the call gets when the dry endpoint is not in the list.
	busy, down := false, false
	u := 0                // index into urls for this call
	next := func() bool { // move this call to the next URL, if any is left
		if u+1 >= len(urls) {
			return false
		}
		u++
		c.Stats.Fallbacks.Add(1)
		return true
	}
	for {
		if err := c.waitTurn(ctx); err != nil {
			return err
		}
		c.Stats.Requests.Add(1)
		c.Stats.countMethod(method)
		countProvider(urls[u])
		req, _ := http.NewRequestWithContext(ctx, "POST", urls[u], bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		t0 := time.Now()
		resp, err := c.HTTP.Do(req)
		err = hideURL(err) // AUDIT A8-1: the URL holds the API key
		var raw []byte
		if err == nil {
			raw, err = io.ReadAll(resp.Body)
			resp.Body.Close()
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		retryTransport := func(e error) error {
			lastErr, down = e, true
			if next() {
				return nil
			}
			transport++
			if transport > c.MaxRetries {
				return fmt.Errorf("%s: retries exhausted: %w", method, lastErr)
			}
			c.Stats.Retried.Add(1)
			return sleep(ctx, time.Duration(200<<transport)*time.Millisecond)
		}
		retryThrottle := func(e error, retryAfter string) error {
			lastErr, busy = e, true
			if next() {
				return nil // another endpoint answers at once
			}
			if throttles >= c.MaxThrottleRetries {
				return fmt.Errorf("%s: still rate-limited after %d waits (lower --rps or --workers): %w", method, throttles, lastErr)
			}
			c.throttled(method, throttles, retryAfter)
			throttles++
			return nil // waitTurn sleeps until the shared pause ends
		}
		if err != nil {
			if e := retryTransport(err); e != nil {
				return e
			}
			continue
		}
		if resp.StatusCode == 429 {
			c.benchURL(urls[u], benchBusy)
			if e := retryThrottle(fmt.Errorf("%s: http 429", method), resp.Header.Get("Retry-After")); e != nil {
				return e
			}
			continue
		}
		if resp.StatusCode >= 500 {
			if e := retryTransport(fmt.Errorf("%s: http %d", method, resp.StatusCode)); e != nil {
				return e
			}
			continue
		}
		var r response
		if err := json.Unmarshal(raw, &r); err != nil || resp.StatusCode == 402 || resp.StatusCode == 403 {
			// 2026-11-14: a free provider out of quota answers 402 / 403 or a text page, not JSON-RPC: that endpoint
			// is out, not the call -> the next one at once (14 in-time races were lost failing here instead)
			if err == nil {
				err = fmt.Errorf("http %d", resp.StatusCode)
			}
			c.benchURL(urls[u], benchDry)
			lastErr = fmt.Errorf("%s: decode response: %w (http %d)", method, err, resp.StatusCode)
			if next() {
				continue
			}
			// the last endpoint is dry, but an earlier one was only busy or unreachable: wait as for that one and
			// go round again from the first endpoint (bounded by the same retry limits)
			switch {
			case busy:
				if throttles >= c.MaxThrottleRetries {
					return fmt.Errorf("%s: still rate-limited after %d waits, the other endpoints are out of quota: %w", method, throttles, lastErr)
				}
				c.throttled(method, throttles, "")
				throttles++
			case down:
				transport++
				if transport > c.MaxRetries {
					return fmt.Errorf("%s: retries exhausted, the other endpoints are out of quota: %w", method, lastErr)
				}
				c.Stats.Retried.Add(1)
				if err := sleep(ctx, time.Duration(200<<transport)*time.Millisecond); err != nil {
					return err
				}
			default:
				return lastErr
			}
			u = 0
			continue
		}
		if r.Error != nil {
			if IsThrottle(r.Error) {
				c.benchURL(urls[u], benchBusy)
				if e := retryThrottle(r.Error, ""); e != nil {
					return e
				}
				continue
			}
			if IsNodeLag(r.Error) && next() { // X14: a lagging / broken node -> the next endpoint at once
				lastErr = r.Error
				continue
			}
			return r.Error
		}
		recordLatency(urls[u], time.Since(t0)) // a real answer: counts for this endpoint's speed
		if string(r.Result) == "null" {
			return fmt.Errorf("%s: null result", method)
		}
		return json.Unmarshal(r.Result, out)
	}
}

// ---- wire formats ------------------------------------------------------

type rawLog struct {
	Address     string   `json:"address"`
	Topics      []string `json:"topics"`
	Data        string   `json:"data"`
	BlockNumber string   `json:"blockNumber"`
	BlockHash   string   `json:"blockHash"`
	TxHash      string   `json:"transactionHash"`
	TxIndex     string   `json:"transactionIndex"`
	LogIndex    string   `json:"logIndex"`
	Removed     bool     `json:"removed"`
	BlockTime   string   `json:"blockTimestamp"` // newer nodes (geth 1.16+, reth) send it; "" = not sent
}

// ParseLogJSON decodes one log object, e.g. a websocket "pendingLogs" message. A pending log
// may not carry every block field yet: missing numbers are read as 0, a missing hash as "".
func ParseLogJSON(b []byte) (Log, error) {
	var r rawLog
	if err := json.Unmarshal(b, &r); err != nil {
		return Log{}, err
	}
	for _, f := range []*string{&r.BlockNumber, &r.TxIndex, &r.LogIndex} {
		if *f == "" {
			*f = "0x0"
		}
	}
	return r.parse()
}

func (r rawLog) parse() (Log, error) {
	var l Log
	var err error
	l.Address = strings.ToLower(r.Address)
	for _, t := range r.Topics {
		l.Topics = append(l.Topics, strings.ToLower(t))
	}
	if l.Data, err = ParseBytes(r.Data); err != nil {
		return l, err
	}
	if l.BlockNumber, err = ParseQty(r.BlockNumber); err != nil {
		return l, err
	}
	if l.TxIndex, err = ParseQty(r.TxIndex); err != nil {
		return l, err
	}
	if l.LogIndex, err = ParseQty(r.LogIndex); err != nil {
		return l, err
	}
	if r.BlockTime != "" {
		if l.BlockTimestamp, err = ParseQty(r.BlockTime); err != nil {
			return l, err
		}
	}
	l.BlockHash, l.TxHash, l.Removed = strings.ToLower(r.BlockHash), strings.ToLower(r.TxHash), r.Removed
	return l, nil
}

type rawTx struct {
	Hash        string `json:"hash"`
	Index       string `json:"transactionIndex"`
	From        string `json:"from"`
	To          string `json:"to"`
	Nonce       string `json:"nonce"`
	Type        string `json:"type"`
	Value       string `json:"value"`
	Gas         string `json:"gas"`
	GasPrice    string `json:"gasPrice"`
	MaxFee      string `json:"maxFeePerGas"`
	MaxPriority string `json:"maxPriorityFeePerGas"`
	Input       string `json:"input"`
}

type rawBlock struct {
	Number     string  `json:"number"`
	Hash       string  `json:"hash"`
	ParentHash string  `json:"parentHash"`
	Timestamp  string  `json:"timestamp"`
	BaseFee    string  `json:"baseFeePerGas"`
	GasLimit   string  `json:"gasLimit"`
	GasUsed    string  `json:"gasUsed"`
	Miner      string  `json:"miner"`
	Txs        []rawTx `json:"transactions"`
}

type rawReceipt struct {
	TxHash            string   `json:"transactionHash"`
	TxIndex           string   `json:"transactionIndex"`
	Status            string   `json:"status"`
	GasUsed           string   `json:"gasUsed"`
	EffectiveGasPrice string   `json:"effectiveGasPrice"`
	From              string   `json:"from"`
	To                string   `json:"to"`
	Logs              []rawLog `json:"logs"`
}

// first error wins helper
type parser struct{ err error }

func (p *parser) qty(s string) uint64 {
	if p.err != nil || s == "" {
		return 0
	}
	v, err := ParseQty(s)
	p.err = err
	return v
}
func (p *parser) big(s string) *big.Int {
	if p.err != nil {
		return nil
	}
	v, err := ParseBig(s)
	p.err = err
	return v
}

// ---- Chain implementation ----------------------------------------------

func (c *Client) ChainID(ctx context.Context) (uint64, error) {
	var s string
	if err := c.Call(ctx, "eth_chainId", nil, &s); err != nil {
		return 0, err
	}
	return ParseQty(s)
}

func (c *Client) BlockNumber(ctx context.Context) (uint64, error) {
	var s string
	if err := c.Call(ctx, "eth_blockNumber", nil, &s); err != nil {
		return 0, err
	}
	return ParseQty(s)
}

func (c *Client) BlockByNumber(ctx context.Context, n uint64) (*Block, error) {
	var rb rawBlock
	if err := c.Call(ctx, "eth_getBlockByNumber", []any{Qty(n), true}, &rb); err != nil {
		return nil, err
	}
	p := &parser{}
	b := &Block{
		Number: p.qty(rb.Number), Hash: strings.ToLower(rb.Hash), ParentHash: strings.ToLower(rb.ParentHash),
		Timestamp: p.qty(rb.Timestamp), GasLimit: p.qty(rb.GasLimit), GasUsed: p.qty(rb.GasUsed),
		Miner: strings.ToLower(rb.Miner),
	}
	b.BaseFee = p.big(rb.BaseFee)
	for _, rt := range rb.Txs {
		tx := Tx{
			Hash: strings.ToLower(rt.Hash), Index: p.qty(rt.Index), From: strings.ToLower(rt.From),
			To: strings.ToLower(rt.To), Nonce: p.qty(rt.Nonce), Type: p.qty(rt.Type), GasLimit: p.qty(rt.Gas),
		}
		tx.Value = p.big(rt.Value)
		tx.GasPrice = p.big(rt.GasPrice)
		tx.MaxFee = p.big(rt.MaxFee)
		tx.MaxPriority = p.big(rt.MaxPriority)
		if len(rt.Input) >= 10 {
			tx.Selector = strings.ToLower(rt.Input[:10])
		}
		b.Txs = append(b.Txs, tx)
	}
	if p.err != nil {
		return nil, fmt.Errorf("block %d: %w", n, p.err)
	}
	if b.Number != n {
		return nil, fmt.Errorf("asked block %d, node returned %d", n, b.Number)
	}
	return b, nil
}

func (c *Client) BlockReceipts(ctx context.Context, n uint64) ([]Receipt, error) {
	var rr []rawReceipt
	if err := c.Call(ctx, "eth_getBlockReceipts", []any{Qty(n)}, &rr); err != nil {
		return nil, err
	}
	p := &parser{}
	out := make([]Receipt, 0, len(rr))
	for _, r := range rr {
		rc := Receipt{TxHash: strings.ToLower(r.TxHash), TxIndex: p.qty(r.TxIndex), Status: p.qty(r.Status), GasUsed: p.qty(r.GasUsed),
			From: strings.ToLower(r.From), To: strings.ToLower(r.To)}
		rc.EffectiveGasPrice = p.big(r.EffectiveGasPrice)
		for _, rl := range r.Logs {
			l, err := rl.parse()
			if err != nil && p.err == nil {
				p.err = err
			}
			rc.Logs = append(rc.Logs, l)
		}
		out = append(out, rc)
	}
	if p.err != nil {
		return nil, fmt.Errorf("receipts %d: %w", n, p.err)
	}
	return out, nil
}

func (c *Client) GetLogs(ctx context.Context, f LogFilter) ([]Log, error) {
	q := map[string]any{"fromBlock": Qty(f.FromBlock), "toBlock": Qty(f.ToBlock)}
	if len(f.Addresses) > 0 {
		q["address"] = f.Addresses
	}
	if len(f.Topics) > 0 {
		ts := make([]any, len(f.Topics))
		for i, t := range f.Topics {
			if len(t) == 0 {
				ts[i] = nil
			} else {
				ts[i] = t
			}
		}
		q["topics"] = ts
	}
	var rl []rawLog
	if err := c.Call(ctx, "eth_getLogs", []any{q}, &rl); err != nil {
		return nil, err
	}
	out := make([]Log, 0, len(rl))
	for _, r := range rl {
		l, err := r.parse()
		if err != nil {
			return nil, err
		}
		if l.Removed {
			return nil, fmt.Errorf("log %s#%d marked removed (reorg) - range not final", l.TxHash, l.LogIndex)
		}
		out = append(out, l)
	}
	return out, nil
}

func (c *Client) CallAt(ctx context.Context, to string, data []byte, block uint64) ([]byte, error) {
	var s string
	if err := c.Call(ctx, "eth_call", []any{map[string]any{"to": to, "data": Hex(data)}, Qty(block)}, &s); err != nil {
		return nil, err
	}
	return ParseBytes(s)
}

// LogsByBlockHash returns the logs of one block (EIP-234 blockHash filter),
// sorted by log index. Asking by hash, not number, can never mix two forks.
func (c *Client) LogsByBlockHash(ctx context.Context, hash string, addresses []string) ([]Log, error) {
	q := map[string]any{"blockHash": hash}
	if len(addresses) > 0 {
		q["address"] = addresses
	}
	var rl []rawLog
	if err := c.Call(ctx, "eth_getLogs", []any{q}, &rl); err != nil {
		return nil, err
	}
	out := make([]Log, 0, len(rl))
	for _, r := range rl {
		l, err := r.parse()
		if err != nil {
			return nil, err
		}
		if l.BlockHash != strings.ToLower(hash) {
			return nil, fmt.Errorf("log from block %s in answer for %s", l.BlockHash, hash)
		}
		out = append(out, l)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].LogIndex < out[j].LogIndex })
	return out, nil
}

// Sibling returns a second client for the same endpoints that SHARES this client's rate limiter (the -rps
// budget stays one: not a request more per second) but has its own throttle pause, retry settings and stats.
// For work with a deadline next to bulk work: a 429 on a bulk call pauses every user of that client for up to
// MaxThrottleWait (E5 2026-11-10: M1's quotes waited behind it until their deadline). Call it after SetRPS /
// Fallback are set; the caller sets the sibling's own retry fields.
func (c *Client) Sibling() *Client {
	s := NewClient(c.URL)
	s.HTTP, s.Fallback, s.Pool, s.PoolOverflow, s.limiter = c.HTTP, c.Fallback, c.Pool, c.PoolOverflow, c.limiter
	return s
}
