package main

// mevshare-listen (2026-11-22, plan track #3 step 1): a READ-ONLY listener for the public Flashbots MEV-Share hint
// stream (SSE, https://mev-share.flashbots.net). It never sends anything. Per event it records which DEX swaps the
// hint reveals (pool + whether the amounts are visible), keeps every raw event in gzip JSONL files (one per UTC day,
// for offline backrun sizing later) and prints a running summary. Format OBSERVED on the A1 2026-11-22:
// data: {"hash":"0x…","logs":[{"address":"0x…","topics":["0x…"],"data":"0x…"}], …}

import (
	"bufio"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
)

// event topics (keccak256 of the signature, verified 2026-11-22 with go-ethereum crypto.Keccak256)
const (
	topicV2Swap      = "0xd78ad95fa46c994b6551d0da85fc275fe613ce37657fb8d5e3d130840159d822" // Swap(address,uint256,uint256,uint256,uint256,address)
	topicV3Swap      = "0xc42079f94a6350d7e6235f29174924f928cc2ac818eb64fed8004e115fbcca67" // Swap(address,address,int256,int256,uint160,uint128,int24)
	topicV4Swap      = "0x40e9cecb9f5f1f1c5b9c97dec2917b7ee92e57ba5563708daca94dd84ad7112f" // Swap(bytes32,address,int128,int128,uint160,uint128,int24,uint24)
	topicCurveSwap   = "0x8b3e96f2b889fa771c53c981b40daf005f63f637f1869f707052d15a3dd97140" // TokenExchange(address,int128,uint256,int128,uint256)
	topicBalancerSwp = "0x2170c741c41531aec20e7c107c24eecfdd15e69c9bb0a8dd37b1840b9e0b207b" // Swap(bytes32,address,address,uint256,uint256)
	topicTransfer    = "0xddf252ad1be2c89b69c2b068fc378daa952ba7f163c4a11628f55a4df523b3ef" // Transfer(address,address,uint256)
	nativePseudo     = "0xeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"                         // MEV-Share's pseudo-address for ETH moves
)

var swapKinds = map[string]string{topicV2Swap: "univ2", topicV3Swap: "univ3", topicV4Swap: "univ4",
	topicCurveSwap: "curve", topicBalancerSwp: "balancer"}

type msLog struct {
	Address string   `json:"address"`
	Topics  []string `json:"topics"`
	Data    string   `json:"data"`
}

type msEvent struct {
	Hash string  `json:"hash"`
	Logs []msLog `json:"logs"`
	Txs  []struct {
		To               string `json:"to"`
		FunctionSelector string `json:"functionSelector"`
		CallData         string `json:"callData"`
	} `json:"txs"`
	MevGasPrice string `json:"mevGasPrice"`
	GasUsed     string `json:"gasUsed"`
}

type swapHint struct {
	Kind    string
	Pool    string
	Visible bool // the swap's amounts are shared (non-empty, non-zero data): sizeable offline
}

// classify: the event's kind ("swap" / "transfer" / "other" / "empty") and the swaps it reveals. Pure: tested.
func classify(e msEvent) (string, []swapHint) {
	var sw []swapHint
	transfer := false
	for _, l := range e.Logs {
		if len(l.Topics) == 0 {
			continue
		}
		t := strings.ToLower(l.Topics[0])
		if k, ok := swapKinds[t]; ok {
			sw = append(sw, swapHint{Kind: k, Pool: strings.ToLower(l.Address), Visible: dataVisible(l.Data)})
			continue
		}
		if t == topicTransfer || strings.EqualFold(l.Address, nativePseudo) {
			transfer = true
		}
	}
	switch {
	case len(sw) > 0:
		return "swap", sw
	case transfer:
		return "transfer", nil
	case len(e.Logs) == 0 && len(e.Txs) == 0:
		return "empty", nil
	default:
		return "other", nil
	}
}

// dataVisible: "0x" or only zero bytes = hidden by the user's privacy settings.
func dataVisible(d string) bool {
	d = strings.TrimPrefix(d, "0x")
	return strings.Trim(d, "0") != ""
}

type msStats struct {
	mu      sync.Mutex
	start   time.Time
	events  int
	byKind  map[string]int
	swaps   map[string]int // by DEX kind
	visible map[string]int // swaps with visible amounts, by DEX kind
	pools   map[string]int
	txHints int // events that also share tx fields (to / selector / calldata)
}

