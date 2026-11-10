// Package rpctape records JSON-RPC answers on disk and replays them (B1 backtest harness).
//
//	first run   request -> tape? no -> the real RPC -> answer stored -> caller
//	later runs  request -> tape? yes -> caller          (no network: Offline = a miss is an error)
//
// It is an http.RoundTripper, so the REAL eth.Client (retries, parsing, stats) runs unchanged on top of it:
// put it in Client.HTTP.Transport. Read-only by construction: only read methods are ever stored or served,
// anything else (eth_sendRawTransaction ...) is refused before it can reach the network.
//
// Two things make a replay hit the tape even when the program asks in a different ORDER than the recording run
// (Go map iteration, goroutines):
//
//   - a Multicall3 aggregate3 eth_call is stored PER SUB-CALL (target + calldata + block), and the answer is
//     rebuilt from those: the same reads batched differently still hit
//   - eth_getLogs address lists are sorted, hex is lower-cased
//
// Only good answers are stored (no error, not null). A request with the tag "latest" is stored too (pool
// factories and other facts that do not change); Stats.Latest counts them so a report can say so.
package rpctape

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
)

// readOnly: the methods a tape may see. Everything else is refused (a backtest never sends).
var readOnly = map[string]bool{"eth_call": true, "eth_getLogs": true, "eth_getBlockByHash": true, "eth_getBlockByNumber": true,
	"eth_blockNumber": true, "eth_getStorageAt": true, "eth_getBalance": true, "eth_getCode": true, "eth_getBlockReceipts": true,
	"eth_getTransactionReceipt": true, "eth_getTransactionByHash": true, "eth_chainId": true, "eth_getTransactionCount": true, "eth_createAccessList": true}

var selAggregate3 = []byte{0x82, 0xad, 0x56, 0xcb}

// Stats are counters of one run (atomic: read them any time).
type Stats struct {
	Requests atomic.Int64 // every request seen
	Hits     atomic.Int64 // answered from the tape
	Fetched  atomic.Int64 // sent to the real RPC (and stored when the answer was good)
	Missing  atomic.Int64 // Offline and not on the tape: the caller got an error
	Refused  atomic.Int64 // not a read method: never sent
	Latest   atomic.Int64 // requests with the "latest" tag (served or fetched)
	InFlight atomic.Int64 // requests inside RoundTrip right now
}

// Tape is the recording. Safe for concurrent use.
type Tape struct {
	Next      http.RoundTripper // the real transport (nil = http.DefaultTransport)
	Offline   bool              // never touch the network
	Multicall string            // Multicall3 address (lower or mixed case); "" = no per-sub-call storage
	Stats     Stats

	mu      sync.Mutex
	mem     map[string]json.RawMessage
	f       *os.File
	w       *bufio.Writer
	missing map[string]int // Offline misses by method (for the report)
}

type line struct {
	K string          `json:"k"`
	V json.RawMessage `json:"v"`
}

// Open loads dir/tape.jsonl (created when missing) and appends new answers to it.
func Open(dir string) (*Tape, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "tape.jsonl")
	t := &Tape{mem: map[string]json.RawMessage{}, missing: map[string]int{}}
	if f, err := os.Open(path); err == nil {
		r := bufio.NewReaderSize(f, 1<<20)
		for n := 1; ; n++ {
			b, err := r.ReadBytes('\n')
			if len(bytes.TrimSpace(b)) > 0 {
				var l line
				if e := json.Unmarshal(b, &l); e != nil {
					if err == io.EOF { // a cut last line (the run was killed while writing): drop it
						break
					}
					f.Close()
					return nil, fmt.Errorf("%s line %d: %w", path, n, e)
				}
				t.mem[l.K] = l.V
			}
			if err != nil {
				break
			}
		}
		f.Close()
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, err
	}
	t.f, t.w = f, bufio.NewWriterSize(f, 1<<20)
	return t, nil
}

// Len is the number of stored answers.
func (t *Tape) Len() int { t.mu.Lock(); defer t.mu.Unlock(); return len(t.mem) }

