package main

// `liqbot drill`: a fire drill of the LIVE path on a local fork. A real past race is replayed through the same
// code that runs with money: detector -> M1 plan -> Runner -> validity sender (lanes, clamp, preemption, round
// roll) -> a STAND-IN sequencer -> promote -> receipt watcher -> Runner.Record.
//
//	anvil fork of Base at block B (state of the real chain)        nothing here can reach a real chain:
//	      ▲ reads                    ▲ promoted txs                  every bot-facing URL is 127.0.0.1,
//	 ┌────┴───────────────┐   ┌──────┴────────────┐                  the fork runs under its own chain id
//	 │ fault proxies      │   │ stand-in sequencer│                  (a signed tx is invalid on Base),
//	 │ main: 429 402 hang │   │ predicates · lane │                  keys are made in memory per run
//	 │ pool: LAGGING node │   │ balance · +10 %   │
//	 │ pool: clean        │   └──────▲────────────┘
//	 └────▲───────────────┘          │ base_sendRawTransactionValidity
//	      │ RPC pool overflow        │
//	 ┌────┴──────────────────────────┴───┐   block builder (the drill): empty blocks, then the REAL price
//	 │ detector · M1 · Runner · sender   │   update tx of block B+1 (same calldata, impersonated transmitter);
//	 │ live tick (settle, refill, books) │   after it the stand-in re-checks the parked txs and promotes
//	 └───────────────────────────────────┘
//
//	stages (each gets a verdict):  fork · setup · gates · plan · park · preempt · roll · promote · book · faults · rivals
//
// What is NOT the real thing (say it in every result): the sequencer is our model of Base's rules (ASSUMED; the
// real proof is `liqbot validity-e2e`), time moves block by block (no real latency), only the positions of the
// replayed race are followed, and no rival tx is in the block (the `rivals` stage compares the bids on paper).

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"math"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/dumidu/mev-sim/internal/bid"
	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/chainconf"
	"github.com/dumidu/mev-sim/internal/dexquote"
	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/dumidu/mev-sim/internal/faultrpc"
	"github.com/dumidu/mev-sim/internal/keccak"
	"github.com/dumidu/mev-sim/internal/liq"
	"github.com/dumidu/mev-sim/internal/modules/liquidation"
	"github.com/dumidu/mev-sim/internal/morphosync"
	"github.com/dumidu/mev-sim/internal/oracle"
	"github.com/dumidu/mev-sim/internal/oraclesync"
	"github.com/dumidu/mev-sim/internal/pricecheck"
	"github.com/dumidu/mev-sim/internal/protocols/aave"
	"github.com/dumidu/mev-sim/internal/protocols/morpho"
	"github.com/dumidu/mev-sim/internal/seqsim"
	"github.com/dumidu/mev-sim/internal/signer"
	"github.com/dumidu/mev-sim/internal/strategy"
	"github.com/dumidu/mev-sim/internal/validity"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/holiman/uint256"
)

// drillChainID: the fork's chain id. Not a real chain, so a tx signed in a drill can never be replayed on one.
const drillChainID = 84530001

var realChains = map[uint64]bool{1: true, 10: true, 56: true, 137: true, 999: true, 8453: true, 84532: true, 42161: true, 43114: true, 11155111: true}

func drillChainOK(id, configured uint64) error {
	if id == 0 || id == configured || realChains[id] {
		return fmt.Errorf("chain id %d is (or may be) a real chain: a drill signs only for its own fork id (%d)", id, drillChainID)
	}
	return nil
}

// drillLocalOnly: every endpoint the bot talks to in a drill must be plain http on this machine.
func drillLocalOnly(urls ...string) error {
	for _, raw := range urls {
		u, err := url.Parse(raw)
		if err != nil || u.Scheme != "http" {
			return fmt.Errorf("drill endpoint %q is not a local http URL", raw)
		}
		switch u.Hostname() {
		case "127.0.0.1", "localhost", "::1":
		default:
			return fmt.Errorf("drill endpoint host %q is not this machine: refusing (a drill never talks to a real RPC or sequencer)", u.Hostname())
		}
	}
	return nil
}

// patchImmutable swaps every 32-byte padded copy of an address in runtime code (an immutable is stored that way).
func patchImmutable(code []byte, old, neu [20]byte) ([]byte, int, error) {
	pad := func(a [20]byte) []byte { return append(make([]byte, 12), a[:]...) }
	n := bytes.Count(code, pad(old))
	if n == 0 {
		return nil, 0, errors.New("the code holds no padded copy of that address (not an immutable of this contract?)")
	}
	return bytes.ReplaceAll(code, pad(old), pad(neu)), n, nil
}

// drillClock: the fork's time. Block n has a whole-second timestamp; the clock stands at the END of the newest block.
type drillClock struct {
	fork, forkTs uint64 // the fork block and its timestamp
	index        uint64 // how many blocks before the fork block share its timestamp (its place in the second)
	blockMs      uint64
	at           atomic.Uint64 // the newest block
}

func (c *drillClock) per() uint64 { return max(1000/c.blockMs, 1) }

func (c *drillClock) ts(n uint64) uint64 { return c.forkTs + (c.index+n-c.fork)/c.per() }

func (c *drillClock) set(n uint64) { c.at.Store(n) }

func (c *drillClock) now() time.Time {
	n := max(c.at.Load(), c.fork)
	in := (c.index + n - c.fork) % c.per()
	return time.UnixMilli(int64(c.ts(n)*1000 + in*c.blockMs + c.blockMs - 1))
}

// roundField: a 32-bit field of a storage word.
type roundField struct {
	slot  uint64
	shift uint
}

// roundFields: every byte-aligned 32-bit field in these words that holds `round` (candidates for
// latestAggregatorRoundId; the drill proves the right one with latestRoundData()). Sorted.
func roundFields(words map[uint64]uint256.Int, round uint32) []roundField {
	var out []roundField
	for slot, w := range words {
		for shift := uint(0); shift <= 224; shift += 8 {
			var f uint256.Int
			f.Rsh(&w, shift)
			if uint32(f.Uint64()) == round && f.Uint64()&0xffffffff == uint64(round) {
				out = append(out, roundField{slot: slot, shift: shift})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].slot != out[j].slot {
			return out[i].slot < out[j].slot
		}
		return out[i].shift < out[j].shift
	})
	return out
}

// with: the word with this field set to round.
func (f roundField) with(w *uint256.Int, round uint32) uint256.Int {
	var mask, v, out uint256.Int
	mask.Lsh(uint256.NewInt(0xffffffff), f.shift)
	v.Lsh(uint256.NewInt(uint64(round)), f.shift)
	mask.Not(&mask)
	out.And(w, &mask)
	out.Or(&out, &v)
	return out
}

type drillStage struct{ ID, Verdict, Detail string }

// drillVerdict: FAIL when any stage failed (SKIP / INFO never fail a drill).
func drillVerdict(st []drillStage) string {
	for _, s := range st {
		if s.Verdict == "FAIL" {
			return "FAIL"
		}
	}
	return "PASS"
}

func stageTable(st []drillStage) string {
	var b strings.Builder
	b.WriteString("| stage | verdict | what happened |\n|---|---|---|\n")
	for _, s := range st {
		fmt.Fprintf(&b, "| %s | %s | %s |\n", s.ID, s.Verdict, strings.ReplaceAll(s.Detail, "|", "/"))
	}
	return b.String()
}

// drillTx: where a tx landed on the fork.
type drillTx struct {
	Hash       string
	Block      uint64
	Index      uint64
	Status     uint64
	GasUsed    uint64
	Liquidated bool // a Morpho Liquidate log with our Liquidator as the caller
}

// judgePromotion: "" when ours landed in the update's block, after the update, and liquidated.
func judgePromotion(update, ours drillTx) string {
	switch {
	case ours.Block == 0:
		return "never mined"
	case ours.Block != update.Block:
		return fmt.Sprintf("landed in block %d, the update is in %d", ours.Block, update.Block)
	case ours.Index <= update.Index:
		return fmt.Sprintf("tx index %d is not after the update (index %d)", ours.Index, update.Index)
	case ours.Status != 1:
		return "reverted"
	case !ours.Liquidated:
		return "landed but no Liquidate log from our contract"
	}
	return ""
}

// ---- anvil ----

func findAnvil(flagPath string) (string, error) {
	home, _ := os.UserHomeDir()
	for _, p := range []string{flagPath, os.Getenv("ANVIL_BIN")} {
		if p != "" {
			if _, err := os.Stat(p); err != nil {
				return "", fmt.Errorf("anvil %q: %w", p, err)
			}
			return p, nil
		}
	}
	if p, err := exec.LookPath("anvil"); err == nil {
		return p, nil
	}
	for _, p := range []string{filepath.Join(home, ".foundry", "bin", "anvil"),
		filepath.Join(home, ".cache", "foundry-npm", "node_modules", "@foundry-rs", "anvil-linux-amd64", "bin", "anvil")} {
		if _, err := os.Stat(p); err == nil {
			return p, nil
		}
	}
	return "", errors.New("anvil not found: install Foundry (foundryup), or `npm install @foundry-rs/anvil` and pass -anvil <path> / env ANVIL_BIN")
}

