package oracle

import (
	"encoding/hex"
	"testing"

	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/holiman/uint256"
)

// Selectors / topic pinned to fixed hex. Independent sources where we have
// them: tools/base_morpho_deep.py (study 02, used on chain), tools/liq_stage1.py,
// tools/test_liq_stage1.py; the rest is keccak (internal/keccak is tested
// against the standard vectors) and is proven on chain at load: a wrong
// getter makes the oracle "polled", which `liqbot oracles` prints.
func TestSelectorsAndTopic(t *testing.T) {
	want := map[string]struct {
		got []byte
		hex string
	}{
		"price()":                         {SelPrice, "a035b1fe"},       // base_morpho_deep.py
		"BASE_FEED_1()":                   {SelBaseFeed1, "f50a4718"},   // base_morpho_deep.py
		"BASE_FEED_2()":                   {SelBaseFeed2, "dc53858c"},   // base_morpho_deep.py
		"QUOTE_FEED_1()":                  {SelQuoteFeed1, "56095e11"},  // base_morpho_deep.py
		"QUOTE_FEED_2()":                  {SelQuoteFeed2, "acfbd39e"},  // base_morpho_deep.py
		"BASE_VAULT()":                    {SelBaseVault, "eaa2d7b4"},   // market_oracle_check.py
		"aggregator()":                    {SelAggregator, "245a7bfc"},  // base_morpho_deep.py
		"decimals()":                      {SelDecimals, "313ce567"},    // base_morpho_deep.py
		"description()":                   {SelDescription, "7284e416"}, // base_morpho_deep.py
		"symbol()":                        {SelSymbol, "95d89b41"},      // liq_survey_multi.py
		"convertToAssets(uint256)":        {SelConvertToAssets, "07a2d13a"},
		"BASE_CURRENCY_UNIT()":            {SelBaseCurrencyUnit, "8c89b64f"}, // liq_stage1.py
		"latestRoundData()":               {SelLatestRoundData, "feaf968c"},
		"getAssetsPrices(address[])":      {SelGetAssetsPrices, "9d23d9f2"},
		"SCALE_FACTOR()":                  {SelScaleFactor, "ce4b5bbe"},
		"QUOTE_VAULT()":                   {SelQuoteVault, "2e6f20a6"},
		"BASE_VAULT_CONVERSION_SAMPLE()":  {SelBaseVaultSample, "054f7ac0"},
		"QUOTE_VAULT_CONVERSION_SAMPLE()": {SelQuoteVaultSample, "461739d2"},
	}
	for sig, w := range want {
		if h := hex.EncodeToString(w.got); h != w.hex {
			t.Errorf("%s = %s, want %s", sig, h, w.hex)
		}
	}
	// base_morpho_deep.py T_ANSWER, used for study 02 + R2 on real Base logs
	if TopicSecondaryRoundIdUpdated != "0x8d530b9ddc4b318d28fdd4c3a21fcfecece54c1a72a824f262985b99afef009b" { // pycryptodome 2026-10-21
		t.Errorf("SecondaryRoundIdUpdated topic = %s", TopicSecondaryRoundIdUpdated)
	}
	if TopicAnswerUpdated != "0x0559884fd3a460db3073b7fc896cc77986f16e378210ded43186175bf646fc5f" {
		t.Errorf("AnswerUpdated topic = %s", TopicAnswerUpdated)
	}
}

func u(s string) uint256.Int {
	var x uint256.Int
	if err := x.SetFromDecimal(s); err != nil {
		panic(err)
	}
	return x
}

func feed(answer string) *Feed { return &Feed{Answer: u(answer)} }

