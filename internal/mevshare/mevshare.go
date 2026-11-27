// Package mevshare builds and sends MEV-Share backrun bundles (track #3 step 3). Verified against the Flashbots
// sources on 2026-11-24 (docs.flashbots.net is blocked in the cloud session, so read from their GitHub repos:
// flashbots/flashbots-docs @ 2026-11-23, flashbots/mev-share specs/bundles/v0.1.md, flashbots/mev-share-client-ts):
//
//	endpoint   https://relay.flashbots.net (client-ts networks.ts + the rate-limit page; one docs page says
//	           rpc.flashbots.net -> a flag) · Sepolia: relay-sepolia.flashbots.net / mev-share-sepolia.flashbots.net
//	method     mev_sendBundle, params [{version "v0.1", inclusion {block, maxBlock} hex,
//	           body [{hash: <hint>}, {tx: <signed>, canRevert: false}], privacy {builders}}]
//	           ONE backrun tx per bundle (since 2025-10-20) · a {hash} bundle may NOT set privacy.hints
//	auth       header X-Flashbots-Signature: <address>:<EIP-191 sig of keccak256(body) as a hex string>
//	payment    "the one that lands is determined by who pays the most" = priority fees + coinbase transfers;
//	           the user gets 90 % of it back by default (MEV-Share node rule) -> our bid is a coinbase transfer
//	limits     mev_sendBundle 1,800 requests / IP / minute
//
// It never decides anything: the caller passes a finished backrun (route, size, bid, minProfit).
package mevshare

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"strings"
	"time"

	"github.com/dumidu/mev-sim/internal/keccak"
)

// SelBackrun = backrun(address,uint256,uint256,uint256,uint256,bytes) of contracts/src/EthBackrun.sol.
var SelBackrun = func() [4]byte {
	h := keccak.Sum256([]byte("backrun(address,uint256,uint256,uint256,uint256,bytes)"))
	return [4]byte{h[0], h[1], h[2], h[3]}
}()

// Hop is one leg of the route: pool, its kind, the token it outputs.
type Hop struct {
	Pool     [20]byte
	V2       bool // Uniswap V2 / Sushi pair; else Uniswap V3 pool
	TokenOut [20]byte
}

// Route packs hops as the contract reads them: pool (20) | flags (1) | tokenOut (20).
func Route(hops []Hop) []byte {
	out := make([]byte, 0, 41*len(hops))
	for _, h := range hops {
		out = append(out, h.Pool[:]...)
		if h.V2 {
			out = append(out, 1)
		} else {
			out = append(out, 0)
		}
		out = append(out, h.TokenOut[:]...)
	}
	return out
}

func word(v *big.Int) []byte {
	var w [32]byte
	if v != nil {
		v.FillBytes(w[:])
	}
	return w[:]
}

// Calldata hand-encodes backrun(token, amountIn, minProfit, bid, maxBlock, route) (no reflection ABI: guidelines
// §1 Go). Values must fit 256 bits (the caller's amounts are uint256 already).
func Calldata(token [20]byte, amountIn, minProfit, bid *big.Int, maxBlock uint64, route []byte) []byte {
	out := make([]byte, 0, 4+32*7+len(route)+32)
	out = append(out, SelBackrun[:]...)
	var t [32]byte
	copy(t[12:], token[:])
	out = append(out, t[:]...)
	out = append(out, word(amountIn)...)
	out = append(out, word(minProfit)...)
	out = append(out, word(bid)...)
	out = append(out, word(new(big.Int).SetUint64(maxBlock))...)
	out = append(out, word(big.NewInt(6*32))...) // offset of the bytes argument
	out = append(out, word(big.NewInt(int64(len(route))))...)
	out = append(out, route...)
	if pad := len(route) % 32; pad != 0 {
		out = append(out, make([]byte, 32-pad)...)
	}
	return out
}

type inclusion struct {
	Block    string `json:"block"`
	MaxBlock string `json:"maxBlock,omitempty"`
}

type bodyItem struct {
	Hash      string `json:"hash,omitempty"`
	Tx        string `json:"tx,omitempty"`
	CanRevert *bool  `json:"canRevert,omitempty"`
}