func freePort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port, nil
}

// startAnvil starts a fork (manual mining, first-in-first-out blocks, impersonation on) and waits until it answers.
// The fork URL may hold an API key: it goes to anvil's arguments only, never to a log.
func startAnvil(ctx context.Context, bin, forkURL string, block, chainID uint64, logPath string) (string, func(), error) {
	port, err := freePort()
	if err != nil {
		return "", nil, err
	}
	lf, err := os.Create(logPath)
	if err != nil {
		return "", nil, err
	}
	cmd := exec.Command(bin, "--fork-url", forkURL, "--fork-block-number", fmt.Sprint(block), "--host", "127.0.0.1", "--port", fmt.Sprint(port),
		"--chain-id", fmt.Sprint(chainID), "--no-mining", "--order", "fifo", "--auto-impersonate", "--retries", "8", "--timeout", "30000", "--silent")
	cmd.Stdout, cmd.Stderr = lf, lf
	if err := cmd.Start(); err != nil {
		lf.Close()
		return "", nil, fmt.Errorf("start anvil: %w", err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	stop := func() {
		cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-exited:
		case <-time.After(3 * time.Second):
			cmd.Process.Kill()
		}
		lf.Close()
	}
	u := fmt.Sprintf("http://127.0.0.1:%d", port)
	c := eth.NewClient(u)
	c.MaxRetries = 0
	for end := time.Now().Add(90 * time.Second); time.Now().Before(end); {
		select {
		case err := <-exited:
			lf.Close()
			return "", nil, fmt.Errorf("anvil exited at start (%v): see %s (an ARCHIVE fork RPC is needed for an old block)", err, logPath)
		case <-ctx.Done():
			stop()
			return "", nil, ctx.Err()
		default:
		}
		cc, cancel := context.WithTimeout(ctx, 20*time.Second)
		n, err := c.BlockNumber(cc)
		cancel()
		if err == nil && n == block {
			return u, stop, nil
		}
		time.Sleep(300 * time.Millisecond)
	}
	stop()
	return "", nil, fmt.Errorf("anvil did not answer at block %d within 90 s: see %s", block, logPath)
}

// anvilChain: the stand-in sequencer's view of the fork ("pending" = with the txs already in the block being built).
type anvilChain struct {
	rpc     *eth.Client
	nextFee atomic.Uint64 // the base fee the builder gives the next block
}

func (a *anvilChain) Head(ctx context.Context) (seqsim.Head, error) {
	n, err := a.rpc.BlockNumber(ctx)
	return seqsim.Head{Number: n, NextBaseFee: new(big.Int).SetUint64(a.nextFee.Load())}, err
}

func (a *anvilChain) StorageAt(ctx context.Context, addr [20]byte, slot *uint256.Int) (uint256.Int, error) {
	var h string
	var out uint256.Int
	b := slot.Bytes32()
	if err := a.rpc.Call(ctx, "eth_getStorageAt", []any{hexAddr(addr), eth.Hex(b[:]), "pending"}, &h); err != nil {
		return out, err
	}
	raw, err := eth.ParseBytes(h)
	if err != nil || len(raw) > 32 {
		return out, fmt.Errorf("bad storage answer %q", h)
	}
	out.SetBytes(raw)
	return out, nil
}

func (a *anvilChain) bigAt(ctx context.Context, method string, addr [20]byte) (*big.Int, error) {
	var h string
	if err := a.rpc.Call(ctx, method, []any{hexAddr(addr), "pending"}, &h); err != nil {
		return nil, err
	}
	v, ok := new(big.Int).SetString(strings.TrimPrefix(h, "0x"), 16)
	if !ok {
		return nil, fmt.Errorf("%s: bad answer %q", method, h)
	}
	return v, nil
}

func (a *anvilChain) Balance(ctx context.Context, addr [20]byte) (*big.Int, error) {
	return a.bigAt(ctx, "eth_getBalance", addr)
}

func (a *anvilChain) Nonce(ctx context.Context, addr [20]byte) (uint64, error) {
	v, err := a.bigAt(ctx, "eth_getTransactionCount", addr)
	if err != nil {
		return 0, err
	}
	return v.Uint64(), nil
}

func (a *anvilChain) Include(ctx context.Context, raw []byte) error {
	var h string
	return a.rpc.Call(ctx, "eth_sendRawTransaction", []any{eth.Hex(raw)}, &h)
}

// ---- the drill ----

type drill struct {
	ctx    context.Context
	clean  *eth.Client // straight to anvil: the drill's own bookkeeping (never the bot's reads)
	cheats *eth.Client // straight to anvil, no retries: calls that change the fork (a retry would mine twice)
	seq    *seqsim.Sequencer
	ac     *anvilChain
	clk    *drillClock
	logf   func(string, ...any)

	baseFee uint64 // every drill block: the real race block's base fee
	head    chain.Header
}

func (dr *drill) cheat(method string, params ...any) error {
	var out any
	limit := 60 * time.Second
	if method == "evm_mine" { // a fork block pulls every new storage slot from the free archive node: minutes, not ms
		limit = 10 * time.Minute
	}
	c, cancel := context.WithTimeout(dr.ctx, limit)
	defer cancel()
	if params == nil {
		params = []any{}
	}
	err := dr.cheats.Call(c, method, params, &out)
	if err != nil && strings.Contains(err.Error(), "null result") {
		return nil // anvil answers null for most cheat calls
	}
	return err
}

type extTx struct{ from, to, data, gas string }

// mine builds ONE block: promote what already holds, then each outside tx followed by a re-check of the parked
// txs (the builder's rule), then seal.
func (dr *drill) mine(ext ...extTx) (chain.Header, []seqsim.Promoted, []string, error) {
	n := dr.head.Number + 1
	if err := dr.cheat("evm_setNextBlockTimestamp", dr.clk.ts(n)); err != nil {
		return chain.Header{}, nil, nil, fmt.Errorf("set timestamp: %w", err)
	}
	if err := dr.cheat("anvil_setNextBlockBaseFeePerGas", eth.Qty(dr.baseFee)); err != nil {
		return chain.Header{}, nil, nil, fmt.Errorf("set base fee: %w", err)
	}
	promoted, err := dr.seq.Promote(dr.ctx)
	if err != nil {
		return chain.Header{}, nil, nil, fmt.Errorf("stand-in sequencer: %w", err)
	}
	var hashes []string
	for _, x := range ext {
		var h string
		c, cancel := context.WithTimeout(dr.ctx, 60*time.Second)
		err := dr.cheats.Call(c, "eth_sendTransaction", []any{map[string]string{"from": x.from, "to": x.to, "data": x.data, "gas": x.gas}}, &h)
		cancel()
		if err != nil {
			return chain.Header{}, nil, nil, fmt.Errorf("outside tx: %w", err)
		}
		hashes = append(hashes, h)
		p, err := dr.seq.Promote(dr.ctx)
		if err != nil {
			return chain.Header{}, nil, nil, fmt.Errorf("stand-in sequencer: %w", err)
		}
		promoted = append(promoted, p...)
	}
	if err := dr.cheat("evm_mine"); err != nil {
		return chain.Header{}, nil, nil, fmt.Errorf("mine: %w", err)
	}
	c, cancel := context.WithTimeout(dr.ctx, 30*time.Second)
	defer cancel()
	h, err := chain.HeaderBy(c, dr.clean, "eth_getBlockByNumber", "latest")
	if err != nil {
		return chain.Header{}, nil, nil, err
	}
	if h.Number != n {
		return chain.Header{}, nil, nil, fmt.Errorf("mined block %d, expected %d", h.Number, n)
	}
	dr.head = h
	dr.clk.set(n)
	if err := dr.seq.Sealed(dr.ctx); err != nil {
		return h, promoted, hashes, err
	}
	return h, promoted, hashes, nil
}

type rcpt struct {
	Block  string `json:"blockNumber"`
	Index  string `json:"transactionIndex"`
	Status string `json:"status"`
	Gas    string `json:"gasUsed"`
	Logs   []struct {
		Address string   `json:"address"`
		Topics  []string `json:"topics"`
	} `json:"logs"`
}

func (dr *drill) receipt(hash, morphoAddr string, liquidator [20]byte) drillTx {
	out := drillTx{Hash: hash}
	var r *rcpt
	c, cancel := context.WithTimeout(dr.ctx, 30*time.Second)
	defer cancel()
	if err := dr.clean.Call(c, "eth_getTransactionReceipt", []any{hash}, &r); err != nil || r == nil {
		return out
	}
	out.Block, out.Index, out.Status, out.GasUsed = qty(r.Block), qty(r.Index), qty(r.Status), qty(r.Gas)
	for _, l := range r.Logs {
		if strings.EqualFold(l.Address, morphoAddr) && len(l.Topics) >= 3 && strings.EqualFold(l.Topics[0], morpho.TopicLiquidate) {
			if c := topicWord(l.Topics[2]); [20]byte(c[12:]) == liquidator {
				out.Liquidated = true
			}
		}
	}
	return out
}

func selOf(sig string) []byte { h := keccak.Sum256([]byte(sig)); return h[:4] }

func serve(h http.Handler) (string, func(), error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", nil, err
	}
	srv := &http.Server{Handler: h}
	go srv.Serve(l)
	return "http://" + l.Addr().String(), func() { srv.Close() }, nil
}

