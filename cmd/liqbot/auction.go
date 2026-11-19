package main

// Auction-market tracker (2026-11-19). Live A1: 10 cbBTC/USDC liquidations in ONE tx sent to Atlas (FastLane,
// 0x583dcf…) whose FIRST log is SecondaryRoundIdUpdated: the Chainlink SVR auction winner wrote the new price inside
// its own tx (OBSERVED, tx 0xdce50c…). Nobody can win those with a public price, yet our waiting plans in such
// markets held the 2 lanes. Per market we count races won by the auction vs public races; M1's lane priority is
// multiplied by the public share, so auction-owned markets stop blocking the lanes.

import (
	"encoding/json"
	"os"
	"strings"
	"sync"

	"github.com/dumidu/mev-sim/internal/protocols/morpho"
)

const (
	atlasAddr = "0x583dcfef0d240dc80753f0f0b26513fee27d9b77" // FastLane Atlas: the SVR auction winners' tx target (R20, OBSERVED)
	// keccak256("SecondaryRoundIdUpdated(uint32)") (verified with cast keccak, 2026-11-19)
	topicSecondaryRoundIDUpdated = "0x8d530b9ddc4b318d28fdd4c3a21fcfecece54c1a72a824f262985b99afef009b"
)

// isAuctionTx: the winning tx went to Atlas or wrote an SVR secondary round itself.
func isAuctionTx(to string, logTopics0 []string) bool {
	if strings.EqualFold(to, atlasAddr) {
		return true
	}
	for _, t := range logTopics0 {
		if strings.EqualFold(t, topicSecondaryRoundIDUpdated) {
			return true
		}
	}
	return false
}

type auctionStats struct {
	mu    sync.Mutex
	path  string
	Count map[string][2]int `json:"count"` // market id -> [auction wins, all races with a known winner]
	txMkt map[string]morpho.ID
}

func newAuctionStats(path string) *auctionStats {
	a := &auctionStats{path: path, Count: map[string][2]int{}, txMkt: map[string]morpho.ID{}}
	if b, err := os.ReadFile(path); err == nil {
		var saved auctionStats
		if json.Unmarshal(b, &saved) == nil && saved.Count != nil {
			a.Count = saved.Count
		}
	}
	return a
}

// note: the race in `market` was won by tx (the winner's receipt arrives later, in onWinner).
func (a *auctionStats) note(tx string, market morpho.ID) {
	if a == nil || tx == "" {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.txMkt) > 20_000 {
		a.txMkt = map[string]morpho.ID{}
	}
	a.txMkt[strings.ToLower(tx)] = market
}

func (a *auctionStats) onWinner(tx string, auction bool) {
	if a == nil {
		return
	}
	a.mu.Lock()
	m, ok := a.txMkt[strings.ToLower(tx)]
	if ok {
		delete(a.txMkt, strings.ToLower(tx))
		k := m.String()
		c := a.Count[k]
		if auction {
			c[0]++
		}
		c[1]++
		a.Count[k] = c
	}
	var b []byte
	if ok && a.path != "" {
		b, _ = json.Marshal(a)
	}
	a.mu.Unlock()
	if b != nil {
		_ = os.WriteFile(a.path, b, 0o600) // small; survives a restart
	}
}

// weight: the public share of the market's races, (public + 1) / (all + 2) (no data -> not ok = weight 1).
// Hand numbers: 10 auction of 10 -> 1/12 = 0.083 · 0 of 4 -> 5/6 = 0.83 · 1 of 2 -> 2/4 = 0.5.
func (a *auctionStats) weight(market morpho.ID) (float64, bool) {
	if a == nil {
		return 1, false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	c, ok := a.Count[market.String()]
	if !ok || c[1] == 0 {
		return 1, false
	}
	return float64(c[1]-c[0]+1) / float64(c[1]+2), true
}
