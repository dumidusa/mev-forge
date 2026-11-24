package main

import (
	"context"
	"encoding/hex"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/chainconf"
	"github.com/dumidu/mev-sim/internal/keccak"
	"github.com/dumidu/mev-sim/internal/protocols/morpho"
	"github.com/dumidu/mev-sim/internal/sender"
	"github.com/dumidu/mev-sim/internal/signer"
	"github.com/dumidu/mev-sim/internal/strategy"
	"github.com/dumidu/mev-sim/internal/validity"
	"github.com/ethereum/go-ethereum/crypto"
)

func TestLiveSelectors(t *testing.T) {
	for sig, sel := range map[string][]byte{"BOT()": selBOT, "isBot(address)": selIsBot, "OWNER()": selOWNER} {
		h := keccak.Sum256([]byte(sig))
		if hex.EncodeToString(h[:4]) != hex.EncodeToString(sel) {
			t.Fatalf("%s: %x vs keccak %x", sig, sel, h[:4])
		}
	}
}

// fakeChain: a fake node for the gates (code, BOT(), isBot(lane), balances in wei)
type fakeChain struct {
	code    string
	bot     [20]byte
	allowed map[[20]byte]bool
	wei     map[[20]byte]string
}

func (c *fakeChain) Call(_ context.Context, method string, params []any, out any) error {
	o := out.(*string)
	switch method {
	case "eth_getCode":
		*o = c.code
	case "eth_call":
		data, _ := hex.DecodeString(strings.TrimPrefix(params[0].(map[string]string)["data"], "0x"))
		w := make([]byte, 32)
		switch {
		case hex.EncodeToString(data[:4]) == hex.EncodeToString(selBOT):
			copy(w[12:], c.bot[:])
		case hex.EncodeToString(data[:4]) == hex.EncodeToString(selIsBot):
			if c.allowed[[20]byte(data[16:36])] {
				w[31] = 1
			}
		}
		*o = "0x" + hex.EncodeToString(w)
	case "eth_getBalance":
		var a [20]byte
		b, _ := hex.DecodeString(strings.TrimPrefix(params[0].(string), "0x"))
		copy(a[:], b)
		v, ok := c.wei[a]
		if !ok {
			v = "0x0"
		}
		*o = v
	default:
		return errors.New("unexpected " + method)
	}
	return nil
}

func key(t *testing.T, hexKey string) *signer.Signer {
	k, err := crypto.HexToECDSA(hexKey)
	if err != nil {
		t.Fatal(err)
	}
	return signer.New(k, 8453)
}

// public Anvil test keys #0 and #1 (never funded on a real chain)
const (
	anvil0 = "ac0974bec39a17e36ba4a6b4d238ff944bacb478cbed5efcae784d7bf4f2ff80"
	anvil1 = "59c6995e998f97a5a0044966f0945389dc9e86dae88c7a8412f4603b6b78690d"
)

func w6() strategy.ModuleConfig {
	return strategy.ModuleConfig{Enabled: true, Live: true, MinNetUSD: 1, MaxSizeUSD: 2000, MaxGasDayUSD: 2, MaxLossDayUSD: 5, MaxReverts: 2}
}

func TestCheckLiveGates(t *testing.T) {
	bot, lane := key(t, anvil0), key(t, anvil1)
	contract := [20]byte{0xcc}
	good := func() *fakeChain {
		return &fakeChain{code: "0x6080", bot: bot.Address(), allowed: map[[20]byte]bool{lane.Address(): true},
			wei: map[[20]byte]string{bot.Address(): "0x2386f26fc10000", lane.Address(): "0x2386f26fc10000"}} // 0.01 ETH each
	}
	g := liveGate{confirm: "base", chain: "base", cfg: w6(), contract: contract, bot: bot, lanes: []*signer.Signer{lane}, minGasETH: 0.005}
	if bad := checkLive(context.Background(), good(), g); len(bad) != 0 {
		t.Fatalf("all gates green must pass: %v", bad)
	}
	cases := map[string]func(*liveGate, *fakeChain){
		"confirm":      func(g *liveGate, _ *fakeChain) { g.confirm = "" },
		"not live":     func(g *liveGate, _ *fakeChain) { g.cfg.Live = false },
		"caps":         func(g *liveGate, _ *fakeChain) { g.cfg.MaxSizeUSD = 50_000 },
		"no code":      func(_ *liveGate, c *fakeChain) { c.code = "0x" },
		"wrong BOT":    func(_ *liveGate, c *fakeChain) { c.bot = [20]byte{0x01} },
		"lane not set": func(_ *liveGate, c *fakeChain) { c.allowed = nil },
		"low gas":      func(_ *liveGate, c *fakeChain) { c.wei[bot.Address()] = "0x38d7ea4c68000" }, // 0.001 ETH
		"no contract":  func(g *liveGate, _ *fakeChain) { g.contract = [20]byte{} },
		"no bot key":   func(g *liveGate, _ *fakeChain) { g.bot = nil },
	}
	for name, mod := range cases {
		gg, cc := g, good()
		mod(&gg, cc)
		if bad := checkLive(context.Background(), cc, gg); len(bad) == 0 {
			t.Errorf("%s: must refuse", name)
		}
	}
}

