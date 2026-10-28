package signer

import (
	"bytes"
	"context"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/accounts/keystore"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/google/uuid"
)

// Anvil / Hardhat test account #0: a PUBLIC key printed by every local devnet, never funded on a real
// chain. Its address is known: 0xf39Fd6e51aad88F6F4ce6aB8827279cffFb92266.
const testKey = "ac0974bec39a17e36ba4a6b4d238ff944bacb478cbed5efcae784d7bf4f2ff80"
const testAddr = "0xf39Fd6e51aad88F6F4ce6aB8827279cffFb92266"

func params() TxParams {
	return TxParams{Nonce: 7, To: [20]byte{0x77}, Data: []byte{0x16, 0x54, 0x5e, 0x5d}, GasLimit: 2_000_000,
		MaxFeePerGas: big.NewInt(50_000_000), MaxPriorityFee: big.NewInt(1_000_000)}
}

func TestSignRecoversOurAddress(t *testing.T) {
	k, _ := crypto.HexToECDSA(testKey)
	s := New(k, 8453)
	if got := s.Address(); "0x"+strings.ToLower(string(bytesHex(got[:]))) != strings.ToLower(testAddr) {
		t.Fatalf("address %x", got)
	}
	raw, hash, err := s.Sign(context.Background(), params())
	if err != nil {
		t.Fatal(err)
	}
	var tx types.Transaction
	if err := tx.UnmarshalBinary(raw); err != nil {
		t.Fatal(err)
	}
	from, err := types.Sender(types.LatestSignerForChainID(big.NewInt(8453)), &tx)
	if err != nil || from.Hex() != testAddr {
		t.Fatalf("signature recovers %s (%v), want %s", from.Hex(), err, testAddr)
	}
	p := params()
	if tx.Type() != types.DynamicFeeTxType || tx.ChainId().Uint64() != 8453 || tx.Nonce() != 7 || *tx.To() != [20]byte{0x77} ||
		tx.Gas() != p.GasLimit || tx.GasTipCap().Cmp(p.MaxPriorityFee) != 0 || tx.GasFeeCap().Cmp(p.MaxFeePerGas) != 0 ||
		!bytes.Equal(tx.Data(), p.Data) || tx.Hash() != hash {
		t.Fatal("decoded tx does not match what we signed")
	}
	raw2, _, _ := s.Sign(context.Background(), params())
	if !bytes.Equal(raw, raw2) {
		t.Fatal("signing must be deterministic (RFC 6979): the same tx gives the same bytes")
	}
	// another chain id = another signature: a Base tx can never be replayed on Ethereum
	other, _, _ := New(k, 1).Sign(context.Background(), params())
	if bytes.Equal(raw, other) {
		t.Fatal("chain id must be part of the signature")
	}
}

func bytesHex(b []byte) []byte {
	const h = "0123456789abcdef"
	out := make([]byte, 0, 2*len(b))
	for _, x := range b {
		out = append(out, h[x>>4], h[x&15])
	}
	return out
}

func TestSignRefusesBadParams(t *testing.T) {
	k, _ := crypto.HexToECDSA(testKey)
	s := New(k, 8453)
	for name, mod := range map[string]func(*TxParams){
		"no gas":            func(p *TxParams) { p.GasLimit = 0 },
		"no fee":            func(p *TxParams) { p.MaxFeePerGas = nil },
		"tip above max fee": func(p *TxParams) { p.MaxPriorityFee = big.NewInt(60_000_000) },
		"contract creation": func(p *TxParams) { p.To = [20]byte{} },
	} {
		p := params()
		mod(&p)
		if _, _, err := s.Sign(context.Background(), p); err == nil {
			t.Errorf("%s: must be refused", name)
		}
	}
	if strings.Contains(s.String(), testKey) || !strings.Contains(s.String(), testAddr) {
		t.Fatal("String shows the address, never the key")
	}
}

func TestLoad(t *testing.T) {
	dir := t.TempDir()
	repo := filepath.Join(dir, "repo")
	_ = os.MkdirAll(repo, 0o755)
	hexFile := filepath.Join(dir, "bot.key")
	if err := os.WriteFile(hexFile, []byte("0x"+testKey+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Load(hexFile, "", repo, 8453)
	if err != nil || s.String() != "signer("+testAddr+")" {
		t.Fatalf("raw hex 0600: %v %v", s, err)
	}
	_ = os.Chmod(hexFile, 0o644)
	if _, err := Load(hexFile, "", repo, 8453); err == nil || !strings.Contains(err.Error(), "chmod 600") {
		t.Fatalf("a world-readable raw key must be refused: %v", err)
	}
	inRepo := filepath.Join(repo, "bot.key")
	_ = os.WriteFile(inRepo, []byte(testKey), 0o600)
	if _, err := Load(inRepo, "", repo, 8453); err != ErrKeyInRepo {
		t.Fatalf("a key inside the repo must be refused: %v", err)
	}
	bad := filepath.Join(dir, "bad.key")
	_ = os.WriteFile(bad, []byte("not a key"), 0o600)
	if _, err := Load(bad, "", repo, 8453); err == nil || strings.Contains(err.Error(), "not a key") {
		t.Fatalf("a bad key file is refused without echoing its content: %v", err)
	}

	// keystore JSON (light scrypt params: test speed only)
	k, _ := crypto.HexToECDSA(testKey)
	ks, err := keystore.EncryptKey(&keystore.Key{Id: uuid.New(), Address: crypto.PubkeyToAddress(k.PublicKey), PrivateKey: k},
		"pw-123", keystore.LightScryptN, keystore.LightScryptP)
	if err != nil {
		t.Fatal(err)
	}
	ksFile := filepath.Join(dir, "bot.json")
	_ = os.WriteFile(ksFile, ks, 0o600)
	t.Setenv("TEST_BOT_PW", "pw-123")
	if s, err := Load(ksFile, "TEST_BOT_PW", repo, 8453); err != nil || s.String() != "signer("+testAddr+")" {
		t.Fatalf("keystore: %v %v", s, err)
	}
	t.Setenv("TEST_BOT_PW", "bad-pw-xyz")
	if _, err := Load(ksFile, "TEST_BOT_PW", repo, 8453); err == nil || strings.Contains(err.Error(), "bad-pw-xyz") {
		t.Fatalf("wrong password: %v", err)
	}
	t.Setenv("TEST_BOT_PW", "")
	if _, err := Load(ksFile, "TEST_BOT_PW", repo, 8453); err == nil {
		t.Fatal("no password env must be refused")
	}
}
