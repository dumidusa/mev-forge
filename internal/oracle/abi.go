// Package oracle keeps the price every tracked Morpho market sees, in
// memory, exact, block by block (W2.1).
//
// A Morpho market reads ONE number: IOracle(oracle).price(), "how many loan
// units 1 collateral unit is worth", scaled by 1e36. Most Base markets use
// MorphoChainlinkOracleV2 (morpho-org/morpho-blue-oracles, read 2026-10-20):
//
//	price = SCALE_FACTOR.mulDiv( baseVault.convertToAssets(BASE_SAMPLE)  * B1 * B2,
//	                             quoteVault.convertToAssets(QUOTE_SAMPLE) * Q1 * Q2 )
//
// B1, B2, Q1, Q2 = latestRoundData().answer of 4 Chainlink feeds (address 0 = 1),
// vault 0 = 1. SCALE_FACTOR and the samples are immutable, so the price only
// moves when a feed answer or a vault rate moves:
//
//	feed  -> its aggregator emits AnswerUpdated  -> we update from the log (no RPC)
//	vault -> rate grows every second            -> re-read each block (one multicall)
//	other oracle (custom, not this formula)      -> price() re-read each block
//
// Our computed price is proven equal to oracle.price() at load and on every
// drift check, so a wrong guess about an oracle can never go unnoticed.
package oracle

import (
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/dumidu/mev-sim/internal/keccak"
	"github.com/holiman/uint256"
)

type Addr [20]byte

func (a Addr) String() string { return "0x" + hex.EncodeToString(a[:]) }
func (a Addr) IsZero() bool   { return a == Addr{} }

func ParseAddr(s string) (Addr, error) {
	var a Addr
	b, err := hex.DecodeString(strings.TrimPrefix(strings.ToLower(s), "0x"))
	if err != nil || len(b) != 20 {
		return a, fmt.Errorf("bad address %q", s)
	}
	copy(a[:], b)
	return a, nil
}

// View functions. Selectors are pinned to fixed hex in abi_test.go.
const (
	SigPrice            = "price()" // IOracle (Morpho), 1e36 scale
	SigBaseVault        = "BASE_VAULT()"
	SigBaseVaultSample  = "BASE_VAULT_CONVERSION_SAMPLE()"
	SigQuoteVault       = "QUOTE_VAULT()"
	SigQuoteVaultSample = "QUOTE_VAULT_CONVERSION_SAMPLE()"
	SigBaseFeed1        = "BASE_FEED_1()"
	SigBaseFeed2        = "BASE_FEED_2()"
	SigQuoteFeed1       = "QUOTE_FEED_1()"
	SigQuoteFeed2       = "QUOTE_FEED_2()"
	SigScaleFactor      = "SCALE_FACTOR()"
	SigAggregator       = "aggregator()"      // Chainlink EACAggregatorProxy -> current aggregator
	SigLatestRoundData  = "latestRoundData()" // (roundId, answer, startedAt, updatedAt, answeredInRound)
	SigDescription      = "description()"     // "XRP / USD"
	SigDecimals         = "decimals()"
	SigSymbol           = "symbol()"
	SigConvertToAssets  = "convertToAssets(uint256)" // ERC-4626
	SigGetAssetsPrices  = "getAssetsPrices(address[])"
	SigBaseCurrencyUnit = "BASE_CURRENCY_UNIT()" // AaveOracle: 1e8 = USD with 8 decimals

	// Chainlink aggregator event (OCR2 aggregators emit it on every transmit):
	// AnswerUpdated(int256 indexed current, uint256 indexed roundId, uint256 updatedAt)
	SigAnswerUpdated = "AnswerUpdated(int256,uint256,uint256)"
)