type recSender struct{ got []strategy.Tx }

func (r *recSender) Send(_ context.Context, _ string, tx strategy.Tx) error {
	r.got = append(r.got, tx)
	return nil
}

func TestRouter(t *testing.T) {
	n, v := &recSender{}, &recSender{}
	r := router{normal: n}
	if err := r.Send(context.Background(), "M1", strategy.Tx{Cond: struct{}{}}); !errors.Is(err, errValidityOff) {
		t.Fatal("waiting plan with validity off: refused, nothing sent")
	}
	r.validity = v
	_ = r.Send(context.Background(), "M1", strategy.Tx{Cond: struct{}{}})
	_ = r.Send(context.Background(), "M1", strategy.Tx{})
	if len(n.got) != 1 || len(v.got) != 1 {
		t.Fatalf("routing normal %d validity %d", len(n.got), len(v.got))
	}
}

func TestLivePrices(t *testing.T) {
	var p *livePrices
	p.put(&envSnap{}) // nil = dry-run: no-op
	p = &livePrices{}
	p.put(&envSnap{tok: map[morpho.Addr]snapTok{{0x0c}: {usd: 1, dec: 6}}, native: 4000})
	if usd, dec, ok := p.token([20]byte{0x0c}); !ok || usd != 1 || dec != 6 || p.nativeUSD() != 4000 {
		t.Fatal("prices")
	}
	if _, _, ok := p.token([20]byte{0x99}); ok {
		t.Fatal("unknown token has no price")
	}
}

func TestM1ConfigLiveNeedsFlag(t *testing.T) {
	f := filepath.Join(t.TempDir(), "m.json")
	_ = os.WriteFile(f, []byte(`{"m1": {"enabled": true, "live": true, "min_net_usd": 1, "max_size_usd": 2000,
		"max_gas_day_usd": 2, "max_loss_day_usd": 5, "max_reverts_in_row": 2}}`), 0o600)
	if _, _, err := m1Config(f, nil, strategy.ModuleConfig{}, false); err == nil {
		t.Fatal("live config without -live must be refused")
	}
	if c, _, err := m1Config(f, nil, strategy.ModuleConfig{}, true); err != nil || !c.Live {
		t.Fatalf("with -live: %v", err)
	}
	if _, _, err := m1Config("../../config/base_modules_w6.json", nil, strategy.ModuleConfig{}, true); err != nil {
		t.Fatalf("the real W6 profile must load: %v", err)
	}
}

// W6.3: one ledger row per finished tx, markets taken from the plan's positions (a batch = its one market).
func TestLedgerRows(t *testing.T) {
	now := time.Date(2026, 11, 3, 10, 0, 0, 0, time.UTC)
	res := []sender.Result{{Pending: sender.Pending{Hash: [32]byte{0xab}, Plan: strategy.Plan{Opp: strategy.Opportunity{
		Module: "M1", Key: "0xmkt:batch2", Groups: []string{"0xmkt:0xu1", "0xmkt:0xu2"}}}},
		Outcome: strategy.Outcome{Landed: true, NetCents: 990, GasCostCents: 10, Groups: []string{"0xmkt:0xu1", "0xmkt:0xu2"}},
		Status:  "landed", TipCents: 4, L1Cents: 2, ProfitCents: 1_000}}
	rows := ledgerRows(res, now)
	if len(rows) != 1 {
		t.Fatal(rows)
	}
	r := rows[0]
	if r.Module != "M1" || r.Markets != "0xmkt" || r.Key != "0xmkt:batch2" || r.Status != "landed" || r.NetCents != 990 ||
		r.GasCents != 10 || r.TipCents != 4 || r.L1Cents != 2 || r.ProfitCents != 1_000 || !r.Time.Equal(now) ||
		!strings.HasPrefix(r.Hash, "0xab00") {
		t.Fatalf("%+v", r)
	}
}

