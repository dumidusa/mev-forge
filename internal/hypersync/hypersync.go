// Package hypersync reads logs from Envio HyperSync (no block-range limits).
//
// Same query format as tools/liq_survey_multi.py and tools/base_morpho_*.py:
//
//	POST https://<chainid>.hypersync.xyz/query   Authorization: Bearer <ENVIO_API_TOKEN>
//	{"from_block": a, "to_block": b+1, "logs": [{"address": [...], "topics": [[...], ...]}],
//	 "field_selection": {"log": [...]}}
//	-> {"data": [{"logs": [...]}], "next_block": n, "archive_height": h}
//
// One response covers as many blocks as the server likes; we follow
// next_block until the range is done.
package hypersync

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/dumidu/mev-sim/internal/eth"
)

// URL for a chain id, e.g. 8453 -> https://8453.hypersync.xyz/query
func URL(chainID uint64) string { return fmt.Sprintf("https://%d.hypersync.xyz/query", chainID) }

type Client struct {
	URL, Token string
	HTTP       *http.Client
	MaxRetries int
	Logf       func(format string, a ...any)
	Progress   func(page []eth.Log, next, to uint64) // after each page (optional): its logs, next block
	Requests   int
	Throttled  int // http 429 answers
	// ScannedTo: the last block the newest GetLogs / GetLogsFields really covered. Below the filter's ToBlock
	// when HyperSync is behind the chain: discovery tolerates that (it rescans), a caller that needs EVERY log
	// (restart from the position cache) must check it.
	ScannedTo uint64

	// Pacing: the token is rate-limited, so instead of hammering and
	// backing off, keep a gap between requests. It doubles on each 429 and
	// shrinks by 1/10 on each success (AIMD), so it settles just
	// below the allowed rate.
	MaxGap time.Duration
	gap    time.Duration
	last   time.Time
}

func New(url, token string) *Client {
	return &Client{URL: url, Token: token, HTTP: &http.Client{Timeout: 3 * time.Minute}, MaxRetries: 8,
		MaxGap: 30 * time.Second, Logf: func(string, ...any) {}}
}

// Gap is the current pause between requests.
func (c *Client) Gap() time.Duration { return c.gap }

func (c *Client) slower(retryAfter time.Duration) {
	c.gap = min(max(2*c.gap, time.Second, retryAfter), max(c.MaxGap, retryAfter))
}

func (c *Client) faster() {
	if c.gap = c.gap * 9 / 10; c.gap < 100*time.Millisecond {
		c.gap = 0
	}
}

var logFields = []string{"block_number", "block_hash", "transaction_hash", "transaction_index", "log_index",
	"address", "topic0", "topic1", "topic2", "topic3", "data"}

type query struct {
	FromBlock      uint64              `json:"from_block"`
	ToBlock        uint64              `json:"to_block"` // exclusive
	Logs           []logSel            `json:"logs"`
	FieldSelection map[string][]string `json:"field_selection"`
}

type logSel struct {
	Address []string   `json:"address,omitempty"`
	Topics  [][]string `json:"topics,omitempty"`
}

type rawLog struct {
	BlockNumber json.RawMessage `json:"block_number"`
	BlockHash   string          `json:"block_hash"`
	TxHash      string          `json:"transaction_hash"`
	TxIndex     json.RawMessage `json:"transaction_index"`
	LogIndex    json.RawMessage `json:"log_index"`
	Address     string          `json:"address"`
	Topic0      *string         `json:"topic0"`
	Topic1      *string         `json:"topic1"`
	Topic2      *string         `json:"topic2"`
	Topic3      *string         `json:"topic3"`
	Data        string          `json:"data"`
}

type batch struct {
	Logs []rawLog `json:"logs"`
}

type response struct {
	Data          json.RawMessage `json:"data"` // a list of batches or a single batch
	NextBlock     *uint64         `json:"next_block"`
	ArchiveHeight *uint64         `json:"archive_height"`
}

// GetLogs returns every log matching f in [f.FromBlock, f.ToBlock], in order.
func (c *Client) GetLogs(ctx context.Context, f eth.LogFilter) ([]eth.Log, error) {
	return c.GetLogsFields(ctx, f, logFields)
}

// GetLogsFields is GetLogs with a chosen field selection (e.g. only
// block_number + topics), which makes big history scans much smaller.
func (c *Client) GetLogsFields(ctx context.Context, f eth.LogFilter, fields []string) ([]eth.Log, error) {
	sel := logSel{Address: f.Addresses}
	for _, t := range f.Topics {
		if t == nil {
			t = []string{} // any value
		}
		sel.Topics = append(sel.Topics, t)
	}
	var out []eth.Log
	c.ScannedTo = 0
	if f.FromBlock > 0 {
		c.ScannedTo = f.FromBlock - 1
	}
	for frm := f.FromBlock; frm <= f.ToBlock; {
		q := query{FromBlock: frm, ToBlock: f.ToBlock + 1, Logs: []logSel{sel},
			FieldSelection: map[string][]string{"log": fields}}
		res, err := c.post(ctx, q)
		if err != nil {
			return nil, err
		}
		batches, err := decodeBatches(res.Data)
		if err != nil {
			return nil, err
		}
		n0 := len(out)
		for _, b := range batches {
			for _, r := range b.Logs {
				l, err := r.toLog()
				if err != nil {
					return nil, err
				}
				if l.BlockNumber >= f.FromBlock && l.BlockNumber <= f.ToBlock {
					out = append(out, l)
				}
			}
		}
		page := out[n0:]
		if res.NextBlock == nil || *res.NextBlock <= frm {
			// HyperSync usually trails the chain head by a few blocks: the
			// newest blocks are simply missing from the log history.
			if res.ArchiveHeight != nil && *res.ArchiveHeight < f.ToBlock {
				c.Logf("      note: hypersync is at block %d, %d blocks behind the node; newest logs not included",
					*res.ArchiveHeight, f.ToBlock-*res.ArchiveHeight)
			}
			if c.Progress != nil {
				c.Progress(page, f.ToBlock+1, f.ToBlock)
			}
			break
		}
		frm = *res.NextBlock
		c.ScannedTo = min(frm-1, f.ToBlock)
		if c.Progress != nil {
			c.Progress(page, frm, f.ToBlock)
		}
	}
	return out, nil
}