func TestComputeHandNumbers(t *testing.T) {
	one := u("1")
	cases := []struct {
		name string
		o    Oracle
		want string // "" = reverts
	}{
		{
			// cbXRP (6 dec) / USDC (6 dec), XRP/USD 8 dec, no quote feed:
			// SCALE = 10^(36 + 6 - 6 - 8) = 1e28; XRP = 2.50000000 -> 2.5 USDC per cbXRP = 2.5e36
			"one base feed",
			Oracle{Scale: u("10000000000000000000000000000"), BaseAssets: one, QuoteAssets: one,
				Feeds: [4]*Feed{feed("250000000"), nil, nil, nil}},
			"2500000000000000000000000000000000000",
		},
		{
			// WETH (18) / USDC (6), ETH/USD and USDC/USD (8 dec each):
			// SCALE = 10^(36 + 6 + 8 - 18 - 8) = 1e24; 3000.12345678 / 0.9999 = 3000.4234991299...
			// floor(1e24 * 300012345678 / 99990000) = 3000423499129912991299129912
			"base and quote feed",
			Oracle{Scale: u("1000000000000000000000000"), BaseAssets: one, QuoteAssets: one,
				Feeds: [4]*Feed{feed("300012345678"), nil, feed("99990000"), nil}},
			"3000423499129912991299129912",
		},
		{
			// vault: convertToAssets(sample) = 1.2e18, ETH/USD = 3000e8, SCALE = 1e16
			// 1e16 * 1.2e18 * 3e11 = 3.6e45
			"vault",
			Oracle{Scale: u("10000000000000000"), BaseVault: Addr{1}, BaseAssets: u("1200000000000000000"), QuoteAssets: one,
				Feeds: [4]*Feed{feed("300000000000"), nil, nil, nil}},
			"3600000000000000000000000000000000000000000000",
		},
		{
			"negative answer reverts (ChainlinkDataFeedLib NEGATIVE_ANSWER)",
			Oracle{Scale: u("1"), BaseAssets: one, QuoteAssets: one,
				Feeds: [4]*Feed{{Answer: *new(uint256.Int).Neg(ptr(u("5")))}, nil, nil, nil}},
			"",
		},
		{
			"zero quote answer reverts (mulDiv by 0)",
			Oracle{Scale: u("1"), BaseAssets: one, QuoteAssets: one, Feeds: [4]*Feed{feed("7"), nil, feed("0"), nil}},
			"",
		},
		{
			"checked multiply overflow reverts",
			Oracle{Scale: u("1"), BaseAssets: *new(uint256.Int).Lsh(&one, 200), QuoteAssets: one,
				Feeds: [4]*Feed{{Answer: *new(uint256.Int).Lsh(&one, 100)}, nil, nil, nil}},
			"",
		},
		{
			"mulDiv result above 2^256 reverts",
			Oracle{Scale: *new(uint256.Int).Lsh(&one, 200), BaseAssets: *new(uint256.Int).Lsh(&one, 100), QuoteAssets: one},
			"",
		},
		{
			"vault read failed",
			Oracle{Scale: u("1"), BaseAssets: one, QuoteAssets: one, VaultFailed: true},
			"",
		},
		{
			"polled oracle = price() as read",
			Oracle{Kind: KindPolled, Polled: u("123"), PolledOK: true},
			"123",
		},
	}
	for _, c := range cases {
		p, ok := c.o.Compute()
		switch {
		case c.want == "" && ok:
			t.Errorf("%s: got %s, want revert", c.name, p.Dec())
		case c.want != "" && (!ok || p.Dec() != c.want):
			t.Errorf("%s: got %s ok=%v, want %s", c.name, p.Dec(), ok, c.want)
		}
	}
}

func answerLog(agg Addr, answer *uint256.Int, updatedAt uint64) eth.Log {
	a := answer.Bytes32()
	d := new(uint256.Int).SetUint64(updatedAt).Bytes32()
	return eth.Log{Address: agg.String(), Topics: []string{TopicAnswerUpdated, eth.Hex(a[:]),
		"0x0000000000000000000000000000000000000000000000000000000000000007"}, Data: d[:]}
}