// AUDIT A4-7: the W6 profile the runbook starts (config/base_modules_w6.json) must pass the cap gate, else
// `detect -live` refuses to start on day 1.
func TestW6ProfilePassesTheCapGate(t *testing.T) {
	c, _, err := m1Config("../../config/base_modules_w6.json", nil, strategy.ModuleConfig{}, true)
	if err != nil {
		t.Fatal(err)
	}
	bot, lane := key(t, anvil0), key(t, anvil1)
	chainOK := &fakeChain{code: "0x6080", bot: bot.Address(), allowed: map[[20]byte]bool{lane.Address(): true},
		wei: map[[20]byte]string{bot.Address(): "0x2386f26fc10000", lane.Address(): "0x2386f26fc10000"}}
	g := liveGate{confirm: "base", chain: "base", cfg: c, contract: [20]byte{0xcc}, bot: bot, lanes: []*signer.Signer{lane}, minGasETH: 0.005}
	if bad := checkLive(context.Background(), chainOK, g); len(bad) != 0 {
		t.Fatalf("the shipped W6 profile is refused: %v", bad)
	}
}

// AUDIT A4-4: the sequencer only takes a tx whose wallet holds gasLimit x maxFeePerGas (the normal tx-pool
// rule), whatever the tx pays in the end. One M1 waiting tx at the W6 bid cap (EXACT):
//
//	900,000 gas x (4 x 0.005 gwei + 20 gwei) = 0.018018 ETH      at the 15.5 gwei floor: 0.013968 ETH
//
// docs/W6_DAY1.md funded LANE 1 with 0.012 ETH and the gate only asked for 0.005: every park would have been
// refused ("insufficient funds"), the bot live but never in a race.
func TestLaneMustAffordItsTx(t *testing.T) {
	if got := laneNeedWei(900_000, 5_000_000, 20_000_000_000).String(); got != "18018000000000000" {
		t.Fatalf("need %s wei, hand 0.018018 ETH", got)
	}
	bot, lane := key(t, anvil0), key(t, anvil1)
	fc := func(laneWei string) *fakeChain {
		return &fakeChain{code: "0x6080", bot: bot.Address(), allowed: map[[20]byte]bool{lane.Address(): true},
			wei: map[[20]byte]string{bot.Address(): "0x2386f26fc10000", lane.Address(): laneWei}}
	}
	g := liveGate{confirm: "base", chain: "base", cfg: w6(), contract: [20]byte{0xcc}, bot: bot, lanes: []*signer.Signer{lane}, minGasETH: 0.005,
		laneGas: 900_000, tipCapWei: 20_000_000_000, baseFee: 5_000_000}
	bad := checkLive(context.Background(), fc("0x2aa1efb94e0000"), g) // 0.012 ETH (the runbook's funding)
	if len(bad) != 1 || !strings.Contains(bad[0], "0.01802") {
		t.Fatalf("a lane that cannot park one tx must be refused, with the amount: %v", bad)
	}
	if bad := checkLive(context.Background(), fc("0x470de4df820000"), g); len(bad) != 0 { // 0.02 ETH
		t.Fatalf("0.02 ETH parks one tx: %v", bad)
	}
	// how many borrowers a waiting batch may have on that balance: 0.02 ETH -> 1, 0.03 ETH -> 3 (1.5x headroom)
	if n := laneBatchMax(big.NewInt(20_000_000_000_000_000), 600_000, 150_000, 5_000_000, 20_000_000_000); n != 1 {
		t.Fatalf("0.02 ETH: %d", n)
	}
	if n := laneBatchMax(big.NewInt(30_000_000_000_000_000), 600_000, 150_000, 5_000_000, 20_000_000_000); n != 3 {
		t.Fatalf("0.03 ETH: %d", n)
	}
}

// AUDIT A4-5: the block time is measured from the chain (two headers), not taken from a config that said 2 s.
func TestBlockMs(t *testing.T) {
	if ms := blockMs(chain.Header{Number: 1_500, Timestamp: 1_100}, chain.Header{Number: 1_000, Timestamp: 1_000}); ms != 200 {
		t.Fatalf("500 blocks in 100 s = 200 ms, got %d", ms)
	}
	if ms := blockMs(chain.Header{Number: 1_500, Timestamp: 2_000}, chain.Header{Number: 1_000, Timestamp: 1_000}); ms != 2000 {
		t.Fatalf("got %d", ms)
	}
	if blockMs(chain.Header{Number: 5}, chain.Header{Number: 5}) != 0 || blockMs(chain.Header{Number: 9, Timestamp: 1}, chain.Header{Number: 5, Timestamp: 1}) != 0 {
		t.Fatal("no span / no time = unknown (0)")
	}
}