func gweiF(wei uint64) string { return fmt.Sprintf("%.2f", float64(wei)/1e9) }

func cmdDrill(args []string) int {
	fs := flag.NewFlagSet("drill", flag.ExitOnError)
	path := fs.String("config", "config/base.json", "chain config")
	block := fs.Uint64("block", 56_493_240, "fork block = the block BEFORE the race (56,493,240: the cbETH race of 2026-11-12, results/59-race-gas)")
	updateTx := fs.String("update-tx", "", "the price update tx of block+1 (empty = found: the first tx there that writes a feed of the liquidated markets)")
	forkEnv := fs.String("fork-url-env", "DRILL_FORK_URL", "env variable with an ARCHIVE RPC URL to fork from (unset = the config's RPC, else https://mainnet.base.org); read only")
	anvilPath := fs.String("anvil", "", "anvil binary (default: env ANVIL_BIN, PATH, ~/.foundry/bin)")
	modulesCfg := fs.String("modules-config", "", "module limits file (default config/<chain>_modules_w6.json = the live file)")
	gasBase := fs.Uint64("gas-base", 175_000, "W6.7: our gas without the swap (live: 175000)")
	gasUsed := fs.Uint64("gas-used", 750_000, "flat gas for quotes without an estimate (as live)")
	txBytes := fs.Uint64("tx-bytes", 600, "ASSUMED signed tx size, for the L1 data fee")
	nLanes := fs.Int("lanes", 2, "validity lanes (live: 2)")
	laneETH := fs.Float64("lane-eth", 0.0356, "test ETH each lane wallet gets on the fork (0.0356 = lane 1 on 2026-11-12, results/59)")
	faults := fs.Bool("faults", true, "inject RPC failures: 429, 402 text, hangs on the main RPC; a LAGGING node + a clean node as the pool (overflow)")
	lag := fs.Uint64("lag-blocks", 15, "the lagging pool node is this many blocks behind (15 = 3 s)")
	hang := fs.Duration("hang", 3*time.Second, "how long an injected hang holds a request before the connection is cut")
	step := fs.Uint64("step", 5, "blocks between two polls of the bot (5 = 1 s; live -poll 2s = 10)")
	tickBlocks := fs.Uint64("tick-blocks", 10, "blocks between two live ticks (10 = the live loop's 2 s)")
	warm := fs.Uint64("warm-blocks", 20, "empty blocks before the race in which the bot finds, prices and parks")
	roll := fs.Bool("roll", true, "before the race, write a round that does NOT cross (same answer) into the feed: the parked txs must move to the next round")
	m1Near := fs.Float64("m1-wait-near", 0.02, "as detect")
	m1WaitMax := fs.Int("m1-wait-max", 10, "as detect")
	m1WaitEvery := fs.Uint64("m1-wait-every", 1500, "as detect")
	outDir := fs.String("out-dir", "results/65-drill", "report folder")
	prices := fs.String("prices", "", "DefiLlama prices at the fork time (default <out-dir>/llama_prices_<block>.json; fetched once)")
	verbose := fs.Bool("v", false, "print the bot's own lines (DECIDE, RESULT, validity notes)")
	fs.Parse(args)

	cfg, err := chainconf.Load(*path)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	realID := cfg.ChainID
	forkURL := os.Getenv(*forkEnv)
	forkName := "env " + *forkEnv
	if forkURL == "" {
		if u, e := cfg.RPCURL(); e == nil {
			forkURL, forkName = u, cfg.Provider()
		} else {
			forkURL, forkName = "https://mainnet.base.org", "mainnet.base.org (public)"
		}
	}
	redact := func(x string) string { return strings.ReplaceAll(cfg.Redact(x), forkURL, "<fork-rpc>") }
	logf := func(format string, a ...any) { fmt.Fprintln(os.Stderr, redact(fmt.Sprintf(format, a...))) }
	var stages []drillStage
	add := func(id, verdict, format string, a ...any) {
		s := drillStage{ID: id, Verdict: verdict, Detail: redact(fmt.Sprintf(format, a...))}
		stages = append(stages, s)
		fmt.Printf("stage     %-8s %-4s %s\n", s.ID, s.Verdict, s.Detail)
	}
	if err := os.MkdirAll(*outDir, 0o755); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	stamp := time.Now().UTC().Format("20060102-150405")
	finish := func() int {
		v := drillVerdict(stages)
		rep := fmt.Sprintf("# liqbot drill %s UTC · fork block %d · faults %v · %s\n\n%s\nverdict: %s\n", stamp, *block, *faults,
			map[bool]string{true: "round roll ON", false: "round roll off"}[*roll], stageTable(stages), v)
		fmt.Printf("\n%s", rep)
		p := filepath.Join(*outDir, "drill_"+stamp+".md")
		if err := os.WriteFile(p, []byte(rep), 0o644); err == nil {
			fmt.Printf("report    %s\n", p)
		}
		if v != "PASS" {
			return 1
		}
		return 0
	}
	fail := func(id string, err error) int { add(id, "FAIL", "%v", err); return finish() }

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if *nLanes < 1 || *step < 1 || *tickBlocks < 1 {
		return fail("flags", errors.New("-lanes, -step and -tick-blocks must be >= 1"))
	}
	if err := drillChainOK(drillChainID, realID); err != nil {
		return fail("fork", err)
	}
	morphoAddr, mc := cfg.Addr("morpho_blue"), cfg.Addr("multicall3")
	if morphoAddr == "" || mc == "" || cfg.Addr("liquidator") == "" {
		return fail("fork", errors.New("the config needs contracts.morpho_blue, multicall3 and liquidator"))
	}
	liquidator := mustAddr(cfg.Addr("liquidator"))

	// ---- 0. the real race block (read only, from the fork RPC): who was liquidated, which tx moved the price
	up := eth.NewClient(forkURL)
	up.MaxRetries, up.MaxThrottleRetries = 3, 6
	rc, cancelR := context.WithTimeout(ctx, 2*time.Minute)
	raceLogs, err := up.GetLogs(rc, eth.LogFilter{FromBlock: *block + 1, ToBlock: *block + 1})
	if err != nil {
		cancelR()
		return fail("fork", fmt.Errorf("read the logs of race block %d from %s: %w", *block+1, forkName, err))
	}
	raceHead, err := chain.HeaderBy(rc, up, "eth_getBlockByNumber", eth.Qty(*block+1))
	cancelR()
	if err != nil {
		return fail("fork", fmt.Errorf("read race block %d: %w", *block+1, err))
	}
	type raced struct {
		key    morpho.PosKey
		tx     string
		repaid uint256.Int
	}
	var race []raced
	markets := map[morpho.ID]bool{}
	firstLiq := uint64(math.MaxUint64)
	for _, l := range raceLogs {
		if l.Address != strings.ToLower(morphoAddr) || len(l.Topics) == 0 || !strings.EqualFold(l.Topics[0], morpho.TopicLiquidate) {
			continue
		}
		if x, ok := parseMorphoLiq(l); ok {
			race = append(race, raced{key: x.key, tx: l.TxHash, repaid: x.repaid})
			markets[x.key.Market] = true
			firstLiq = min(firstLiq, l.TxIndex)
		}
	}
	if len(race) == 0 {
		return fail("fork", fmt.Errorf("block %d has no Morpho liquidation: not a race block", *block+1))
	}

	// ---- 1. the fork
	bin, err := findAnvil(*anvilPath)
	if err != nil {
		return fail("fork", err)
	}
	t0 := time.Now()
	anvilURL, stopAnvil, err := startAnvil(ctx, bin, forkURL, *block, drillChainID, filepath.Join(*outDir, "anvil.log"))
	if err != nil {
		return fail("fork", err)
	}
	defer stopAnvil()
	clean := eth.NewClient(anvilURL)
	// cheats (evm_mine, eth_sendTransaction ...) change the fork: never retried (a retried evm_mine mines a 2nd
	// block), and a fork block that pulls its storage from a free archive node may take minutes
	cheats := eth.NewClient(anvilURL)
	cheats.HTTP.Timeout, cheats.MaxRetries, cheats.MaxThrottleRetries = 11*time.Minute, 0, 0
	clean.MaxRetries = 2
	fc, cancelF := context.WithTimeout(ctx, 2*time.Minute)
	defer cancelF()
	forkHead, err := chain.HeaderBy(fc, clean, "eth_getBlockByNumber", "latest")
	if err != nil {
		return fail("fork", err)
	}
	realHead, err := chain.HeaderBy(fc, up, "eth_getBlockByNumber", eth.Qty(*block))
	if err != nil {
		return fail("fork", err)
	}
	if id, err := clean.ChainID(fc); err != nil || id != drillChainID {
		return fail("fork", fmt.Errorf("the fork answers chain id %d (%v), want %d", id, err, drillChainID))
	}
	if forkHead.Number != *block || forkHead.Hash != realHead.Hash {
		return fail("fork", fmt.Errorf("the fork is at block %d %s, the real chain has %s there", forkHead.Number, forkHead.Hash, realHead.Hash))
	}
	clk := &drillClock{fork: *block, forkTs: forkHead.Timestamp, blockMs: max(cfg.BlockTimeMs, 1)}
	for back := uint64(1); back < clk.per(); back++ { // the fork block's place in its second
		h, err := chain.HeaderBy(fc, up, "eth_getBlockByNumber", eth.Qty(*block-back))
		if err != nil || h.Timestamp != forkHead.Timestamp {
			break
		}
		clk.index = back
	}
	clk.set(*block)
	add("fork", "PASS", "anvil fork of %s at block %d (%s UTC, hash = the real chain's, OBSERVED) in %s · fork chain id %d: a tx signed here is invalid on chain %d · race block %d: %d liquidations in %d market(s)",
		cfg.Chain, *block, time.Unix(int64(forkHead.Timestamp), 0).UTC().Format("2006-01-02 15:04:05"), time.Since(t0).Round(time.Second), drillChainID, realID,
		*block+1, len(race), len(markets))

	// ---- 2. the stand-in sequencer, the fault proxies, the bot's RPC clients (all on 127.0.0.1)
	ac := &anvilChain{rpc: clean}
	ac.nextFee.Store(max(raceHead.BaseFee, 1))
	seq := &seqsim.Sequencer{Chain: ac, ChainID: drillChainID, BlockMs: clk.blockMs}
	seqURL, stopSeq, err := serve(seq)
	if err != nil {
		return fail("setup", err)
	}
	defer stopSeq()
	mainP := &faultrpc.Proxy{Upstream: anvilURL}
	lagP := &faultrpc.Proxy{Upstream: anvilURL}
	poolP := &faultrpc.Proxy{Upstream: anvilURL}
	if *faults {
		mainP.Every429, mainP.Every402, mainP.EveryHang, mainP.Hang = 4, 61, 97, *hang
		lagP.Lag, lagP.Floor = *lag, *block
		poolP.Every429, poolP.EveryHang, poolP.Hang = 9, 151, *hang
	}
	var urls []string
	for _, p := range []*faultrpc.Proxy{mainP, lagP, poolP} {
		u, stopP, err := serve(p)
		if err != nil {
			return fail("setup", err)
		}
		defer stopP()
		urls = append(urls, u)
	}
	if err := drillLocalOnly(append([]string{anvilURL, seqURL}, urls...)...); err != nil {
		return fail("setup", err)
	}
	rpc := eth.NewClient(urls[0]) // as cmdDetect: bulk, hot, M1's urgent sibling; the pool as overflow
	rpc.MaxRetries = 3
	hot := eth.NewClient(urls[0])
	hot.MaxRetries, hot.MaxThrottleRetries = 3, 20
	hot.BaseThrottleWait, hot.MaxThrottleWait = 100*time.Millisecond, time.Second
	rpc.Pool, hot.Pool = urls[1:], urls[1:]
	rpc.PoolOverflow, hot.PoolOverflow = true, true
	m1rpc := rpc.Sibling()
	m1rpc.MaxRetries, m1rpc.MaxThrottleRetries = 2, 20
	m1rpc.BaseThrottleWait, m1rpc.MaxThrottleWait = 100*time.Millisecond, time.Second
	m1rpc.Urgent = true

	dr := &drill{ctx: ctx, clean: clean, cheats: cheats, seq: seq, ac: ac, clk: clk, logf: logf, baseFee: max(raceHead.BaseFee, 1), head: forkHead}

	// ---- 3. test wallets on the fork: made here, in memory, funded with fork ETH, allowed by the contract's owner
	call := func(to [20]byte, data []byte) ([]byte, error) {
		c, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		return ethCall(c, clean, to, data)
	}
	newKey := func() (*signer.Signer, error) {
		k, err := crypto.GenerateKey()
		if err != nil {
			return nil, err
		}
		return signer.New(k, drillChainID), nil
	}
	bot, err := newKey()
	if err != nil {
		return fail("setup", err)
	}
	var lanes []*signer.Signer
	for i := 0; i < *nLanes; i++ {
		l, err := newKey()
		if err != nil {
			return fail("setup", err)
		}
		lanes = append(lanes, l)
	}
	wei := func(ethAmt float64) string {
		f := new(big.Float).Mul(big.NewFloat(ethAmt), big.NewFloat(1e18))
		v, _ := f.Int(nil)
		return "0x" + v.Text(16)
	}
	oldBot, err := call(liquidator, selBOT)
	if err != nil || len(oldBot) != 32 {
		return fail("setup", fmt.Errorf("Liquidator %s BOT() at block %d: %v (deployed later than this block?)", hexAddr(liquidator), *block, err))
	}
	owner, err := call(liquidator, selOWNER)
	if err != nil || len(owner) != 32 {
		return fail("setup", fmt.Errorf("OWNER(): %v", err))
	}
	var code string
	if err := clean.Call(fc, "eth_getCode", []any{hexAddr(liquidator), "latest"}, &code); err != nil {
		return fail("setup", err)
	}
	codeB, _ := hex.DecodeString(strings.TrimPrefix(code, "0x"))
	patched, nPatch, err := patchImmutable(codeB, [20]byte(oldBot[12:]), bot.Address())
	if err != nil {
		return fail("setup", fmt.Errorf("BOT immutable: %w", err))
	}
	ownerHex := "0x" + hex.EncodeToString(owner[12:])
	steps := [][]any{{"anvil_setCode", hexAddr(liquidator), eth.Hex(patched)}, {"anvil_setBalance", hexAddr(bot.Address()), wei(0.01)},
		{"anvil_setBalance", ownerHex, wei(1)}}
	for _, l := range lanes {
		steps = append(steps, []any{"anvil_setBalance", hexAddr(l.Address()), wei(*laneETH)})
	}
	for _, s := range steps {
		if err := dr.cheat(s[0].(string), s[1:]...); err != nil {
			return fail("setup", fmt.Errorf("%s: %w", s[0], err))
		}
	}
	var setBots []extTx
	for _, l := range lanes { // the OWNER allows each lane, as on mainnet (setBot); impersonated on the fork
		a := l.Address()
		data := append(selOf("setBot(address,bool)"), make([]byte, 64)...)
		copy(data[4+12:], a[:])
		data[4+63] = 1
		setBots = append(setBots, extTx{from: ownerHex, to: hexAddr(liquidator), data: eth.Hex(data), gas: "0x30d40"})
	}
	if _, _, hs, err := dr.mine(setBots...); err != nil {
		return fail("setup", err)
	} else {
		for _, h := range hs {
			if r := dr.receipt(h, morphoAddr, liquidator); r.Status != 1 {
				return fail("setup", fmt.Errorf("setBot tx %s failed on the fork", h))
			}
		}
	}
	if *faults { // the lagging node never answers from before setup: on mainnet setBot / funding were days ago
		lagP.Floor = dr.head.Number
	}
	add("setup", "PASS", "%d test wallets made in memory (bot + %d lanes, %.4f fork ETH each lane) · BOT immutable swapped in the fork's code (%d copies) · the owner's setBot(lane) txs mined in block %d · stand-in sequencer + 3 RPC proxies on 127.0.0.1",
		1+len(lanes), len(lanes), *laneETH, nPatch, dr.head.Number)

	// ---- 4. the bot, wired as detect -live wires it
	dcfg := *cfg
	dcfg.ChainID = drillChainID
	snap := dr.head
	var createLogs []eth.Log
	var pairs []morpho.PosKey
	for id := range markets {
		out, err := call(mustAddr(morphoAddr), morpho.ParamsCall(id))
		if err != nil || len(out) < 160 {
			return fail("plan", fmt.Errorf("idToMarketParams(%s): %v", id, err))
		}
		createLogs = append(createLogs, eth.Log{Address: strings.ToLower(morphoAddr), Topics: []string{morpho.TopicCreateMarket, id.String()}, Data: out[:160]})
	}
	seenPos := map[morpho.PosKey]bool{}
	for _, x := range race {
		if !seenPos[x.key] {
			seenPos[x.key] = true
			pairs = append(pairs, x.key)
		}
	}
	logs := &blockLogs{hot: hot, logf: logf, WholeBlock: true}
	msy := &morphosync.Syncer{S: morpho.NewState(), RPC: rpc, Morpho: morphoAddr, Multicall: mc, Batch: 300, Parallel: 4,
		Logs: func(c context.Context, hash string) ([]eth.Log, error) { return logs.of(c, hash, morphoAddr) }}
	logs.addrs = append(logs.addrs, func() []string { return []string{morphoAddr} })
	if err := msy.Snapshot(ctx, createLogs, pairs, snap.Hash, nil); err != nil {
		return fail("plan", fmt.Errorf("snapshot morpho: %w", err))
	}
	var refs []oraclesync.MarketRef
	for id, m := range msy.S.Markets {
		if !m.TotalBorrowAssets.IsZero() {
			refs = append(refs, oraclesync.MarketRef{ID: id, Oracle: oracle.Addr(m.Params.Oracle)})
		}
	}
	osy := &oraclesync.Syncer{S: oracle.NewState(), RPC: rpc, Hot: hot, Multicall: mc, Batch: 200, Parallel: 4, Logf: logf}
	if _, err := osy.Load(ctx, refs, snap.Hash); err != nil {
		return fail("plan", fmt.Errorf("load oracles: %w", err))
	}
	svrFeeds, err := loadSVRFeeds(filepath.Join("config", cfg.Chain+"_svr_feeds.json"), filepath.Join("data", "svr_feeds_"+cfg.Chain+".json"))
	if err != nil {
		return fail("plan", fmt.Errorf("SVR feed list: %w", err))
	}
	for _, a := range svrFeeds {
		osy.PollFeedsOf(a)
	}
	logs.addrs = append(logs.addrs, osy.S.Aggregators)
	osy.Logs = func(c context.Context, hash string) ([]eth.Log, error) {
		aggs := osy.S.Aggregators()
		if len(aggs) == 0 {
			return nil, nil
		}
		return logs.of(c, hash, aggs...)
	}
	_, _, views := seedRates(ctx, osy.Read, msy.S, snap.Hash)
	rates := &liq.Rates{At: readRateAtTarget(ctx, osy.Read, msy.S, snap.Hash)}
	rates.Exact, _ = liq.ProveIRM(msy.S, rates.At, views, snap.Timestamp)
	logs.addrs = append(logs.addrs, func() []string { return irmAddrs(rates.Exact) })
	meta := map[oracle.Addr]tokenMeta{}
	var toks []oracle.Addr
	for _, r := range refs {
		m := msy.S.Markets[r.ID]
		toks = append(toks, oracle.Addr(m.Params.CollateralToken), oracle.Addr(m.Params.LoanToken))
	}
	if err := readMeta(ctx, osy.Read, toks, snap.Hash, meta); err != nil {
		return fail("plan", fmt.Errorf("token metadata: %w", err))
	}
	if *prices == "" {
		*prices = filepath.Join(*outDir, fmt.Sprintf("llama_prices_%d.json", *block))
	}
	llama, _, err := llamaAt(ctx, cfg.Chain, append(append([]oracle.Addr{}, toks...), oracle.Addr(mustAddr(cfg.Addr("weth")))), forkHead.Timestamp, *prices, false)
	if err != nil {
		return fail("plan", fmt.Errorf("prices: %w", err))
	}
	idx := liq.NewIndex()
	idx.Rebuild(msy.S)

	var botLines []string // DECIDE / RESULT / validity notes of the bot itself
	var botMu sync.Mutex
	keepLine := func(s string) {
		botMu.Lock()
		botLines = append(botLines, s)
		botMu.Unlock()
		if *verbose {
			fmt.Println("  bot     " + redact(strings.TrimRight(s, "\n")))
		}
	}
	out, err := newAsyncOut(filepath.Join(*outDir, "_run"), stamp, map[string][]string{
		"hits":         {"proto", "event", "block", "ts", "seen_ms", "key", "pair", "hf", "debt", "seize", "repay", "gross_loan_units", "gross_usd"},
		"liquidations": {"proto", "block", "tx", "key", "pair", "class", "lead_blocks", "lead_ms", "repaid", "seized", "caller"},
		"alerts":       {"kind", "block", "what"},
		"decisions":    {"module", "block", "key", "action", "net_cents", "size_cents", "gas_cents", "ms"},
		"races":        {"block", "tx", "key", "class", "race", "our_first_block", "waiting", "our_last_action", "our_net_cents", "our_tip_wei", "gross_usd"},
		"winners":      {"tx", "block", "gas_used", "liqs", "gas_per_liq", "prio_wei"},
		"waits":        {"block", "key", "gap", "sigma", "cex_move", "eff_gap"},
	})
	if err != nil {
		return fail("plan", err)
	}
	if *modulesCfg == "" {
		*modulesCfg = filepath.Join("config", cfg.Chain+"_modules_w6.json")
	}
	mc1, cfgSrc, err := m1Config(*modulesCfg, map[string]bool{}, strategy.ModuleConfig{Enabled: true, MinNetUSD: 1, MaxSizeUSD: 50_000,
		MaxGasDayUSD: 20, MaxLossDayUSD: 50, MaxReverts: 3, SlipBps: 50, GasPerExtraLiq: 150_000}, true)
	if err != nil {
		return fail("gates", fmt.Errorf("module limits: %w", err))
	}
	venues, err := dexquote.BaseVenues(cfg.Addr)
	if err != nil || cfg.Addr("weth") == "" || cfg.Addr("usdc") == "" {
		return fail("plan", fmt.Errorf("the config has no DEX quoter addresses: %v", err))
	}
	weth, _ := dexquote.ParseAddr(cfg.Addr("weth"))
	usdc, _ := dexquote.ParseAddr(cfg.Addr("usdc"))
	g := m1Gas{rpc: m1rpc, mc: mc, gasOracle: cfg.Addr("op_gas_price_oracle"), gasUsed: *gasUsed, txBytes: *txBytes,
		perLiq: mc1.GasPerExtraLiq, perLiqTx: 96, l1: &l1FeeCache{}}
	normalBid := bid.Rule{ShareBps: mc1.BidShareBps, FloorWei: uint64(math.Round(mc1.BidFloorGwei * 1e9)), CapWei: uint64(math.Round(mc1.BidCapGwei * 1e9))}
	waitBid := bid.Rule{}
	if mc1.BidWaitingShareBps > 0 {
		waitBid = normalBid
		waitBid.ShareBps = mc1.BidWaitingShareBps
	}
	lg := &loanGate{rpc: m1rpc, liquidator: liquidator, morpho: mustAddr(morphoAddr)}
	loanOK := func(c context.Context, loan morpho.Addr) (bool, error) { return lg.Check(c, loan) }
	pools := &dexquote.PoolRouter{RPC: rpc, Multicall: mc}
	m1 := liquidation.New(liquidation.Config{Liquidator: liquidator, MinGrossUSD: 1, GasFirst: *gasUsed, GasBase: *gasBase, SlipBps: mc1.SlipBps, LoanOK: loanOK,
		GasPerExtra: mc1.GasPerExtraLiq, Bid: normalBid, BidWaiting: waitBid, BidLevels: mc1.BidWaitingLevelsBps, LaneModel: "closeness",
		MaxSizeCents: mc1.Limits().MaxSizeCents},
		nil, m1Quoter{q: &dexquote.Quoter{RPC: m1rpc, Multicall: mc, Venues: venues, Mids: []dexquote.Addr{weth, usdc}, Chunk: 40, Keep: 3}}, g, pools)
	tipCap := max(normalBid.CapWei, waitBid.CapWei)
	wctx, stopWorker := context.WithCancel(ctx)
	defer stopWorker()
	lp, err := setupLive(ctx, liveSetup{cfg: &dcfg, mc1: mc1, confirm: cfg.Chain, validityLive: true, seqURL: seqURL, hot: hot, rpc: rpc, urgent: m1rpc,
		minGasETH: 0.005, logf: func(f string, a ...any) { keepLine(fmt.Sprintf(f, a...)) }, print: keepLine,
		laneGas: m1.LaneGasLimit(), gasFirst: m1.LaneGasLimit() * 2 / 3, gasPerExtra: mc1.GasPerExtraLiq, tipCapWei: tipCap,
		testBot: bot, testLanes: lanes, manual: true, clock: clk.now,
		journal: filepath.Join(*outDir, "_run", "pending_"+stamp+".json"), ledger: filepath.Join(*outDir, "_run", "pnl_"+stamp+".csv")}, wctx)
	if err != nil {
		return fail("gates", err)
	}
	add("gates", "PASS", "all 6 live gates passed on the fork with %s [%s]: live true · caps size $%.0f gas/day $%.0f loss/day $%.0f · contract has code · BOT + %d lanes allowed · balances >= one park (gas limit %d x max fee at the %.1f gwei cap)",
		*modulesCfg, cfgSrc, mc1.MaxSizeUSD, mc1.MaxGasDayUSD, mc1.MaxLossDayUSD, len(lanes), m1.LaneGasLimit(), mc1.BidCapGwei)
	r := strategy.NewRunner(lp.router, clk.now, func(m, msg string) { keepLine("ALERT " + m + ": " + msg) })
	r.PlanTimeout = 20 * time.Second
	if err := r.Add(m1, mc1.Limits()); err != nil {
		return fail("gates", err)
	}
	m1.SetCooling(func(g string) bool { _, c := r.Cooling(liquidation.Name, g); return c })
	lp.router.(startOnFirstUse).start(r.Record, r.MayResend)
	mod := &modRunner{r: r, ch: make(chan strategy.Event, 64), out: out, stopped: make(chan struct{}), actions: map[string]int{}, live: true,
		eventTimeout: time.Minute, staleAfter: time.Minute}
	go mod.run(wctx)
	nw := &netWorker{out: out, ch: make(chan netJob), stopped: make(chan struct{})}
	d := &detector{livePx: lp.prices, cfg: &dcfg, rpc: rpc, hot: hot, mc: mc, ms: msy, osy: osy, idx: idx, meta: meta, emodes: map[uint8]liq.EMode{}, mod: mod,
		morphoAddr: strings.ToLower(morphoAddr), out: out, logs: logs, nw: nw, netMin: math.Inf(1), svrFeeds: svrFeeds,
		mTr: liq.NewTracker[morpho.PosKey, liq.MorphoHit](300), aTr: liq.NewTracker[aave.Addr, aaveHit](300),
		quiet: true, classes: map[string]int{}, aaveCls: make(chan aaveClass, 64),
		llama: llama, llamaCh: make(chan map[oracle.Addr]pricecheck.Price, 1), stuck: map[morpho.PosKey]bool{},
		aStuck: map[aave.Addr]bool{}, minGross: 1,
		kindCh: make(chan [2]string, 4096), kindSeen: map[string]bool{}, kinds: map[string]int{}, svrAlerted: map[string]bool{},
		gasCh: make(chan winnerInfo, 4096), gasSeen: map[string]bool{}, rateCh: make(chan rateRefresh, 1), aaveProofCh: make(chan aaveProof, 1), rates: rates}
	d.ctx = ctx
	osy.HotOracle, osy.ColdEvery = d.isHot, 150
	for _, a := range svrFeeds {
		d.svrAlerted[strings.ToLower(a.String())] = true
	}
	nOK := 0
	for _, x := range refs {
		if d.verdict(x.ID, msy.S.Markets[x.ID]).OK {
			nOK++
		}
	}
	if nOK == 0 {
		return fail("plan", errors.New("no market of the race has a verified price (DefiLlama vs the oracle): M1 plans nothing"))
	}
	d.wait = newWaitState(*m1Near, *m1WaitMax, *m1WaitEvery)
	mod.retry = d.wait.retry
	aggs := eventAggs(osy.Markets)
	for _, a := range aggs {
		c, cancel := context.WithTimeout(ctx, 30*time.Second)
		base, round, _, _, e := findTransmissionSlot(c, clean, a, snap.Number)
		cancel()
		if e != nil {
			d.wait.failed[a] = e.Error()
			continue
		}
		d.wait.bases[a] = base
		for _, f := range osy.S.ByAgg[a] {
			if f.Round == 0 {
				f.Round = round
			}
		}
	}
	if len(d.wait.bases) == 0 {
		return fail("plan", fmt.Errorf("no event feed with a proven round slot (%v): no waiting plans (an SVR market? this drill replays PUBLIC races)", d.wait.failed))
	}

	// the bot's side of one poll: apply the new blocks, scan, let the module finish, drain the side channels
	botTip := snap
	drain := func() {
		for {
			select {
			case k := <-d.kindCh:
				d.recordKind(k, botTip.Number)
			case w := <-d.gasCh:
				d.recordGas(w.perLiq)
				d.recordWinner(w)
			case c := <-d.aaveCls:
				d.recordAaveClass(c)
			default:
				return
			}
		}
	}
	settle := func() {
		mod.submit(strategy.Event{Chain: cfg.Chain, Kind: strategy.NewBlock, Block: botTip.Number})
		for end := time.Now().Add(3 * time.Minute); len(mod.ch) > 0 && ctx.Err() == nil && time.Now().Before(end); {
			time.Sleep(200 * time.Microsecond)
		}
		drain()
	}
	follow := func() error {
		for tries := 0; botTip.Number < dr.head.Number; {
			var hs []chain.Header
			var err error
			for n := botTip.Number + 1; n <= dr.head.Number && err == nil; n++ {
				var h chain.Header
				c, cancel := context.WithTimeout(ctx, 20*time.Second)
				h, err = chain.HeaderBy(c, hot, "eth_getBlockByNumber", eth.Qty(n))
				cancel()
				if err == nil {
					hs = append(hs, h)
				}
			}
			done := 0
			if len(hs) > 0 {
				var e error
				if done, e = d.applyBlocks(ctx, hs, true); e != nil {
					if !errors.Is(e, errNoLogs) {
						return e
					}
					err = e
				}
				if done > 0 {
					botTip = hs[done-1]
				}
			}
			if err != nil { // a head poll or a block's logs did not come: the bot asks again (bounded)
				if tries++; tries > 6 || ctx.Err() != nil {
					return fmt.Errorf("the bot could not follow block %d: %w", botTip.Number+1, err)
				}
			}
		}
		botTip.SeenAt = time.Now()
		d.scan(ctx, botTip, botTip.SeenAt, true)
		settle()
		return nil
	}
	// advance: n blocks; the bot polls every -step blocks, the live tick runs every -tick-blocks
	var promotedAll []seqsim.Promoted
	advance := func(n uint64, stopIf func() bool, ext ...extTx) ([]string, error) {
		var extHashes []string
		for i := uint64(0); i < n && ctx.Err() == nil; i++ {
			var e []extTx
			if i == 0 {
				e = ext
			}
			h, pr, hs, err := dr.mine(e...)
			if err != nil {
				return extHashes, err
			}
			promotedAll = append(promotedAll, pr...)
			extHashes = append(extHashes, hs...)
			if k := h.Number - snap.Number; k%*step == 0 || i == n-1 || len(e) > 0 {
				if err := follow(); err != nil {
					return extHashes, err
				}
			}
			if (h.Number-snap.Number)%*tickBlocks == 0 {
				lp.tick(ctx)
				settle()
			}
			if stopIf != nil && stopIf() {
				break
			}
		}
		return extHashes, ctx.Err()
	}
	out.Silent = !*verbose
	out.Tap = func(s string) {
		botMu.Lock()
		botLines = append(botLines, s)
		botMu.Unlock()
	}
	d.scan(ctx, snap, time.Now(), false) // positions already unhealthy at the snapshot = "stuck", as at a live start
	d.firstLive = snap.Number
	settle()

	// ---- 5. PLAN + PARK: empty blocks; the bot must find the race positions, price them and park on every lane
	tPark := time.Now()
	fullLanes := func() bool { return len(lp.vs.Waiting()) == len(lanes) && len(seq.Parked()) == len(lanes) }
	if _, err := advance(*warm, nil); err != nil {
		return fail("plan", err)
	}
	st := r.Stats()[liquidation.Name]
	waiting := lp.vs.Waiting()
	countLines := func(prefix, has string) (n int) {
		botMu.Lock()
		defer botMu.Unlock()
		for _, l := range botLines {
			if strings.HasPrefix(l, prefix) && strings.Contains(l, has) {
				n++
			}
		}
		return n
	}
	lastLines := func(prefix string, k int) string {
		botMu.Lock()
		defer botMu.Unlock()
		var got []string
		for i := len(botLines) - 1; i >= 0 && len(got) < k; i-- {
			if strings.HasPrefix(botLines[i], prefix) {
				got = append(got, strings.TrimSpace(botLines[i]))
			}
		}
		return strings.Join(got, " ; ")
	}
	if st.Sent == 0 {
		add("plan", "FAIL", "M1 sent no plan in %d blocks: detected %d, simulated %d, dropped %d · waiting: %s · last decisions: %s", *warm, st.Detected, st.Simulated, st.Dropped,
			d.wait.summary(), lastLines("DECIDE", 3))
		return finish()
	}
	laneWei := new(big.Int)
	laneWei.SetString(strings.TrimPrefix(wei(*laneETH), "0x"), 16)
	var planBad, planNote []string
	for _, p := range waiting {
		lim := p.Tx.GasLimit
		switch {
		case p.Plan.GasUnits < *gasBase:
			planBad = append(planBad, fmt.Sprintf("%s: plan gas %d < gas-base %d (per-plan gas off?)", shortKey(p.Key), p.Plan.GasUnits, *gasBase))
		case lim != p.Plan.GasUnits+p.Plan.GasUnits/2:
			planBad = append(planBad, fmt.Sprintf("%s: gas limit %d is not 1.5 x plan gas %d", shortKey(p.Key), lim, p.Plan.GasUnits))
		case p.TipWei < normalBid.FloorWei || p.TipWei > tipCap:
			planBad = append(planBad, fmt.Sprintf("%s: tip %s gwei outside floor %.2f .. cap %.2f", shortKey(p.Key), gweiF(p.TipWei), mc1.BidFloorGwei, mc1.BidCapGwei))
		case new(big.Int).Mul(new(big.Int).SetUint64(lim), new(big.Int).SetUint64(p.MaxFeeWei)).Cmp(laneWei) > 0:
			planBad = append(planBad, fmt.Sprintf("%s: gas limit %d x max fee %s gwei > the lane's %.4f ETH", shortKey(p.Key), lim, gweiF(p.MaxFeeWei), *laneETH))
		}
		planNote = append(planNote, fmt.Sprintf("%s size %s NET %s gas %d (limit %d) tip %s gwei", shortKey(p.Key), centsUSD(p.Plan.SizeCents), centsUSD(p.Plan.NetCents),
			p.Plan.GasUnits, lim, gweiF(p.TipWei)))
	}
	if len(planBad) > 0 {
		add("plan", "FAIL", "%s", strings.Join(planBad, " · "))
	} else {
		add("plan", "PASS", "detector found %d of the %d race positions near their trigger (%d handed) · M1: %d simulated, %d sent, %d dropped · -gas-base %d: %s (NET at the drill's DefiLlama prices, ESTIMATED)",
			len(d.wait.unique), len(pairs), d.wait.handed, st.Simulated, st.Sent, st.Dropped, *gasBase, strings.Join(planNote, " · "))
	}
	var parkBad []string
	for _, p := range waiting {
		if !seq.Has(p.Hash) {
			parkBad = append(parkBad, fmt.Sprintf("lane %d holds %s but the sequencer does not hold that tx", p.Lane+1, shortKey(p.Key)))
		}
	}
	for i, l := range lanes {
		if n, err := ac.Nonce(ctx, l.Address()); err != nil || n != 0 {
			parkBad = append(parkBad, fmt.Sprintf("lane %d nonce %d (%v): a tx was INCLUDED while its predicates were false", i+1, n, err))
		}
	}
	if !fullLanes() {
		parkBad = append(parkBad, fmt.Sprintf("%d of %d lanes hold a tx (sequencer: %d parked) after %d blocks · last notes: %s", len(waiting), len(lanes), len(seq.Parked()), *warm,
			lastLines("validity", 2)))
	}
	firstAccept := uint64(0)
	for _, e := range seq.Events() {
		if e.Kind == "accepted" {
			firstAccept = e.Block
			break
		}
	}
	if len(parkBad) > 0 {
		add("park", "FAIL", "%s", strings.Join(parkBad, " · "))
	} else {
		add("park", "PASS", "%d of %d lanes parked, the first in block %d (%d blocks after the bot started; this machine: %s wall incl. faults, OBSERVED) · predicates false -> waiting, lane nonces unchanged · %d plans queued behind the lanes",
			len(waiting), len(lanes), firstAccept, firstAccept-snap.Number, time.Since(tPark).Round(100*time.Millisecond), lp.vs.Queued())
	}
	if n := lp.vs.Preempted; n > 0 && seq.Count("replaced") == n {
		add("preempt", "PASS", "%d better plan(s) replaced a parked tx on the same lane + nonce; the sequencer took each one (tip and max fee >= 1.1 x the old ones) · %s", n, lastLines("validity: v:", 1))
	} else if n > 0 {
		add("preempt", "FAIL", "the sender counts %d replacements, the sequencer %d", n, seq.Count("replaced"))
	} else {
		add("preempt", "SKIP", "no plan was clearly better (1.5 x) than a parked one in this race: nothing to replace")
	}

	// ---- 6. ROUND ROLL: a round that does not cross is written; the parked txs wait for a round that already happened
	rolled := func(to map[string]uint32) int {
		n := 0
		for _, p := range lp.vs.Waiting() {
			if c, ok := p.Tx.Cond.(*validity.Cond); ok && c != nil && c.Round != nil && c.Round.R == to[strings.ToLower(c.Round.Aggregator)] && seq.Has(p.Hash) {
				n++
			}
		}
		return n
	}
	if *roll {
		target := map[string]uint32{} // aggregator -> the round the txs must wait for after the roll
		var why string
		for _, p := range waiting {
			c, ok := p.Tx.Cond.(*validity.Cond)
			if !ok || c == nil || c.Round == nil {
				continue
			}
			agg := strings.ToLower(c.Round.Aggregator)
			if _, done := target[agg]; done {
				continue
			}
			if err := dr.forgeRound(agg, c.Round.Base, c.Round.R); err != nil {
				why = err.Error()
				break
			}
			target[agg] = c.Round.R + 1
		}
		switch {
		case why != "":
			add("roll", "SKIP", "could not write a non-crossing round on the fork: %s", why)
		case len(target) == 0:
			add("roll", "SKIP", "no parked plan names its round")
		default:
			from := dr.head.Number
			if _, err := advance(160, func() bool { return rolled(target) == len(lanes) }); err != nil {
				return fail("roll", err)
			}
			if n := rolled(target); n == len(lanes) {
				add("roll", "PASS", "a round with the SAME answer was written (no log: the detector cannot see it) · %d blocks later every lane's tx waits for the NEXT round and the sequencer holds it (expired at its bound -> settle -> rollPassed -> re-parked)",
					dr.head.Number-from)
			} else {
				add("roll", "FAIL", "%d of %d lanes moved to the next round within %d blocks · last notes: %s", n, len(lanes), dr.head.Number-from, lastLines("validity", 3))
			}
		}
	} else {
		add("roll", "SKIP", "-roll=false")
	}

	// ---- 7. THE RACE: the real price update tx; the sequencer re-checks the parked txs right after it
	aggSet := map[string]bool{}
	for _, a := range osy.S.Aggregators() {
		aggSet[strings.ToLower(a)] = true
	}
	if *updateTx == "" {
		best := uint64(math.MaxUint64)
		for _, l := range raceLogs {
			if aggSet[l.Address] && l.TxIndex < firstLiq && l.TxIndex < best {
				best, *updateTx = l.TxIndex, l.TxHash
			}
		}
	}
	if *updateTx == "" {
		return fail("promote", fmt.Errorf("block %d has no feed update before its first liquidation: give -update-tx", *block+1))
	}
	var utx struct {
		From  string `json:"from"`
		To    string `json:"to"`
		Input string `json:"input"`
		Gas   string `json:"gas"`
	}
	uc, cancelU := context.WithTimeout(ctx, time.Minute)
	err = up.Call(uc, "eth_getTransactionByHash", []any{*updateTx}, &utx)
	cancelU()
	if err != nil || utx.To == "" {
		return fail("promote", fmt.Errorf("read the update tx %s: %v", *updateTx, err))
	}
	before := lp.vs.Waiting()
	nBefore := len(promotedAll)
	hs, err := advance(1, nil, extTx{from: utx.From, to: utx.To, data: utx.Input, gas: utx.Gas})
	if err != nil || len(hs) != 1 {
		return fail("promote", fmt.Errorf("replay the update tx: %v", err))
	}
	upd := dr.receipt(hs[0], morphoAddr, liquidator)
	promoted := promotedAll[nBefore:]
	var okP, badP []string
	var gasReal []string
	for _, p := range promoted {
		tx := dr.receipt("0x"+hex.EncodeToString(p.Hash[:]), morphoAddr, liquidator)
		key := "?"
		for _, w := range before {
			if w.Hash == p.Hash {
				key = shortKey(w.Key)
				gasReal = append(gasReal, fmt.Sprintf("%s used %d of plan %d", key, tx.GasUsed, w.Plan.GasUnits))
			}
		}
		if why := judgePromotion(upd, tx); why != "" {
			badP = append(badP, key+": "+why)
		} else {
			okP = append(okP, fmt.Sprintf("%s tx #%d (tip %s gwei)", key, tx.Index, gweiF(p.Tip)))
		}
	}
	switch {
	case upd.Status != 1:
		add("promote", "FAIL", "the replayed price update reverted on the fork (tx %s)", *updateTx)
	case len(promoted) == 0:
		var whys []string
		for _, p := range seq.Parked() {
			whys = append(whys, seq.Explain(ctx, p.Hash))
		}
		add("promote", "FAIL", "the update landed (block %d tx #%d) but NO parked tx was promoted: %s", upd.Block, upd.Index, strings.Join(whys, " ; "))
	case len(badP) > 0:
		add("promote", "FAIL", "%s (ok: %s)", strings.Join(badP, " · "), strings.Join(okP, ", "))
	default:
		add("promote", "PASS", "the REAL update tx %s… replayed as tx #%d of block %d · %d of our txs promoted right behind it, highest tip first, each liquidated: %s · real gas: %s (OBSERVED on the fork)",
			(*updateTx)[:10], upd.Index, upd.Block, len(promoted), strings.Join(okP, ", "), strings.Join(gasReal, ", "))
	}

	// ---- 8. BOOKS: the live tick must see the lanes' nonces move, read the receipts and book the results
	results := func() int { return countLines("RESULT", "") }
	if len(promoted) > 0 {
		if _, err := advance(200, func() bool { return results() >= len(promoted) }); err != nil {
			return fail("book", err)
		}
		st = r.Stats()[liquidation.Name]
		switch {
		case results() < len(promoted):
			add("book", "FAIL", "%d of %d promoted txs were booked within 200 blocks · last notes: %s", results(), len(promoted), lastLines("receipts", 2))
		case st.Landed < len(okP) || st.Reverted > 0:
			add("book", "FAIL", "Runner: %d landed, %d reverted, want %d landed · %s", st.Landed, st.Reverted, len(okP), lastLines("RESULT", 3))
		default:
			add("book", "PASS", "%d blocks after the race the live tick settled the lanes (nonce moved = included), read the receipts and the Runner booked %d landed, NET %s today (drill prices, ESTIMATED) · %s",
				dr.head.Number-upd.Block, st.Landed, centsUSD(st.NetDayCents), lastLines("RESULT", 2))
		}
	} else {
		add("book", "SKIP", "nothing was promoted")
	}

	// ---- 9. what the sequencer refused, what the RPC layer survived
	refusals := map[string]int{}
	later := 0 // a lane parked again after its win: the nonce it signed is the NEW one although a lagging node answered
	for _, e := range seq.Events() {
		switch {
		case e.Kind == "refused":
			w := e.Why
			if i := strings.IndexAny(w, ":("); i > 0 {
				w = w[:i]
			}
			refusals[strings.TrimSpace(w)]++
		case e.Kind == "accepted" && e.Nonce > 0:
			later++
		}
	}
	var refL []string
	for w, n := range refusals {
		refL = append(refL, fmt.Sprintf("%d x %s", n, w))
	}
	sort.Strings(refL)
	if len(refL) > 0 {
		add("seq-rules", "FAIL", "the stand-in sequencer REFUSED txs of the live sender: %s (accepted %d, replaced %d, promoted %d, expired %d)", strings.Join(refL, " · "),
			seq.Count("accepted"), seq.Count("replaced"), seq.Count("promoted"), seq.Count("expired"))
	} else {
		add("seq-rules", "PASS", "every tx the live sender sent passed the stand-in's rules (predicates, bound <= 60 s ahead, balance >= gas limit x max fee, nonce, +10 %% replacement): accepted %d, replaced %d, promoted %d, expired unused %d, refused 0 · %d park(s) on a lane AFTER its win used the new nonce",
			seq.Count("accepted"), seq.Count("replaced"), seq.Count("promoted"), seq.Count("expired"), later)
	}
	if *faults {
		ms, ls, ps := mainP.Stats(), lagP.Stats(), poolP.Stats()
		verdict := "PASS"
		if drillVerdict(stages) == "FAIL" {
			verdict = "INFO"
		}
		add("faults", verdict, "injected on the main RPC: %d x 429, %d x 402 text, %d x hang (%s) of %d requests · pool (overflow): lagging node (%d blocks behind) answered %d reads with OLD state and %d x 'header not found'; clean node %d requests, %d x 429, %d x hang · bot clients moved %d calls to another endpoint",
			ms.H429, ms.H402, ms.Hung, *hang, ms.Requests, *lag, ls.Stale, ls.Unknown, ps.Requests, ps.H429, ps.Hung,
			rpc.Stats.Fallbacks.Load()+hot.Stats.Fallbacks.Load()+m1rpc.Stats.Fallbacks.Load())
	} else {
		add("faults", "SKIP", "-faults=false: a clean RPC")
	}

	// ---- 10. on paper: the real winners' bids for the positions we held (no rival tx is in the drill's block)
	if len(promoted) > 0 {
		var cmpL []string
		ahead := 0
		for _, p := range promoted {
			for _, w := range before {
				if w.Hash != p.Hash {
					continue
				}
				for _, k := range planKeys(w.Plan) {
					for _, x := range race {
						if x.key != k {
							continue
						}
						prio, ok := winnerPrio(ctx, up, x.tx, raceHead.BaseFee)
						if !ok {
							continue
						}
						if p.Tip > prio {
							ahead++
						}
						cmpL = append(cmpL, fmt.Sprintf("%s: winner %s gwei vs ours %s", short(k.User), gweiF(prio), gweiF(p.Tip)))
					}
				}
			}
		}
		add("rivals", "INFO", "NOT in the drill's block. The real winners' priority fee for our %d position(s) (OBSERVED): %s -> our tx would be ahead in %d of %d",
			len(cmpL), strings.Join(cmpL, " · "), ahead, len(cmpL))
	}
	stopWorker()
	<-mod.stopped
	out.Close()
	return finish()
}

