package main

import (
	"context"
	"strings"
	"testing"

	"github.com/dumidu/mev-sim/internal/signer"
	"github.com/dumidu/mev-sim/internal/strategy"
)

// AUDIT A3-2: the REAL W6 profile (config/base_modules_w6.json: gas/day $40 since 2026-11-09) must pass the
// live gates, or the bot refuses to start on day 1.
func TestW6ProfilePassesTheLiveCeilings(t *testing.T) {
	cfg, _, err := m1Config("../../config/base_modules_w6.json", nil, strategy.ModuleConfig{}, true)
	if err != nil {
		t.Fatal(err)
	}
	bot, lane := key(t, anvil0), key(t, anvil1)
	c := &fakeChain{code: "0x6080", bot: bot.Address(), allowed: map[[20]byte]bool{lane.Address(): true},
		wei: map[[20]byte]string{bot.Address(): "0x11c37937e08000", lane.Address(): "0x470de4df820000"}} // 0.005 / 0.02 ETH
	g := liveGate{confirm: "base", chain: "base", cfg: cfg, contract: [20]byte{0xcc}, bot: bot, lanes: []*signer.Signer{lane},
		minGasETH: 0.005, txGas: 900_000}
	if bad := checkLive(context.Background(), c, g); len(bad) != 0 {
		t.Fatalf("the W6 profile must be allowed to go live: %v", bad)
	}
}

// AUDIT A3-3 (EXACT, EIP-1559): a tx is only valid if balance >= gas limit x maxFeePerGas. One liquidation =
// 900,000 gas limit; at the W6 floor tip 15.5 gwei that is 0.01395 ETH BEFORE the base fee. A lane funded
// with 0.012 ETH (W6_DAY1 until 2026-11-10) can never park a tx: the gate must say so at start.
func TestLaneMustAffordOneTx(t *testing.T) {
	bot, lane := key(t, anvil0), key(t, anvil1)
	cfg := w6()
	cfg.BidFloorGwei, cfg.BidCapGwei = 15.5, 20
	mk := func(laneWei string) []string {
		c := &fakeChain{code: "0x6080", bot: bot.Address(), allowed: map[[20]byte]bool{lane.Address(): true},
			wei: map[[20]byte]string{bot.Address(): "0x2386f26fc10000", lane.Address(): laneWei}}
		return checkLive(context.Background(), c, liveGate{confirm: "base", chain: "base", cfg: cfg, contract: [20]byte{0xcc},
			bot: bot, lanes: []*signer.Signer{lane}, minGasETH: 0.005, txGas: 900_000})
	}
	if bad := mk("0x2aa1efb94e0000"); len(bad) != 1 || !strings.Contains(bad[0], "cannot pay for one tx") { // 0.012 ETH
		t.Fatalf("0.012 ETH < 0.01395 ETH: must refuse, got %v", bad)
	}
	if bad := mk("0x470de4df820000"); len(bad) != 0 { // 0.02 ETH
		t.Fatalf("0.02 ETH is enough: %v", bad)
	}
}