// Preemption journal: a lane normally has ONE tx. After a replacement the sequencer never answered, the pool holds
// the new tx or the old one (same nonce): both hashes must reach the journal and the receipt watcher.
func TestPendingsOfKeepsBothHashesOfAnUnansweredReplacement(t *testing.T) {
	old := validity.Parked{Key: "weak", Nonce: 7, Hash: [32]byte{0xaa}}
	one := pendingsOf(validity.Parked{Key: "strong", Nonce: 7, Hash: [32]byte{0xbb}})
	if len(one) != 1 || one[0].Hash != ([32]byte{0xbb}) || one[0].Nonce != 7 {
		t.Fatalf("a normal lane = one pending tx: %+v", one)
	}
	two := pendingsOf(validity.Parked{Key: "strong", Nonce: 7, Hash: [32]byte{0xbb}, Old: &old})
	if len(two) != 2 || two[0].Hash != ([32]byte{0xbb}) || two[1].Hash != ([32]byte{0xaa}) || two[1].Nonce != 7 {
		t.Fatalf("an unanswered replacement = both hashes: %+v", two)
	}
}

// -m1-now-validity: a "now" validity plan goes to its OWN lanes, never to the waiting lanes; not live = refused.
func TestRouterNowPlans(t *testing.T) {
	n, v, now := &recSender{}, &recSender{}, &recSender{}
	r := router{normal: n, validity: v}
	nowTx := strategy.Tx{Cond: &validity.Cond{Key: "n:x", Now: true}}
	if err := r.Send(context.Background(), "M1", nowTx); !errors.Is(err, errNowOff) || len(v.got)+len(n.got) != 0 {
		t.Fatal("a now plan without now lanes: refused, never on the waiting lanes")
	}
	r.now = now
	_ = r.Send(context.Background(), "M1", nowTx)
	_ = r.Send(context.Background(), "M1", strategy.Tx{Cond: &validity.Cond{Key: "v:x"}})
	if len(now.got) != 1 || len(v.got) != 1 || len(n.got) != 0 {
		t.Fatalf("routing now %d waiting %d normal %d", len(now.got), len(v.got), len(n.got))
	}
}

// -m1-now-validity live: refused without -validity-live, without -now-lane-keys, and when a now lane is the bot or a
// waiting lane (one wallet = one lane class). All checked before any RPC call. Public Anvil test keys only.
func TestSetupLiveNowLaneGuards(t *testing.T) {
	const k0, k1 = "ac0974bec39a17e36ba4a6b4d238ff944bacb478cbed5efcae784d7bf4f2ff80",
		"59c6995e998f97a5a0044966f0945389dc9e86dae88c7a8412f4603b6b78690d"
	key := func(h string) *signer.Signer {
		pk, err := crypto.HexToECDSA(h)
		if err != nil {
			t.Fatal(err)
		}
		return signer.New(pk, 8453)
	}
	file := func(h string) string {
		p := filepath.Join(t.TempDir(), "k")
		if err := os.WriteFile(p, []byte(h), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	base := liveSetup{cfg: &chainconf.Config{Chain: "base", ChainID: 8453}, testBot: key(k0), testLanes: []*signer.Signer{key(k1)},
		validityLive: true, nowLive: true}
	for _, c := range []struct {
		name string
		mod  func(*liveSetup)
		want string
	}{
		{"no -validity-live", func(s *liveSetup) { s.validityLive = false; s.testLanes = nil }, "needs -validity-live"},
		{"no now lanes", func(s *liveSetup) {}, "needs -now-lane-keys"},
		{"now lane = a waiting lane", func(s *liveSetup) { s.nowLaneKeys = file(k1) }, "one wallet = one lane class"},
		{"now lane = the bot", func(s *liveSetup) { s.nowLaneKeys = file(k0) }, "one wallet = one lane class"},
	} {
		s := base
		c.mod(&s)
		if _, err := setupLive(context.Background(), s, context.Background()); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", c.name, err, c.want)
		}
	}
}
