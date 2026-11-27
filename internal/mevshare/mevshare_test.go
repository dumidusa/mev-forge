package mevshare

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/dumidu/mev-sim/internal/signer"
	"github.com/ethereum/go-ethereum/accounts"
	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/crypto"
)

// the selector forge prints for contracts/src/EthBackrun.sol (forge inspect ... methodIdentifiers, 2026-11-24)
func TestSelectorMatchesForge(t *testing.T) {
	if hex.EncodeToString(SelBackrun[:]) != "b9eef956" {
		t.Fatalf("selector %x", SelBackrun)
	}
}

func addr(s string) (a [20]byte) { copy(a[:], common.HexToAddress(s).Bytes()); return }

// our hand encoding == go-ethereum's reflection ABI encoder (used here only, never in the hot path)
func TestCalldataMatchesABI(t *testing.T) {
	weth, usdc := addr("0xC02aaA39b223FE8D0A0e5C4F27eAD9083C756Cc2"), addr("0xA0b86991c6218b36c1d19D4a2e9Eb0cE3606eB48")
	route := Route([]Hop{{Pool: addr("0x88e6A0c2dDD26FEEb64F039a2c41296FcB3f5640"), TokenOut: usdc},
		{Pool: addr("0xB4e16d0168e52d35CaCD2c6185b44281Ec28C9Dc"), V2: true, TokenOut: weth}})
	if len(route) != 82 || route[20] != 0 || route[61] != 1 {
		t.Fatalf("route %x", route)
	}
	in, _ := new(big.Int).SetString("10000000000000000000", 10)
	got := Calldata(weth, in, big.NewInt(123), big.NewInt(456), 26_500_000, route)
	j := `[{"name":"backrun","type":"function","inputs":[{"type":"address"},{"type":"uint256"},{"type":"uint256"},{"type":"uint256"},{"type":"uint256"},{"type":"bytes"}]}]`
	a, err := abi.JSON(strings.NewReader(j))
	if err != nil {
		t.Fatal(err)
	}
	want, err := a.Pack("backrun", common.Address(weth), in, big.NewInt(123), big.NewInt(456), big.NewInt(26_500_000), route)
	if err != nil {
		t.Fatal(err)
	}
	if hex.EncodeToString(got) != hex.EncodeToString(want) {
		t.Fatalf("calldata\n got %x\nwant %x", got, want)
	}
	if odd := Calldata(weth, in, big.NewInt(0), big.NewInt(0), 1, route[:41]); len(odd)%32 != 4 { // padded to words
		t.Fatalf("padding: %d", len(odd))
	}
}