// MissingByMethod: Offline misses per method, e.g. "eth_call 3, eth_getLogs 1" ("" = none).
func (t *Tape) MissingByMethod() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	var ks []string
	for k, n := range t.missing {
		ks = append(ks, fmt.Sprintf("%s %d", k, n))
	}
	sort.Strings(ks)
	return strings.Join(ks, ", ")
}

// Flush writes buffered answers to disk.
func (t *Tape) Flush() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.w == nil {
		return nil
	}
	return t.w.Flush()
}

// Close flushes and closes the file.
func (t *Tape) Close() error {
	err := t.Flush()
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.f != nil {
		if e := t.f.Close(); err == nil {
			err = e
		}
		t.f, t.w = nil, nil
	}
	return err
}

func (t *Tape) get(k string) (json.RawMessage, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	v, ok := t.mem[k]
	return v, ok
}

func (t *Tape) put(k string, v json.RawMessage) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, ok := t.mem[k]; ok {
		return
	}
	t.mem[k] = v
	if t.w != nil {
		b, _ := json.Marshal(line{K: k, V: v})
		t.w.Write(b)
		t.w.WriteByte('\n')
	}
}

func hashKey(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		h.Write([]byte(p))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil)[:16])
}

// canon is a stable text of JSON-RPC params: object keys sorted (encoding/json does), hex lower-cased,
// eth_getLogs address lists sorted.
func canon(method string, params []any) string {
	if method == "eth_getLogs" && len(params) > 0 {
		if f, ok := params[0].(map[string]any); ok {
			if as, ok := f["address"].([]any); ok {
				ss := make([]string, 0, len(as))
				for _, a := range as {
					s, _ := a.(string)
					ss = append(ss, strings.ToLower(s))
				}
				sort.Strings(ss)
				f["address"] = ss
			}
		}
	}
	b, _ := json.Marshal(params)
	return strings.ToLower(string(b))
}

type rpcReq struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params []any           `json:"params"`
}

type rpcResp struct {
	Result json.RawMessage `json:"result"`
	Error  json.RawMessage `json:"error"`
}

