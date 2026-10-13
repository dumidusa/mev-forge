package preliq

import (
	"encoding/hex"
	"fmt"
	"math/big"
	"strings"

	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/dumidu/mev-sim/internal/keccak"
)

// Event signatures (verified against morpho-org/pre-liquidation and
// morpho-org/morpho-blue EventsLib).
const (
	SigCreatePreLiquidation = "CreatePreLiquidation(address,bytes32,(uint256,uint256,uint256,uint256,uint256,address))"
	SigPreLiquidate         = "PreLiquidate(bytes32,address,address,uint256,uint256,uint256)"
	SigSetAuthorization     = "SetAuthorization(address,address,address,bool)"
	SigLiquidate            = "Liquidate(bytes32,address,address,uint256,uint256,uint256,uint256,uint256)"
)

var (
	TopicCreatePreLiquidation = Topic(SigCreatePreLiquidation)
	TopicPreLiquidate         = Topic(SigPreLiquidate)
	TopicSetAuthorization     = Topic(SigSetAuthorization)
	TopicLiquidate            = Topic(SigLiquidate)
)

func Topic(sig string) string {
	h := keccak.Sum256([]byte(sig))
	return eth.Hex(h[:])
}

func Selector(sig string) []byte {
	h := keccak.Sum256([]byte(sig))
	return h[:4]
}

// ---- encoding -------------------------------------------------------------

func addrWord(a string) []byte {
	b, _ := hex.DecodeString(strings.TrimPrefix(strings.ToLower(a), "0x"))
	out := make([]byte, 32)
	copy(out[32-len(b):], b)
	return out
}

// AddrTopic left-pads an address to a 32-byte topic.
func AddrTopic(a string) string { return eth.Hex(addrWord(a)) }

func idWord(id string) []byte {
	b, _ := hex.DecodeString(strings.TrimPrefix(id, "0x"))
	out := make([]byte, 32)
	copy(out[32-len(b):], b)
	return out
}

func call(sig string, words ...[]byte) []byte {
	out := append([]byte{}, Selector(sig)...)
	for _, w := range words {
		out = append(out, w...)
	}
	return out
}

// ---- decoding -------------------------------------------------------------

func wordAt(b []byte, i int) (*big.Int, error) {
	if len(b) < (i+1)*32 {
		return nil, fmt.Errorf("short data: %d bytes, need word %d", len(b), i)
	}
	return new(big.Int).SetBytes(b[i*32 : (i+1)*32]), nil
}

func addrAt(b []byte, i int) (string, error) {
	if len(b) < (i+1)*32 {
		return "", fmt.Errorf("short data: %d bytes, need word %d", len(b), i)
	}
	return "0x" + hex.EncodeToString(b[i*32+12:(i+1)*32]), nil
}

func topicAddr(t string) string {
	if len(t) < 42 {
		return t
	}
	return "0x" + t[len(t)-40:]
}

func words(b []byte, n int) ([]*big.Int, error) {
	out := make([]*big.Int, n)
	for i := range out {
		w, err := wordAt(b, i)
		if err != nil {
			return nil, err
		}
		out[i] = w
	}
	return out, nil
}

// decodeString handles both ABI `string` and old bytes32 symbols (e.g. MKR).
func decodeString(b []byte) string {
	if len(b) == 32 {
		return strings.TrimRight(string(b), "\x00")
	}
	off, err := wordAt(b, 0)
	if err != nil || !off.IsUint64() || off.Uint64()+32 > uint64(len(b)) {
		return "?"
	}
	o := int(off.Uint64())
	n, _ := wordAt(b[o:], 0)
	if n == nil || !n.IsUint64() || uint64(o)+32+n.Uint64() > uint64(len(b)) {
		return "?"
	}
	return string(b[o+32 : o+32+int(n.Uint64())])
}