func TestApplyLogRevertAndPolling(t *testing.T) {
	s := NewState()
	agg := Addr{0xaa}
	f := &Feed{Proxy: Addr{0xf1}, Aggregator: agg, Mode: FeedEvent, Answer: u("250000000"), Decimals: 8}
	s.AddFeed(f)
	o := &Oracle{Addr: Addr{0x01}, Scale: u("10000000000000000000000000000"), BaseAssets: u("1"), QuoteAssets: u("1"),
		Feeds: [4]*Feed{f, nil, nil, nil}}
	s.AddOracle(o)
	if o.Price.Dec() != "2500000000000000000000000000000000000" || !o.OK {
		t.Fatalf("load price %s", o.Price.Dec())
	}

	// block 10: XRP 2.50 -> 2.5125 (+0.5%)
	s.BeginBlock(10)
	ups, err := s.ApplyLog(answerLog(agg, ptr(u("251250000")), 1700000000))
	if err != nil || len(ups) != 1 || ups[0].Old.Dec() != "250000000" || ups[0].New.Dec() != "251250000" {
		t.Fatalf("ApplyLog: %v %+v", err, ups)
	}
	// logs of another contract / another event are ignored
	if ups, _ := s.ApplyLog(answerLog(Addr{0xbb}, ptr(u("1")), 1)); len(ups) != 0 {
		t.Fatal("log of an unknown aggregator applied")
	}
	changed := s.EndBlock(10)
	if len(changed) != 1 || o.Price.Dec() != "2512500000000000000000000000000000000" || f.UpdatedAt != 1700000000 {
		t.Fatalf("after block 10: %d changed, price %s", len(changed), o.Price.Dec())
	}

	// block 11: negative answer -> price() reverts
	s.BeginBlock(11)
	if _, err := s.ApplyLog(answerLog(agg, new(uint256.Int).Neg(ptr(u("1"))), 1700000002)); err != nil {
		t.Fatal(err)
	}
	if ch := s.EndBlock(11); len(ch) != 1 || o.OK {
		t.Fatalf("negative answer: ok=%v", o.OK)
	}

	// reorg: undo 11 then 10 -> back to the load price
	s.Revert(11)
	if !o.OK || o.Price.Dec() != "2512500000000000000000000000000000000" {
		t.Fatalf("after revert 11: %s ok=%v", o.Price.Dec(), o.OK)
	}
	s.Revert(10)
	if o.Price.Dec() != "2500000000000000000000000000000000000" || f.UpdatedAt != 0 {
		t.Fatalf("after revert 10: %s", o.Price.Dec())
	}

	// switching to polling: no longer followed by events
	s.SetPolled(f)
	if len(s.Aggregators()) != 0 || f.Mode != FeedPolled {
		t.Fatal("SetPolled kept the aggregator")
	}
	s.BeginBlock(12)
	s.SetFeed(f, u("260000000"), 5, false)
	s.EndBlock(12)
	if o.Price.Dec() != "2600000000000000000000000000000000000" {
		t.Fatalf("polled feed: %s", o.Price.Dec())
	}

	// vault + aave values are journaled too
	v := &Oracle{Addr: Addr{0x02}, Scale: u("1"), BaseVault: Addr{9}, BaseAssets: u("10"), QuoteAssets: u("1")}
	s.AddOracle(v)
	s.BeginBlock(13)
	s.SetVaults(v, u("11"), u("1"), false)
	s.SetAave(Addr{7}, u("100000000"))
	s.EndBlock(13)
	if v.Price.Dec() != "11" || s.Aave[Addr{7}].Dec() != "100000000" {
		t.Fatalf("vault %s", v.Price.Dec())
	}
	s.Revert(13)
	if v.Price.Dec() != "10" || s.Aave[Addr{7}] != nil {
		t.Fatalf("vault after revert %s, aave %v", v.Price.Dec(), s.Aave[Addr{7}])
	}
}

func ptr(x uint256.Int) *uint256.Int { return &x }

