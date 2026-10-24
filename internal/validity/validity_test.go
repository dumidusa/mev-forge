package validity

import (
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"

	"github.com/dumidu/mev-sim/internal/oracle"
	"github.com/dumidu/mev-sim/internal/protocols/morpho"
	"github.com/holiman/uint256"
)

func dec(s string) *uint256.Int {
	x, err := uint256.FromDecimal(s)
	if err != nil {
		panic(err)
	}
	return x
}

// Slots computed with pycryptodome keccak (2026-10-20), not with Go.
func TestSlots(t *testing.T) {
	var id morpho.ID
	b, _ := hex.DecodeString("9103c3b4e834476c9a62ea009ba2c884ee42e94e6e314a26f04d312434191836")
	copy(id[:], b)
	var user morpho.Addr
	user[19] = 0xab
	if s := MorphoPositionSlot(id, user); s.Hex() != "0x8b8f524c8ec2e4485c1801cc994ae71c55a21faa5f64c7ee88b7f833f0609e4b" {
		t.Errorf("morpho slot %s", s.Hex())
	}
	if s := TransmissionSlot(43, 7); s.Hex() != "0x455b6dea826802a5b6200d61a7810fccbd36f05c878743e3ac0e0e7aff3a46e8" {
		t.Errorf("transmission slot %s", s.Hex())
	}
	if s := TransmissionSlot(5, 123456); s.Hex() != "0xb8b07c2075735709d82c30cd02524df2bdaf0451edf92bb128b9cd883c227e37" {
		t.Errorf("transmission slot %s", s.Hex())
	}
}

func TestWordsAndMask(t *testing.T) {
	p := morpho.Position{BorrowShares: *uint256.NewInt(5), Collateral: *uint256.NewInt(7)}
	w := MorphoPositionWord(&p)
	var want uint256.Int
	want.Lsh(uint256.NewInt(7), 128)
	want.Or(&want, uint256.NewInt(5))
	if !w.Eq(&want) {
		t.Errorf("position word %s", w.Hex())
	}
	// transmission word: | ts2 32 | ts1 32 | answer 192 |
	var word, x uint256.Int
	x.Lsh(uint256.NewInt(1_760_000_000), 224)
	word.Or(&x, uint256.NewInt(3500e8))
	if a, ok := AnswerOf(&word); !ok || a.Uint64() != 3500e8 {
		t.Errorf("answer %v %v", a, ok)
	}
	neg := new(uint256.Int).Lsh(uint256.NewInt(1), 191) // int192 sign bit
	if _, ok := AnswerOf(neg); ok {
		t.Error("negative answer must not be ok")
	}
	if AnswerMask.Hex() != "0x"+strings.Repeat("f", 48) {
		t.Errorf("mask %s", AnswerMask.Hex())
	}
}

// Hand-computed in Python with Solidity integer math: 1 unit (18 dec)
// collateral, 3000 USDC debt, LLTV 86%, price = 1e16 * answer (8 dec).
// Liquidatable iff answer <= 348837209399 ($3488.37 = 3000 / 0.86).
func testPosition() (*oracle.Oracle, *morpho.Position, *morpho.Market) {
	m := &morpho.Market{}
	m.Params.LLTV = *dec("860000000000000000")
	m.TotalBorrowAssets = *dec("1000000000000")
	m.TotalBorrowShares = *dec("1000000000123456789")
	p := &morpho.Position{Collateral: *dec("1000000000000000000"), BorrowShares: *dec("3000000000000000")}
	o := &oracle.Oracle{Kind: oracle.KindChainlinkV2, Scale: *uint256.NewInt(1e16), BaseAssets: *uint256.NewInt(1), QuoteAssets: *uint256.NewInt(1)}
	o.Feeds[0] = &oracle.Feed{Answer: *uint256.NewInt(3500e8)}
	return o, p, m
}

func TestFindTriggerBaseFeed(t *testing.T) {
	o, p, m := testPosition()
	tr, err := FindTrigger(o, 0, p, m)
	if err != nil || tr.AlreadyIn || !tr.Below || tr.Answer.Uint64() != 348837209399 {
		t.Fatalf("trigger %+v %v", tr, err)
	}
	o.Feeds[0].Answer = *uint256.NewInt(3480e8) // already below X
	if tr, _ := FindTrigger(o, 0, p, m); !tr.AlreadyIn {
		t.Error("unhealthy now -> AlreadyIn")
	}
}

// USDC/USD quote feed rising: price = 1e24 * 3500e8 / q. Liquidatable iff
// q >= 100333334 (Python).
func TestFindTriggerQuoteFeed(t *testing.T) {
	o, p, m := testPosition()
	o.Scale = *dec("1000000000000000000000000")
	o.Feeds[2] = &oracle.Feed{Answer: *uint256.NewInt(1e8)}
	tr, err := FindTrigger(o, 2, p, m)
	if err != nil || tr.Below || tr.Answer.Uint64() != 100333334 {
		t.Fatalf("quote trigger %+v %v", tr, err)
	}
}

func TestPlanAndRequest(t *testing.T) {
	o, p, m := testPosition()
	tr, _ := FindTrigger(o, 0, p, m)
	var id morpho.ID
	id[0] = 1
	l := LiquidationPlan{Aggregator: "0x00000000000000000000000000000000000000a9", NextRound: 8, TxSlotBase: 43, Trigger: tr,
		Morpho: "0xbbbbbbbbbb9cc5e90e3b3af64bdaf62c37eeffcb", Market: id, Position: *p, MaxBlock: 1000}
	ps := l.Predicates()
	if len(ps) != 4 || ps[1].Params["op"] != "<=" || ps[1].Params["value"] != "0x5138516537" || ps[0].Params["op"] != ">" ||
		ps[0].Params["value"] != "0x0" || ps[2].Params["mask"] != "" || ps[3].Params["value"] != "0x3e8" {
		t.Fatalf("predicates %+v", ps)
	}
	body, err := Request(1, []byte{0x02, 0xab}, ps)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Method string            `json:"method"`
		Params []json.RawMessage `json:"params"`
	}
	json.Unmarshal(body, &got)
	if got.Method != "base_sendRawTransactionValidity" || string(got.Params[0]) != `"0x02ab"` || !strings.Contains(string(got.Params[1]), `"validity":[{"type":"storage"`) {
		t.Errorf("request %s", body)
	}
	if _, err := Request(1, nil, nil); err == nil {
		t.Error("empty validity must fail")
	}
}
