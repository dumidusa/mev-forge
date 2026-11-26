// Package signer holds the BOT key and signs our transactions (W5.4). It never prints or returns the key:
// String() / Address() show the public address only (guidelines §5).
//
// Key roles (contracts/src/Liquidator.sol: OWNER / BOT are immutables, owner != bot):
//
//	deployer  deploys the contract once; then holds nothing
//	owner     receives every profit in the same tx, can sweep / set allowances; NEVER on the server
//	bot       the only key on the server: may only call the contract (BOT), holds gas money only
//
// So a stolen bot key can only make the contract liquidate with our own guards (minProfit, deadline):
// it cannot move saved money (profits are already at the owner).
//
// The key file lives OUTSIDE the repo. Two forms:
//
//	keystore JSON (geth / `cast wallet new` format), password from an env variable (recommended)
//	raw hex private key (one line), file mode must be 0600 (no one else may read it)
package signer

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strings"

	"github.com/ethereum/go-ethereum/accounts"
	"github.com/ethereum/go-ethereum/accounts/keystore"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
)

// Signer signs EIP-1559 txs for one chain with the bot key.
type Signer struct {
	key     *ecdsa.PrivateKey
	addr    common.Address
	chainID *big.Int
	signer  types.Signer
}

var ErrKeyInRepo = errors.New("signer: the key file is inside the repository folder - move it out (it must never be committed)")

// Load reads the key file. repoRoot (may be "") is refused as a location; passwordEnv names the env
// variable with the keystore password (ignored for a raw hex key).
func Load(path, passwordEnv, repoRoot string, chainID uint64) (*Signer, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if repoRoot != "" {
		root, err := filepath.Abs(repoRoot)
		if err == nil && (abs == root || strings.HasPrefix(abs, root+string(filepath.Separator))) {
			return nil, ErrKeyInRepo
		}
	}
	st, err := os.Stat(abs)
	if err != nil {
		return nil, fmt.Errorf("signer: key file: %w", err)
	}
	b, err := os.ReadFile(abs)
	if err != nil {
		return nil, fmt.Errorf("signer: key file: %w", err)
	}
	var key *ecdsa.PrivateKey
	if json.Valid(b) {
		pw := os.Getenv(passwordEnv)
		if pw == "" {
			return nil, fmt.Errorf("signer: env %s (keystore password) is not set", passwordEnv)
		}
		k, err := keystore.DecryptKey(b, pw)
		if err != nil {
			return nil, errors.New("signer: cannot decrypt the keystore (wrong password?)") // no detail: it may echo input
		}
		key = k.PrivateKey
	} else {
		if st.Mode().Perm()&0o077 != 0 {
			return nil, fmt.Errorf("signer: raw key file %s is readable by others (mode %o): chmod 600 it", abs, st.Mode().Perm())
		}
		k, err := crypto.HexToECDSA(strings.TrimPrefix(strings.TrimSpace(string(b)), "0x"))
		if err != nil {
			return nil, errors.New("signer: the key file is not a valid hex private key") // never echo the content
		}
		key = k
	}
	return New(key, chainID), nil
}

// New wraps an already loaded key (tests, and Load).
func New(key *ecdsa.PrivateKey, chainID uint64) *Signer {
	id := new(big.Int).SetUint64(chainID)
	return &Signer{key: key, addr: crypto.PubkeyToAddress(key.PublicKey), chainID: id, signer: types.LatestSignerForChainID(id)}
}

func (s *Signer) Address() [20]byte { return s.addr }
func (s *Signer) String() string    { return "signer(" + s.addr.Hex() + ")" } // never the key
func (s *Signer) GoString() string  { return s.String() }

// TxParams is everything a signed tx needs besides the calldata.
type TxParams struct {
	Nonce          uint64
	To             [20]byte
	Data           []byte
	GasLimit       uint64
	MaxFeePerGas   *big.Int // base fee cap + tip
	MaxPriorityFee *big.Int // the tip (= the bid on Base: priority fee per gas)
}

// Sign returns the signed EIP-1559 tx (raw bytes for eth_sendRawTransaction) and its hash.
func (s *Signer) Sign(_ context.Context, p TxParams) (raw []byte, hash [32]byte, err error) {
	if p.GasLimit == 0 || p.MaxFeePerGas == nil || p.MaxPriorityFee == nil {
		return nil, hash, errors.New("signer: gas limit and both fee fields are required")
	}
	if p.MaxPriorityFee.Cmp(p.MaxFeePerGas) > 0 {
		return nil, hash, errors.New("signer: priority fee above the max fee")
	}
	if p.To == ([20]byte{}) {
		return nil, hash, errors.New("signer: no recipient (refusing a contract-creation tx)")
	}
	to := common.Address(p.To)
	tx := types.NewTx(&types.DynamicFeeTx{ChainID: s.chainID, Nonce: p.Nonce, GasTipCap: p.MaxPriorityFee,
		GasFeeCap: p.MaxFeePerGas, Gas: p.GasLimit, To: &to, Data: p.Data})
	signed, err := types.SignTx(tx, s.signer, s.key)
	if err != nil {
		return nil, hash, fmt.Errorf("signer: %w", err)
	}
	raw, err = signed.MarshalBinary()
	if err != nil {
		return nil, hash, err
	}
	return raw, signed.Hash(), nil
}

// FlashbotsAuth is the X-Flashbots-Signature header value for a request body: "<address>:<signature>", signature =
// EIP-191 personal-sign of the HEX STRING of keccak256(body) (flashbots-docs rpc-endpoint.mdx, Go example, read
// 2026-11-24; the official mev-share-client-ts does the same: signMessage(id(JSON.stringify(body)))).
func (s *Signer) FlashbotsAuth(body []byte) (string, error) {
	h := crypto.Keccak256Hash(body).Hex()
	sig, err := crypto.Sign(accounts.TextHash([]byte(h)), s.key)
	if err != nil {
		return "", fmt.Errorf("signer: %w", err)
	}
	return s.addr.Hex() + ":" + hexutil.Encode(sig), nil
}

// NewRandom makes a throw-away key (the Flashbots auth key only identifies us for reputation; it holds no funds).
func NewRandom(chainID uint64) (*Signer, error) {
	k, err := crypto.GenerateKey()
	if err != nil {
		return nil, err
	}
	return New(k, chainID), nil
}
