package main

import (
	"context"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dumidu/mev-sim/internal/keccak"
	"github.com/dumidu/mev-sim/internal/protocols/morpho"
	"github.com/dumidu/mev-sim/internal/sender"
	"github.com/dumidu/mev-sim/internal/signer"
	"github.com/dumidu/mev-sim/internal/strategy"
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