func decodeBatches(raw json.RawMessage) ([]batch, error) {
	s := bytes.TrimSpace(raw)
	if len(s) == 0 || string(s) == "null" {
		return nil, nil
	}
	if s[0] == '[' {
		var bs []batch
		err := json.Unmarshal(s, &bs)
		return bs, err
	}
	var b batch
	err := json.Unmarshal(s, &b)
	return []batch{b}, err
}

// numbers come back as JSON ints or "0x.." strings depending on the server version
func num(raw json.RawMessage) (uint64, error) {
	s := strings.Trim(string(raw), `" `)
	if s == "" || s == "null" {
		return 0, nil
	}
	if strings.HasPrefix(s, "0x") {
		return strconv.ParseUint(s[2:], 16, 64)
	}
	return strconv.ParseUint(s, 10, 64)
}

func (r rawLog) toLog() (eth.Log, error) {
	var l eth.Log
	var err error
	if l.BlockNumber, err = num(r.BlockNumber); err != nil {
		return l, fmt.Errorf("hypersync block_number: %w", err)
	}
	if l.TxIndex, err = num(r.TxIndex); err != nil {
		return l, fmt.Errorf("hypersync transaction_index: %w", err)
	}
	if l.LogIndex, err = num(r.LogIndex); err != nil {
		return l, fmt.Errorf("hypersync log_index: %w", err)
	}
	l.Address, l.TxHash, l.BlockHash = strings.ToLower(r.Address), strings.ToLower(r.TxHash), strings.ToLower(r.BlockHash)
	for _, t := range []*string{r.Topic0, r.Topic1, r.Topic2, r.Topic3} {
		if t == nil || *t == "" {
			break
		}
		l.Topics = append(l.Topics, strings.ToLower(*t))
	}
	d := r.Data
	if d == "" {
		d = "0x"
	}
	if l.Data, err = eth.ParseBytes(d); err != nil {
		return l, fmt.Errorf("hypersync data: %w", err)
	}
	return l, nil
}

var errFatal = errors.New("hypersync")

func (c *Client) post(ctx context.Context, q query) (*response, error) {
	body, _ := json.Marshal(q)
	var last error
	for attempt := 0; attempt <= c.MaxRetries; attempt++ {
		wait := time.Until(c.last.Add(c.gap)) // pacing
		if attempt > 0 && last != nil && !errors.Is(last, errThrottled) {
			wait = max(wait, time.Duration(1<<min(attempt, 6))*time.Second) // network / 5xx: backoff
		}
		if attempt > 0 && (!errors.Is(last, errThrottled) || attempt >= 6) { // 429s are normal: shown in progress
			c.Logf("      hypersync retry %d/%d in %s: %v", attempt, c.MaxRetries, wait.Round(100*time.Millisecond), last)
		}
		if wait > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(wait):
			}
		}
		req, _ := http.NewRequestWithContext(ctx, "POST", c.URL, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if c.Token != "" {
			req.Header.Set("Authorization", "Bearer "+c.Token)
		}
		c.Requests++
		c.last = time.Now()
		resp, err := c.HTTP.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			last = err
			continue
		}
		raw, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		switch {
		case err != nil:
			last = err
			continue
		case resp.StatusCode == 401 || resp.StatusCode == 403:
			return nil, fmt.Errorf("%w: auth failed (http %d): check ENVIO_API_TOKEN", errFatal, resp.StatusCode)
		case resp.StatusCode == 429:
			c.Throttled++
			var ra time.Duration
			if s, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && s > 0 {
				ra = min(time.Duration(s)*time.Second, 2*time.Minute)
			}
			c.slower(ra)
			last = fmt.Errorf("%w (now 1 request per %s): %.200s", errThrottled, c.gap, raw)
			continue
		case resp.StatusCode >= 500:
			last = fmt.Errorf("http %d: %.200s", resp.StatusCode, raw)
			continue
		case resp.StatusCode != 200:
			return nil, fmt.Errorf("%w: http %d: %.300s", errFatal, resp.StatusCode, raw)
		}
		var r response
		if err := json.Unmarshal(raw, &r); err != nil {
			return nil, fmt.Errorf("%w: decode: %v", errFatal, err)
		}
		c.faster()
		return &r, nil
	}
	return nil, fmt.Errorf("%w: gave up after %d retries: %v", errFatal, c.MaxRetries, last)
}

var errThrottled = errors.New("http 429")

// Chain uses HyperSync for logs and the wrapped node for everything else
// (eth_call, eth_blockNumber, receipts).
type Chain struct {
	eth.Chain
	HS *Client
}

func (c *Chain) GetLogs(ctx context.Context, f eth.LogFilter) ([]eth.Log, error) {
	return c.HS.GetLogs(ctx, f)
}

// Call passes raw JSON-RPC through to the node when it supports it.
func (c *Chain) Call(ctx context.Context, method string, params []any, out any) error {
	if rc, ok := c.Chain.(interface {
		Call(context.Context, string, []any, any) error
	}); ok {
		return rc.Call(ctx, method, params, out)
	}
	return fmt.Errorf("raw calls not supported")
}