type privacy struct {
	Builders []string `json:"builders,omitempty"`
}

type params struct {
	Version   string     `json:"version"`
	Inclusion inclusion  `json:"inclusion"`
	Body      []bodyItem `json:"body"`
	Privacy   *privacy   `json:"privacy,omitempty"`
}

type request struct {
	JSONRPC string   `json:"jsonrpc"`
	ID      int      `json:"id"`
	Method  string   `json:"method"`
	Params  []params `json:"params"`
}

// Body is the exact JSON request for one backrun of hint `hintHash` by our signed tx, valid in blocks
// [block, maxBlock]. Deterministic (struct field order), so the signed bytes are the sent bytes.
func Body(hintHash string, signedTx []byte, block, maxBlock uint64, builders []string) ([]byte, error) {
	if !strings.HasPrefix(hintHash, "0x") || len(hintHash) != 66 {
		return nil, fmt.Errorf("mevshare: bad hint hash %q", hintHash)
	}
	if len(signedTx) == 0 || maxBlock < block {
		return nil, errors.New("mevshare: empty tx or maxBlock < block")
	}
	no := false
	p := params{Version: "v0.1", Inclusion: inclusion{Block: qty(block)},
		Body: []bodyItem{{Hash: strings.ToLower(hintHash)}, {Tx: "0x" + hex.EncodeToString(signedTx), CanRevert: &no}}}
	if maxBlock > block {
		p.Inclusion.MaxBlock = qty(maxBlock)
	}
	if len(builders) > 0 {
		p.Privacy = &privacy{Builders: builders}
	}
	return json.Marshal(request{JSONRPC: "2.0", ID: 1, Method: "mev_sendBundle", Params: []params{p}})
}

func qty(n uint64) string { return fmt.Sprintf("0x%x", n) }

// Authorizer signs a request body (signer.Signer.FlashbotsAuth).
type Authorizer interface {
	FlashbotsAuth(body []byte) (string, error)
}

// Client posts bundles to one relay over a warm keep-alive connection.
type Client struct {
	URL  string
	Auth Authorizer
	HTTP *http.Client
}

// NewClient: a 2 s timeout per send (a bundle late by seconds is useless anyway).
func NewClient(url string, auth Authorizer) *Client {
	return &Client{URL: url, Auth: auth, HTTP: &http.Client{Timeout: 2 * time.Second,
		Transport: &http.Transport{MaxIdleConns: 4, IdleConnTimeout: 90 * time.Second, ForceAttemptHTTP2: true}}}
}

// ErrRelay is a JSON-RPC error from the relay (the message is the relay's own; it never contains our key).
type ErrRelay struct{ Msg string }

func (e ErrRelay) Error() string { return "mevshare relay: " + e.Msg }

// Send posts one body and returns the bundle hash.
func (c *Client) Send(ctx context.Context, body []byte) (string, error) {
	sig, err := c.Auth.FlashbotsAuth(body)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", c.URL, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Flashbots-Signature", sig)
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return "", fmt.Errorf("mevshare: post: %w", unwrapURL(err))
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	return parseResponse(resp.StatusCode, raw)
}

// parseResponse: {"result":{"bundleHash":"0x.."}} (JSON-RPC) or the spec's bare {"bundleHash":"0x.."}. Pure: tested.
func parseResponse(status int, raw []byte) (string, error) {
	var r struct {
		Result *struct {
			BundleHash string `json:"bundleHash"`
		} `json:"result"`
		BundleHash string `json:"bundleHash"`
		Error      *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return "", fmt.Errorf("mevshare: HTTP %d, not JSON (%d bytes)", status, len(raw))
	}
	switch {
	case r.Error != nil:
		return "", ErrRelay{Msg: fmt.Sprintf("%d %s", r.Error.Code, r.Error.Message)}
	case r.Result != nil && r.Result.BundleHash != "":
		return r.Result.BundleHash, nil
	case r.BundleHash != "":
		return r.BundleHash, nil
	case status >= 300:
		return "", fmt.Errorf("mevshare: HTTP %d", status)
	}
	return "", errors.New("mevshare: no bundleHash in the answer")
}