func reply(req *http.Request, id json.RawMessage, body string) *http.Response {
	if len(id) == 0 {
		id = json.RawMessage("0")
	}
	b := fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,%s}`, id, body)
	return &http.Response{StatusCode: 200, Status: "200 OK", Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(b)),
		ContentLength: int64(len(b)), Request: req}
}

func rpcErr(req *http.Request, id json.RawMessage, msg string) *http.Response {
	m, _ := json.Marshal(msg)
	return reply(req, id, fmt.Sprintf(`"error":{"code":-32099,"message":%s}`, m))
}

// RoundTrip serves one JSON-RPC POST from the tape, or records it.
func (t *Tape) RoundTrip(req *http.Request) (*http.Response, error) {
	t.Stats.Requests.Add(1)
	t.Stats.InFlight.Add(1)
	defer t.Stats.InFlight.Add(-1)
	var body []byte
	if req.Body != nil {
		var err error
		body, err = io.ReadAll(req.Body)
		req.Body.Close()
		if err != nil {
			return nil, err
		}
	}
	var q rpcReq
	if err := json.Unmarshal(body, &q); err != nil || q.Method == "" {
		t.Stats.Refused.Add(1)
		return rpcErr(req, nil, "tape: not one JSON-RPC call"), nil
	}
	if !readOnly[q.Method] {
		t.Stats.Refused.Add(1)
		return rpcErr(req, q.ID, "tape: "+q.Method+" is no read: a backtest never sends"), nil
	}
	c := canon(q.Method, q.Params)
	if strings.Contains(c, `"latest"`) || strings.Contains(c, `"pending"`) || q.Method == "eth_blockNumber" {
		t.Stats.Latest.Add(1)
	}
	if calls, tag, ok := t.asMulticall(q); ok {
		return t.multicall(req, q, body, calls, tag)
	}
	k := hashKey(q.Method, c)
	if v, ok := t.get(k); ok {
		t.Stats.Hits.Add(1)
		return reply(req, q.ID, `"result":`+string(v)), nil
	}
	raw, resp, err := t.fetch(req, q, body)
	if resp != nil || err != nil {
		return resp, err
	}
	var r rpcResp
	if json.Unmarshal(raw, &r) == nil && len(r.Error) == 0 && len(r.Result) > 0 && string(r.Result) != "null" {
		t.put(k, r.Result)
	}
	return passthrough(req, raw), nil
}

func passthrough(req *http.Request, raw []byte) *http.Response {
	return &http.Response{StatusCode: 200, Status: "200 OK", Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(bytes.NewReader(raw)),
		ContentLength: int64(len(raw)), Request: req}
}

// fetch sends the request to the real RPC. It returns the body of a 200 answer, or (resp, err) to hand
// straight back to the caller (Offline miss, transport error, non-200: the client's own retry logic sees those).
func (t *Tape) fetch(req *http.Request, q rpcReq, body []byte) ([]byte, *http.Response, error) {
	if t.Offline {
		t.Stats.Missing.Add(1)
		t.mu.Lock()
		t.missing[q.Method]++
		t.mu.Unlock()
		return nil, rpcErr(req, q.ID, "tape: no recording of this "+q.Method+" (offline run)"), nil
	}
	next := t.Next
	if next == nil {
		next = http.DefaultTransport
	}
	r2 := req.Clone(req.Context())
	r2.Body = io.NopCloser(bytes.NewReader(body))
	r2.ContentLength = int64(len(body))
	t.Stats.Fetched.Add(1)
	resp, err := next.RoundTrip(r2)
	if err != nil {
		return nil, nil, err
	}
	raw, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		return nil, nil, err
	}
	if resp.StatusCode != 200 {
		resp.Body = io.NopCloser(bytes.NewReader(raw))
		resp.ContentLength = int64(len(raw))
		return nil, resp, nil
	}
	return raw, nil, nil
}

// ---- Multicall3 aggregate3, stored per sub-call ----

type subCall struct {
	target string // lower-case hex, no 0x
	data   []byte
}

type subAnswer struct {
	OK bool   `json:"ok"`
	D  string `json:"d"`
}

// asMulticall: is q an eth_call of aggregate3 on our Multicall3? Returns its sub-calls and the block tag text.
func (t *Tape) asMulticall(q rpcReq) ([]subCall, string, bool) {
	if t.Multicall == "" || q.Method != "eth_call" || len(q.Params) < 2 {
		return nil, "", false
	}
	o, ok := q.Params[0].(map[string]any)
	if !ok {
		return nil, "", false
	}
	to, _ := o["to"].(string)
	if !strings.EqualFold(to, t.Multicall) {
		return nil, "", false
	}
	ds, _ := o["data"].(string)
	if ds == "" {
		ds, _ = o["input"].(string)
	}
	data, err := hex.DecodeString(strings.TrimPrefix(ds, "0x"))
	if err != nil || len(data) < 4 || !bytes.Equal(data[:4], selAggregate3) {
		return nil, "", false
	}
	calls, err := decodeAggregate3(data[4:])
	if err != nil || len(calls) == 0 {
		return nil, "", false
	}
	tag, _ := json.Marshal(q.Params[1])
	return calls, strings.ToLower(string(tag)), true
}

func subKey(tag string, c subCall) string {
	return hashKey("sub", tag, c.target, hex.EncodeToString(c.data))
}

func (t *Tape) multicall(req *http.Request, q rpcReq, body []byte, calls []subCall, tag string) (*http.Response, error) {
	ans := make([]subAnswer, len(calls))
	all := true
	for i, c := range calls {
		v, ok := t.get(subKey(tag, c))
		if !ok || json.Unmarshal(v, &ans[i]) != nil {
			all = false
			break
		}
	}
	if all {
		out, err := encodeResults(ans)
		if err == nil {
			t.Stats.Hits.Add(1)
			return reply(req, q.ID, `"result":"0x`+hex.EncodeToString(out)+`"`), nil
		}
	}
	raw, resp, err := t.fetch(req, q, body)
	if resp != nil || err != nil {
		return resp, err
	}
	var r rpcResp
	var hx string
	if json.Unmarshal(raw, &r) == nil && len(r.Error) == 0 && json.Unmarshal(r.Result, &hx) == nil {
		if b, err := hex.DecodeString(strings.TrimPrefix(hx, "0x")); err == nil {
			if got, err := decodeResults(b, len(calls)); err == nil {
				for i, c := range calls {
					v, _ := json.Marshal(got[i])
					t.put(subKey(tag, c), v)
				}
			}
		}
	}
	return passthrough(req, raw), nil
}

func rdWord(b []byte, at int) (int, error) {
	if at < 0 || at+32 > len(b) {
		return 0, fmt.Errorf("tape: abi too short at %d", at)
	}
	for _, x := range b[at : at+24] {
		if x != 0 {
			return 0, fmt.Errorf("tape: abi value too large at %d", at)
		}
	}
	v := binary.BigEndian.Uint64(b[at+24 : at+32])
	if v > uint64(len(b)) {
		return 0, fmt.Errorf("tape: abi offset %d beyond %d", v, len(b))
	}
	return int(v), nil
}

// decodeAggregate3 parses the arguments of aggregate3((address,bool,bytes)[]) (after the selector).
func decodeAggregate3(b []byte) ([]subCall, error) {
	arr, err := rdWord(b, 0)
	if err != nil {
		return nil, err
	}
	n, err := rdWord(b, arr)
	if err != nil {
		return nil, err
	}
	heads := arr + 32
	if n > (len(b)-heads)/32 {
		return nil, fmt.Errorf("tape: %d calls do not fit", n)
	}
	out := make([]subCall, n)
	for i := range out {
		o, err := rdWord(b, heads+32*i)
		if err != nil {
			return nil, err
		}
		t := heads + o
		if t+96 > len(b) {
			return nil, fmt.Errorf("tape: call %d overruns", i)
		}
		bo, err := rdWord(b, t+64)
		if err != nil {
			return nil, err
		}
		l, err := rdWord(b, t+bo)
		if err != nil {
			return nil, err
		}
		s := t + bo + 32
		if s+l > len(b) {
			return nil, fmt.Errorf("tape: call %d data overruns", i)
		}
		out[i] = subCall{target: hex.EncodeToString(b[t+12 : t+32]), data: b[s : s+l]}
	}
	return out, nil
}

// decodeResults parses the (bool success, bytes returnData)[] answer.
func decodeResults(b []byte, n int) ([]subAnswer, error) {
	arr, err := rdWord(b, 0)
	if err != nil {
		return nil, err
	}
	cnt, err := rdWord(b, arr)
	if err != nil {
		return nil, err
	}
	if cnt != n {
		return nil, fmt.Errorf("tape: %d results, want %d", cnt, n)
	}
	heads := arr + 32
	out := make([]subAnswer, n)
	for i := range out {
		o, err := rdWord(b, heads+32*i)
		if err != nil {
			return nil, err
		}
		t := heads + o
		ok, err := rdWord(b, t)
		if err != nil {
			return nil, err
		}
		bo, err := rdWord(b, t+32)
		if err != nil {
			return nil, err
		}
		l, err := rdWord(b, t+bo)
		if err != nil {
			return nil, err
		}
		s := t + bo + 32
		if s+l > len(b) {
			return nil, fmt.Errorf("tape: result %d overruns", i)
		}
		out[i] = subAnswer{OK: ok == 1, D: "0x" + hex.EncodeToString(b[s:s+l])}
	}
	return out, nil
}

func word(n uint64) []byte {
	w := make([]byte, 32)
	binary.BigEndian.PutUint64(w[24:], n)
	return w
}

// encodeResults builds the ABI answer of aggregate3 from stored sub-answers.
func encodeResults(ans []subAnswer) ([]byte, error) {
	out := append(word(0x20), word(uint64(len(ans)))...)
	off := 32 * len(ans)
	var tails []byte
	for _, a := range ans {
		d, err := hex.DecodeString(strings.TrimPrefix(a.D, "0x"))
		if err != nil {
			return nil, err
		}
		out = append(out, word(uint64(off))...)
		ok := uint64(0)
		if a.OK {
			ok = 1
		}
		t := append(word(ok), word(0x40)...)
		t = append(t, word(uint64(len(d)))...)
		t = append(t, d...)
		t = append(t, make([]byte, (len(d)+31)/32*32-len(d))...)
		tails = append(tails, t...)
		off += len(t)
	}
	return append(out, tails...), nil
}