// planKeys: the positions a plan liquidates.
func planKeys(p strategy.Plan) []morpho.PosKey {
	keys, _, _, _ := liquidation.PlanInfo(p)
	return keys
}

// winnerPrio: the priority fee per gas a real tx paid (effective gas price - base fee).
func winnerPrio(ctx context.Context, up *eth.Client, tx string, baseFee uint64) (uint64, bool) {
	var r struct {
		Price string `json:"effectiveGasPrice"`
	}
	c, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := up.Call(c, "eth_getTransactionReceipt", []any{tx}, &r); err != nil {
		return 0, false
	}
	p := qty(r.Price)
	if p < baseFee {
		return 0, false
	}
	return p - baseFee, true
}

// forgeRound writes round `r` of an OCR2 aggregator on the fork with the SAME answer as round r-1 (a heartbeat
// round: it does not cross any trigger) and moves latestAggregatorRoundId to r, so the next real transmit writes
// r+1. No log is emitted: only a storage read shows it. Proven with latestRoundData() before it returns.
func (dr *drill) forgeRound(agg string, base uint64, r uint32) error {
	a, err := oracle.ParseAddr(agg)
	if err != nil {
		return err
	}
	head := dr.head.Number
	cur, ans, err := latestRound(dr.ctx, dr.clean, a, head)
	if err != nil {
		return err
	}
	if cur+1 != r {
		return fmt.Errorf("the aggregator is at round %d, the plans wait for %d", cur, r)
	}
	words := map[uint64]uint256.Int{}
	for s := uint64(0); s < 48; s++ {
		w, err := storageAt(dr.ctx, dr.clean, agg, uint256.NewInt(s), head)
		if err != nil {
			return err
		}
		if !w.IsZero() {
			words[s] = w
		}
	}
	prevSlot, newSlot := validity.TransmissionSlot(base, cur), validity.TransmissionSlot(base, r)
	prev, err := storageAt(dr.ctx, dr.clean, agg, &prevSlot, head)
	if err != nil {
		return err
	}
	set := func(slot *uint256.Int, v *uint256.Int) error {
		sb, vb := slot.Bytes32(), v.Bytes32()
		return dr.cheat("anvil_setStorageAt", agg, eth.Hex(sb[:]), eth.Hex(vb[:]))
	}
	if err := set(&newSlot, &prev); err != nil {
		return err
	}
	for _, f := range roundFields(words, cur) {
		w := words[f.slot]
		nw := f.with(&w, r)
		slot := uint256.NewInt(f.slot)
		if err := set(slot, &nw); err != nil {
			return err
		}
		if got, a2, err := latestRound(dr.ctx, dr.clean, a, head); err == nil && got == r && a2.Eq(&ans) {
			return nil
		}
		if err := set(slot, &w); err != nil { // not this field: put it back
			return err
		}
	}
	var zero uint256.Int
	set(&newSlot, &zero)
	return fmt.Errorf("latestAggregatorRoundId not found in slots 0..47 of %s", agg)
}