// unwrapURL drops the URL net/http quotes in errors (keep logs free of endpoints, guidelines §5).
func unwrapURL(err error) error {
	type unwrapper interface{ Unwrap() error }
	if u, ok := err.(unwrapper); ok && strings.Contains(err.Error(), "http") {
		if inner := u.Unwrap(); inner != nil {
			return inner
		}
	}
	return err
}

// SimResult is mev_simBundle's answer (flashbots-docs rpc-endpoint.mdx + debugging.mdx, read 2026-11-27).
type SimResult struct {
	Success     bool
	Error       string
	StateBlock  uint64
	Profit      *big.Int // coinbase profit after the user's refund (wei)
	MevGasPrice *big.Int // profit / gas used
	GasUsed     uint64
}

// SimBody: mev_simBundle of [the user's landed tx, our tx] on the state of parentBlock (docs: "the block before the
// first transaction lands"). Only signed txs: a {hash} bundle cannot be simulated ("unmatched").
func SimBody(userRaw, ourRaw []byte, block, maxBlock, parentBlock uint64) ([]byte, error) {
	if len(userRaw) == 0 || len(ourRaw) == 0 || maxBlock < block {
		return nil, errors.New("mevshare: sim needs both signed txs and block <= maxBlock")
	}
	no := false
	p := params{Version: "v0.1", Inclusion: inclusion{Block: qty(block)},
		Body: []bodyItem{{Tx: "0x" + hex.EncodeToString(userRaw), CanRevert: &no}, {Tx: "0x" + hex.EncodeToString(ourRaw), CanRevert: &no}}}
	if maxBlock > block {
		p.Inclusion.MaxBlock = qty(maxBlock)
	}
	return json.Marshal(struct {
		JSONRPC string `json:"jsonrpc"`
		ID      int    `json:"id"`
		Method  string `json:"method"`
		Params  []any  `json:"params"`
	}{"2.0", 1, "mev_simBundle", []any{p, map[string]string{"parentBlock": qty(parentBlock)}}})
}

// parseSim: {"result":{success, error?, stateBlock, mevGasPrice, profit, gasUsed}} or a JSON-RPC error. Pure: tested.
func parseSim(raw []byte) (SimResult, error) {
	var r struct {
		Result *struct {
			Success     bool   `json:"success"`
			Error       string `json:"error"`
			StateBlock  string `json:"stateBlock"`
			MevGasPrice string `json:"mevGasPrice"`
			Profit      string `json:"profit"`
			GasUsed     string `json:"gasUsed"`
		} `json:"result"`
		Error *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return SimResult{}, fmt.Errorf("mevshare: sim answer not JSON (%d bytes)", len(raw))
	}
	if r.Error != nil {
		return SimResult{}, ErrRelay{Msg: fmt.Sprintf("%d %s", r.Error.Code, r.Error.Message)}
	}
	if r.Result == nil {
		return SimResult{}, errors.New("mevshare: sim answer has no result")
	}
	hx := func(s string) *big.Int { v, _ := new(big.Int).SetString(strings.TrimPrefix(s, "0x"), 16); return v }
	out := SimResult{Success: r.Result.Success, Error: r.Result.Error, Profit: hx(r.Result.Profit), MevGasPrice: hx(r.Result.MevGasPrice)}
	if v := hx(r.Result.StateBlock); v != nil {
		out.StateBlock = v.Uint64()
	}
	if v := hx(r.Result.GasUsed); v != nil {
		out.GasUsed = v.Uint64()
	}
	return out, nil
}

// Sim posts a SimBody (same auth key as the sends).
func (c *Client) Sim(ctx context.Context, body []byte) (SimResult, error) {
	sig, err := c.Auth.FlashbotsAuth(body)
	if err != nil {
		return SimResult{}, err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", c.URL, bytes.NewReader(body))
	if err != nil {
		return SimResult{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Flashbots-Signature", sig)
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return SimResult{}, fmt.Errorf("mevshare: sim post: %w", unwrapURL(err))
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	return parseSim(raw)
}
