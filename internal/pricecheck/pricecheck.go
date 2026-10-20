// Package pricecheck compares protocol oracle prices with DefiLlama
// (CLAUDE.md rule: exclude any number whose oracle price does not match
// DefiLlama - mock tokens, broken oracles). Same tolerance as Stage 1
// (tools/liq_stage1.py MAX_PRICE_DIFF = 25%).
//
// Network calls only at start and from a background refresh, never per
// decision. Endpoint: GET {URL}/prices/current/{chain}:{addr},... ->
// {"coins": {"base:0x..": {"price": 1.0, "symbol": "USDC", "confidence": 0.99}}}
package pricecheck

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strings"
	"time"
)

// MaxDiff is the allowed relative difference oracle vs DefiLlama (Stage 1: 25%).
const MaxDiff = 0.25

type Addr [20]byte

func (a Addr) key(chain string) string { return chain + ":0x" + hex.EncodeToString(a[:]) }

type Price struct {
	USD        float64
	Symbol     string
	Confidence float64
}

type Client struct {
	URL   string // default https://coins.llama.fi
	Chain string // DefiLlama chain name ("base")
	HTTP  *http.Client
	Batch int // tokens per request (default 80: URL length)
}

func New(chain string) *Client {
	return &Client{URL: "https://coins.llama.fi", Chain: chain, HTTP: &http.Client{Timeout: 15 * time.Second}, Batch: 80}
}

// Current returns today's DefiLlama price of every listed token (missing = not listed).
func (c *Client) Current(ctx context.Context, tokens []Addr) (map[Addr]Price, error) {
	out := map[Addr]Price{}
	batch := c.Batch
	if batch <= 0 {
		batch = 80
	}
	for at := 0; at < len(tokens); at += batch {
		part := tokens[at:min(at+batch, len(tokens))]
		keys := make([]string, len(part))
		for i, t := range part {
			keys[i] = t.key(c.Chain)
		}
		req, err := http.NewRequestWithContext(ctx, "GET", strings.TrimSuffix(c.URL, "/")+"/prices/current/"+strings.Join(keys, ","), nil)
		if err != nil {
			return out, err
		}
		resp, err := c.HTTP.Do(req)
		if err != nil {
			return out, err
		}
		var body struct {
			Coins map[string]struct {
				Price      float64 `json:"price"`
				Symbol     string  `json:"symbol"`
				Confidence float64 `json:"confidence"`
			} `json:"coins"`
		}
		err = json.NewDecoder(resp.Body).Decode(&body)
		resp.Body.Close()
		if resp.StatusCode != 200 {
			return out, fmt.Errorf("defillama HTTP %d", resp.StatusCode)
		}
		if err != nil {
			return out, fmt.Errorf("defillama: %w", err)
		}
		for i, t := range part {
			if v, ok := body.Coins[keys[i]]; ok && v.Price > 0 {
				out[t] = Price{USD: v.Price, Symbol: v.Symbol, Confidence: v.Confidence}
			}
		}
	}
	return out, nil
}

// Verdict is the check of one market's oracle against DefiLlama.
type Verdict struct {
	OK       bool
	Reason   string  // why not OK ("" when OK)
	Implied  float64 // collateral USD implied by the oracle (oracle price x loan USD)
	Llama    float64 // DefiLlama collateral USD
	LoanUSD  float64 // DefiLlama loan-token USD (0 = not listed)
	Distance float64 // |implied / llama - 1|
}

// Check compares a Morpho oracle price (loan units per collateral unit, as
// a float already scaled by token decimals) with DefiLlama.
func Check(collPerLoan float64, coll, loan Price, collListed, loanListed bool) Verdict {
	v := Verdict{LoanUSD: loan.USD, Llama: coll.USD}
	switch {
	case !loanListed:
		v.Reason = "loan token not listed on DefiLlama"
		return v
	case !collListed:
		v.Reason = "collateral not listed on DefiLlama"
		return v
	}
	v.Implied = collPerLoan * loan.USD
	if coll.USD <= 0 || v.Implied <= 0 || math.IsNaN(v.Implied) {
		v.Reason = "no usable price"
		return v
	}
	v.Distance = math.Abs(v.Implied/coll.USD - 1)
	if v.Distance > MaxDiff {
		v.Reason = fmt.Sprintf("oracle $%.6g vs DefiLlama $%.6g (%.0f%% off)", v.Implied, coll.USD, 100*v.Distance)
		return v
	}
	v.OK = true
	return v
}