var (
	SelPrice            = selector(SigPrice)
	SelBaseVault        = selector(SigBaseVault)
	SelBaseVaultSample  = selector(SigBaseVaultSample)
	SelQuoteVault       = selector(SigQuoteVault)
	SelQuoteVaultSample = selector(SigQuoteVaultSample)
	SelBaseFeed1        = selector(SigBaseFeed1)
	SelBaseFeed2        = selector(SigBaseFeed2)
	SelQuoteFeed1       = selector(SigQuoteFeed1)
	SelQuoteFeed2       = selector(SigQuoteFeed2)
	SelScaleFactor      = selector(SigScaleFactor)
	SelAggregator       = selector(SigAggregator)
	SelLatestRoundData  = selector(SigLatestRoundData)
	SelDescription      = selector(SigDescription)
	SelDecimals         = selector(SigDecimals)
	SelSymbol           = selector(SigSymbol)
	SelConvertToAssets  = selector(SigConvertToAssets)
	SelGetAssetsPrices  = selector(SigGetAssetsPrices)
	SelBaseCurrencyUnit = selector(SigBaseCurrencyUnit)

	TopicAnswerUpdated = func() string { h := keccak.Sum256([]byte(SigAnswerUpdated)); return eth.Hex(h[:]) }()

	// Chainlink SVR DualAggregator: the OEV auction winner writes the price inside its own liquidation tx
	// (seen 2026-10-21 as the first log of big cbXRP winners' txs: tools/w4_inspect_tx.py)
	TopicSecondaryRoundIdUpdated = func() string { h := keccak.Sum256([]byte("SecondaryRoundIdUpdated(uint32)")); return eth.Hex(h[:]) }()
)

func selector(sig string) []byte { h := keccak.Sum256([]byte(sig)); return h[:4] }

// ConvertToAssetsCall is convertToAssets(shares).
func ConvertToAssetsCall(shares *uint256.Int) []byte {
	w := shares.Bytes32()
	return append(append([]byte{}, SelConvertToAssets...), w[:]...)
}

// GetAssetsPricesCall is AaveOracle.getAssetsPrices(assets).
func GetAssetsPricesCall(assets []Addr) []byte {
	out := append([]byte{}, SelGetAssetsPrices...)
	out = append(out, word(32)...)
	out = append(out, word(uint64(len(assets)))...)
	for _, a := range assets {
		var w [32]byte
		copy(w[12:], a[:])
		out = append(out, w[:]...)
	}
	return out
}

// ParseUintArray decodes a returned uint256[] (offset, length, items) that
// must have n items (n < 0: any length).
func ParseUintArray(b []byte, n int) ([]uint256.Int, error) {
	if len(b) < 64 {
		return nil, fmt.Errorf("uint256[]: %d bytes", len(b))
	}
	off := new(uint256.Int).SetBytes32(b[:32])
	if !off.IsUint64() || off.Uint64()+32 > uint64(len(b)) {
		return nil, fmt.Errorf("uint256[]: bad offset")
	}
	at := int(off.Uint64())
	cnt := new(uint256.Int).SetBytes32(b[at : at+32])
	if n < 0 && cnt.IsUint64() && cnt.Uint64() <= uint64(len(b)/32) {
		n = int(cnt.Uint64())
	}
	if !cnt.IsUint64() || cnt.Uint64() != uint64(n) || at+32+32*n > len(b) {
		return nil, fmt.Errorf("uint256[]: %s items, want %d", cnt.Dec(), n)
	}
	out := make([]uint256.Int, n)
	for i := range out {
		out[i].SetBytes32(b[at+32+32*i : at+64+32*i])
	}
	return out, nil
}

// Word returns the i-th 32-byte word of b.
func Word(b []byte, i int) (*uint256.Int, error) {
	if len(b) < 32*(i+1) {
		return nil, fmt.Errorf("answer has %d bytes, want word %d", len(b), i)
	}
	return new(uint256.Int).SetBytes32(b[32*i : 32*i+32]), nil
}

// AddrWord decodes an address returned in word 0 (upper 12 bytes must be 0).
func AddrWord(b []byte) (Addr, error) {
	var a Addr
	if len(b) < 32 {
		return a, fmt.Errorf("address: %d bytes", len(b))
	}
	for _, x := range b[:12] {
		if x != 0 {
			return a, fmt.Errorf("address: not an address word")
		}
	}
	copy(a[:], b[12:32])
	return a, nil
}

// ParseString decodes an ABI string answer, or a bytes32 one (old tokens
// like MKR return bytes32 from symbol()).
func ParseString(b []byte) string {
	if len(b) >= 96 {
		off, l := new(uint256.Int).SetBytes32(b[:32]), new(uint256.Int).SetBytes32(b[32:64])
		if off.IsUint64() && off.Uint64() == 32 && l.IsUint64() && 64+l.Uint64() <= uint64(len(b)) {
			return clean(b[64 : 64+l.Uint64()])
		}
	}
	if len(b) == 32 {
		return clean(b)
	}
	return ""
}

func clean(b []byte) string {
	var out []byte
	for _, c := range b {
		if c >= 0x20 && c < 0x7f {
			out = append(out, c)
		}
	}
	return strings.TrimSpace(string(out))
}

func word(n uint64) []byte {
	w := new(uint256.Int).SetUint64(n).Bytes32()
	return w[:]
}