func newMSStats() *msStats {
	return &msStats{start: time.Now(), byKind: map[string]int{}, swaps: map[string]int{}, visible: map[string]int{}, pools: map[string]int{}}
}

func (s *msStats) add(e msEvent) {
	kind, sw := classify(e)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events++
	s.byKind[kind]++
	if len(e.Txs) > 0 {
		s.txHints++
	}
	for _, h := range sw {
		s.swaps[h.Kind]++
		if h.Visible {
			s.visible[h.Kind]++
		}
		if len(s.pools) < 200_000 {
			s.pools[h.Kind+" "+h.Pool]++
		}
	}
}

func (s *msStats) report(w io.Writer) map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	h := time.Since(s.start).Hours()
	if h <= 0 {
		h = 1e-9
	}
	type kv struct {
		k string
		n int
	}
	var top []kv
	for k, n := range s.pools {
		top = append(top, kv{k, n})
	}
	sort.Slice(top, func(i, j int) bool { return top[i].n > top[j].n })
	if len(top) > 15 {
		top = top[:15]
	}
	fmt.Fprintf(w, "mevshare  %.1f h · events %d (%.0f/h, %.0f/day) · kinds %v · events with tx fields %d\n",
		h, s.events, float64(s.events)/h, float64(s.events)/h*24, s.byKind, s.txHints)
	fmt.Fprintf(w, "          swaps by DEX %v · with VISIBLE amounts %v · distinct pools %d\n", s.swaps, s.visible, len(s.pools))
	for _, t := range top {
		fmt.Fprintf(w, "          top pool %-60s %6d hints\n", t.k, t.n)
	}
	topOut := map[string]int{}
	for _, t := range top {
		topOut[t.k] = t.n
	}
	return map[string]any{"hours": h, "events": s.events, "per_day": float64(s.events) / h * 24, "kinds": s.byKind,
		"swaps": s.swaps, "visible": s.visible, "distinct_pools": len(s.pools), "tx_hints": s.txHints, "top_pools": topOut}
}

// rawLog: every raw event as one JSON line, gzip, one file per UTC day; stops writing past maxBytes (disk safety).
type rawLog struct {
	dir      string
	day      string
	f        *os.File
	gz       *gzip.Writer
	cw       *countWriter
	written  int64 // COMPRESSED bytes on disk (2026-11-26 fix: counting the uncompressed input hit a 1 GB cap after
	maxBytes int64 // a few hours of a 24 h dry run, silently: 187 of 220 rechecked rows had no raw hint)
	full     bool
}

// countWriter counts the bytes that reach the file (after gzip).
type countWriter struct {
	w io.Writer
	n int64
}

func (c *countWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

func (r *rawLog) write(line []byte) error {
	if r.written > r.maxBytes {
		if !r.full {
			r.full = true
			fmt.Printf("raw hints: disk cap %.1f GB reached: no more raw lines are saved (CSV + reports go on)\n", float64(r.maxBytes)/1e9)
		}
		return nil
	}
	day := time.Now().UTC().Format("20060102")
	if day != r.day {
		r.close()
		f, err := os.OpenFile(filepath.Join(r.dir, "raw-"+day+".jsonl.gz"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			return err
		}
		if st, err := f.Stat(); err == nil {
			r.written += st.Size() // a restart appends to today's file: its bytes count too
		}
		r.cw = &countWriter{w: f}
		r.f, r.gz, r.day = f, gzip.NewWriter(r.cw), day
	}
	before := r.cw.n
	_, err := r.gz.Write(append(line, '\n'))
	r.written += r.cw.n - before
	return err
}

// stampLine: the payload with our receive time first ({"_t":<unix ms>, …}): the study needs it to find which block
// the hinted swap landed in (the hint hash is NOT the landed tx hash: checked 2026-11-22, receipt null). Pure: tested.
func stampLine(p []byte, now time.Time) []byte {
	if len(p) < 2 || p[0] != '{' {
		return p
	}
	head := fmt.Sprintf(`{"_t":%d`, now.UnixMilli())
	if strings.TrimSpace(string(p[1:])) == "}" {
		return []byte(head + "}")
	}
	return append([]byte(head+","), p[1:]...)
}

func (r *rawLog) close() {
	if r.gz != nil {
		_ = r.gz.Close()
		_ = r.f.Close()
		r.gz, r.f = nil, nil
	}
}

// readSSE: every "data:" payload of an SSE stream (pings and comments skipped); returns when the stream ends or
// nothing (not even the ~15 s keepalive) arrived for idle.
func readSSE(ctx context.Context, body io.Reader, idle time.Duration, onData func([]byte)) error {
	lines := make(chan string, 1024)
	errc := make(chan error, 1)
	go func() {
		sc := bufio.NewScanner(body)
		sc.Buffer(make([]byte, 64*1024), 8*1024*1024) // a hint can be large (many logs)
		for sc.Scan() {
			lines <- sc.Text()
		}
		errc <- sc.Err()
		close(lines)
	}()
	t := time.NewTimer(idle)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
			return errors.New("stream idle")
		case l, ok := <-lines:
			if !ok {
				if err := <-errc; err != nil {
					return err
				}
				return io.EOF
			}
			if !t.Stop() {
				select {
				case <-t.C:
				default:
				}
			}
			t.Reset(idle)
			if strings.HasPrefix(l, "data:") {
				if p := strings.TrimSpace(strings.TrimPrefix(l, "data:")); p != "" {
					onData([]byte(p))
				}
			}
		}
	}
}