func TestABIHelpers(t *testing.T) {
	// getAssetsPrices([0x..01, 0x..02]) = selector | 0x20 | 2 | a | b
	call := GetAssetsPricesCall([]Addr{{19: 1}, {19: 2}})
	want := "9d23d9f2" +
		"0000000000000000000000000000000000000000000000000000000000000020" +
		"0000000000000000000000000000000000000000000000000000000000000002" +
		"0000000000000000000000000000000000000000000000000000000000000001" +
		"0000000000000000000000000000000000000000000000000000000000000002"
	if hex.EncodeToString(call) != want {
		t.Fatalf("GetAssetsPricesCall = %x", call)
	}
	arr, err := ParseUintArray(call[4:], 2)
	if err != nil || arr[0].Uint64() != 1 || arr[1].Uint64() != 2 {
		t.Fatalf("ParseUintArray: %v %v", arr, err)
	}
	if all, err := ParseUintArray(call[4:], -1); err != nil || len(all) != 2 {
		t.Fatalf("ParseUintArray any: %v %v", all, err)
	}
	if _, err := ParseUintArray(call[4:], 3); err == nil {
		t.Fatal("wrong length accepted")
	}
	// ABI string "cbXRP" and bytes32 "MKR"
	str, _ := hex.DecodeString("0000000000000000000000000000000000000000000000000000000000000020" +
		"0000000000000000000000000000000000000000000000000000000000000005" +
		"6362585250000000000000000000000000000000000000000000000000000000")
	if s := ParseString(str); s != "cbXRP" {
		t.Fatalf("ParseString = %q", s)
	}
	b32, _ := hex.DecodeString("4d4b520000000000000000000000000000000000000000000000000000000000")
	if s := ParseString(b32); s != "MKR" {
		t.Fatalf("ParseString bytes32 = %q", s)
	}
	if _, err := AddrWord(b32); err == nil {
		t.Fatal("AddrWord accepted a non-address word")
	}
}

// W5.1c: a pending answer (Flashblock) gives the new price of every oracle reading the feed, and leaves
// the state untouched. Same hand numbers as above: SCALE 1e28, XRP 2.50 -> 2.5e36; 2.40 -> 2.4e36.
func TestPreviewAnswer(t *testing.T) {
	s := NewState()
	agg := Addr{0xaa}
	f := &Feed{Proxy: Addr{0xf1}, Aggregator: agg, Mode: FeedEvent, Answer: u("250000000"), Decimals: 8}
	s.AddFeed(f)
	o := &Oracle{Addr: Addr{0x01}, Scale: u("10000000000000000000000000000"), BaseAssets: u("1"), QuoteAssets: u("1"),
		Feeds: [4]*Feed{f, nil, nil, nil}}
	inv := &Oracle{Addr: Addr{0x02}, Scale: u("10000000000000000000000000000"), BaseAssets: u("1"), QuoteAssets: u("1"),
		Feeds: [4]*Feed{nil, nil, f, nil}} // the same feed as QUOTE: USDC per... inverse direction
	s.AddOracle(o)
	s.AddOracle(inv)
	p := s.PreviewAnswer(agg, u("240000000"))
	po, pi := p[o], p[inv] // map values are not addressable: copy
	if len(p) != 2 || po.Old.Dec() != "2500000000000000000000000000000000000" || po.New.Dec() != "2400000000000000000000000000000000000" || !po.OK {
		t.Fatalf("preview %+v", po)
	}
	// inverse: floor(1e28 / 2.4e8) = 41666666666666666666
	if pi.New.Dec() != "41666666666666666666" {
		t.Fatalf("inverse %s", pi.New.Dec())
	}
	if f.Answer.Dec() != "250000000" || o.Price.Dec() != "2500000000000000000000000000000000000" {
		t.Fatal("PreviewAnswer must not change the state")
	}
	if len(s.PreviewAnswer(agg, u("250000000"))) != 0 {
		t.Fatal("same answer = no change")
	}
	if s.PreviewAnswer(Addr{0xbb}, u("1")) != nil {
		t.Fatal("unknown aggregator")
	}
	neg := s.PreviewAnswer(agg, *new(uint256.Int).Neg(ptr(u("1"))))
	if pr, ok := neg[o]; !ok || pr.OK {
		t.Fatal("a negative pending answer makes price() revert")
	}
	agg2, ans, at, ok, err := ParseAnswerUpdated(answerLog(agg, ptr(u("240000000")), 1700000000))
	if err != nil || !ok || agg2 != agg || ans.Dec() != "240000000" || at != 1700000000 {
		t.Fatalf("parse: %v %v %v %s %d", err, ok, agg2, ans.Dec(), at)
	}
}