// the exact request shape of flashbots-docs rpc-endpoint.mdx (mev_sendBundle example)
func TestBodyShape(t *testing.T) {
	hint := "0x24E6e999b8abf2c4df46e8a02516c0983043039a5a54f89fa87274427ce64798"
	b, err := Body(hint, []byte{0x02, 0xf8}, 0x8b8da8, 0x8b8dab, []string{"flashbots", "beaverbuild.org"})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"jsonrpc":"2.0","id":1,"method":"mev_sendBundle","params":[{"version":"v0.1","inclusion":{"block":"0x8b8da8","maxBlock":"0x8b8dab"},` +
		`"body":[{"hash":"0x24e6e999b8abf2c4df46e8a02516c0983043039a5a54f89fa87274427ce64798"},{"tx":"0x02f8","canRevert":false}],` +
		`"privacy":{"builders":["flashbots","beaverbuild.org"]}}]}`
	if string(b) != want {
		t.Fatalf("body\n got %s\nwant %s", b, want)
	}
	one, _ := Body(hint, []byte{1}, 7, 7, nil)
	if strings.Contains(string(one), "maxBlock") || strings.Contains(string(one), "privacy") {
		t.Fatalf("single block, no builders: %s", one)
	}
	if _, err := Body("0x12", []byte{1}, 1, 1, nil); err == nil {
		t.Fatal("bad hint hash")
	}
	if _, err := Body(hint, []byte{1}, 5, 4, nil); err == nil {
		t.Fatal("maxBlock < block")
	}
}

// the header recovers to our address with the docs' recipe (personal-sign of the keccak HEX string)
func TestFlashbotsAuthRecovers(t *testing.T) {
	s, err := signer.NewRandom(1)
	if err != nil {
		t.Fatal(err)
	}
	body := []byte(`{"jsonrpc":"2.0","id":1}`)
	h, err := s.FlashbotsAuth(body)
	if err != nil {
		t.Fatal(err)
	}
	a, sig, ok := strings.Cut(h, ":")
	sb, _ := hexutil.Decode(sig)
	if !ok || len(sb) != 65 {
		t.Fatalf("header %q", h)
	}
	pub, err := crypto.SigToPub(accounts.TextHash([]byte(crypto.Keccak256Hash(body).Hex())), sb)
	if err != nil || crypto.PubkeyToAddress(*pub).Hex() != a || common.Address(s.Address()).Hex() != a {
		t.Fatalf("recovered %v want %s (%v)", pub, a, err)
	}
}

func TestParseResponse(t *testing.T) {
	if h, err := parseResponse(200, []byte(`{"jsonrpc":"2.0","id":1,"result":{"bundleHash":"0xabc"}}`)); h != "0xabc" || err != nil {
		t.Fatal(h, err)
	}
	if h, err := parseResponse(200, []byte(`{"bundleHash":"0xdef"}`)); h != "0xdef" || err != nil { // the spec's bare form
		t.Fatal(h, err)
	}
	if _, err := parseResponse(200, []byte(`{"error":{"code":-32000,"message":"unable to decode txs"}}`)); err == nil ||
		!strings.Contains(err.Error(), "unable to decode") {
		t.Fatal(err)
	}
	if _, err := parseResponse(429, []byte(`rate limited`)); err == nil {
		t.Fatal("non-JSON")
	}
}

// Send posts the exact body with the signature header to the relay
func TestClientSend(t *testing.T) {
	s, _ := signer.NewRandom(1)
	var gotSig, gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		gotBody, gotSig = string(b), r.Header.Get("X-Flashbots-Signature")
		_ = json.NewEncoder(w).Encode(map[string]any{"result": map[string]string{"bundleHash": "0x77"}})
	}))
	defer srv.Close()
	c := NewClient(srv.URL, s)
	h, err := c.Send(context.Background(), []byte(`{"x":1}`))
	want, _ := s.FlashbotsAuth([]byte(`{"x":1}`))
	if err != nil || h != "0x77" || gotBody != `{"x":1}` || gotSig != want {
		t.Fatalf("h %s err %v body %s sig %s", h, err, gotBody, gotSig)
	}
}

// the docs' mev_simBundle example shape: 2 signed txs + {parentBlock}
func TestSimBodyAndParse(t *testing.T) {
	b, err := SimBody([]byte{1}, []byte{2}, 0x8b8da8, 0x8b8dab, 0x8b8da7)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"jsonrpc":"2.0","id":1,"method":"mev_simBundle","params":[{"version":"v0.1","inclusion":{"block":"0x8b8da8","maxBlock":"0x8b8dab"},` +
		`"body":[{"tx":"0x01","canRevert":false},{"tx":"0x02","canRevert":false}]},{"parentBlock":"0x8b8da7"}]}`
	if string(b) != want {
		t.Fatalf("got  %s\nwant %s", b, want)
	}
	if _, err := SimBody(nil, []byte{2}, 1, 1, 0); err == nil {
		t.Fatal("needs the user tx")
	}
	// the docs' example response
	r, err := parseSim([]byte(`{"result":{"success":true,"stateBlock":"0x8b8da8","mevGasPrice":"0x74c7906005","profit":"0x4bc800904fc000","refundableValue":"0x4bc800904fc000","gasUsed":"0xa620","logs":[{},{}]}}`))
	if err != nil || !r.Success || r.StateBlock != 0x8b8da8 || r.GasUsed != 0xa620 || r.Profit.String() != "21330528000000000" {
		t.Fatalf("%+v %v", r, err)
	}
	r, _ = parseSim([]byte(`{"result":{"success":false,"error":"execution reverted: LowProfit","stateBlock":"0x1"}}`))
	if r.Success || r.Error == "" {
		t.Fatalf("revert: %+v", r)
	}
	if _, err := parseSim([]byte(`{"error":{"code":-32000,"message":"unmatched bundle"}}`)); err == nil {
		t.Fatal("rpc error")
	}
}