func cmdMevShareListen(args []string) int {
	fs := flag.NewFlagSet("mevshare-listen", flag.ExitOnError)
	url := fs.String("url", "https://mev-share.flashbots.net", "MEV-Share SSE hint stream (public, read-only)")
	dur := fs.Duration("duration", 48*time.Hour, "stop after this long")
	outDir := fs.String("out-dir", "results/mevshare", "raw events (gzip JSONL per day) + summary.json")
	every := fs.Duration("report-every", 10*time.Minute, "print and save a summary this often")
	maxGB := fs.Float64("max-gb", 2, "stop writing raw events past this size (disk safety)")
	_ = fs.Parse(args)
	if err := os.MkdirAll(*outDir, 0o755); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), *dur)
	defer cancel()
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	go func() { <-sig; cancel() }()

	st := newMSStats()
	raw := &rawLog{dir: *outDir, maxBytes: int64(*maxGB * 1e9)}
	defer raw.close()
	save := func() {
		sum := st.report(os.Stdout)
		if b, err := json.MarshalIndent(sum, "", " "); err == nil {
			_ = os.WriteFile(filepath.Join(*outDir, "summary.json"), b, 0o644)
		}
	}
	go func() {
		t := time.NewTicker(*every)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				save()
			}
		}
	}()
	fmt.Printf("mevshare  READ-ONLY listener on %s for %s · raw events -> %s (gzip JSONL per UTC day) · sends nothing\n", *url, *dur, *outDir)
	bad := 0
	msStream(ctx, *url, func(p []byte) {
		var e msEvent
		if json.Unmarshal(p, &e) != nil {
			bad++
			return
		}
		st.add(e)
		_ = raw.write(stampLine(p, time.Now()))
	})
	save()
	if bad > 0 {
		fmt.Printf("mevshare  %d payloads were not valid JSON (skipped)\n", bad)
	}
	return 0
}

// msStream follows the SSE stream until ctx ends: every data payload to onData (same goroutine); reconnects with
// a backoff of 1 s doubling to 32 s after a drop, an HTTP error or 90 s of silence (not even a keepalive).
func msStream(ctx context.Context, url string, onData func([]byte)) {
	wait := time.Second
	client := &http.Client{} // no overall timeout: a stream stays open; idle is watched by readSSE
	for ctx.Err() == nil {
		req, _ := http.NewRequestWithContext(ctx, "GET", url, nil)
		req.Header.Set("Accept", "text/event-stream")
		resp, err := client.Do(req)
		if err == nil && resp.StatusCode != 200 {
			err = fmt.Errorf("http %d", resp.StatusCode)
			resp.Body.Close()
		}
		if err == nil {
			wait = time.Second
			err = readSSE(ctx, resp.Body, 90*time.Second, onData)
			resp.Body.Close()
		}
		if ctx.Err() != nil {
			break
		}
		fmt.Printf("mevshare  stream: %v (reconnect in %s)\n", err, wait)
		select {
		case <-ctx.Done():
		case <-time.After(wait):
		}
		if wait < 30*time.Second {
			wait *= 2
		}
	}
}
