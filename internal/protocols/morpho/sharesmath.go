package morpho

import (
	"errors"

	"github.com/holiman/uint256"
)

// Shares <-> assets, copied from morpho-blue src/libraries/SharesMathLib.sol.
//
// Morpho stores what you owe as SHARES of the market's total debt. Interest
// raises totalBorrowAssets while shares stay the same, so each share is worth
// a little more every block. The virtual amounts stop share-price attacks on
// empty markets.
var (
	virtualShares = uint256.NewInt(1e6)
	virtualAssets = uint256.NewInt(1)
)

var errOverflow = errors.New("morpho math: overflow")

// mulDiv returns x*y/d rounded down or up (MathLib.mulDivDown / mulDivUp).
// Solidity reverts when x*y overflows; we return an error instead.
func mulDiv(x, y, d *uint256.Int, up bool) (*uint256.Int, error) {
	p, overflow := new(uint256.Int).MulOverflow(x, y)
	if overflow || d.IsZero() {
		return nil, errOverflow
	}
	if up {
		dm1 := new(uint256.Int).SubUint64(d, 1)
		if _, of := p.AddOverflow(p, dm1); of {
			return nil, errOverflow
		}
	}
	return p.Div(p, d), nil
}

func ToAssetsUp(shares, totalAssets, totalShares *uint256.Int) (*uint256.Int, error) {
	return mulDiv(shares, new(uint256.Int).Add(totalAssets, virtualAssets), new(uint256.Int).Add(totalShares, virtualShares), true)
}

func ToAssetsDown(shares, totalAssets, totalShares *uint256.Int) (*uint256.Int, error) {
	return mulDiv(shares, new(uint256.Int).Add(totalAssets, virtualAssets), new(uint256.Int).Add(totalShares, virtualShares), false)
}

func ToSharesUp(assets, totalAssets, totalShares *uint256.Int) (*uint256.Int, error) {
	return mulDiv(assets, new(uint256.Int).Add(totalShares, virtualShares), new(uint256.Int).Add(totalAssets, virtualAssets), true)
}

func ToSharesDown(assets, totalAssets, totalShares *uint256.Int) (*uint256.Int, error) {
	return mulDiv(assets, new(uint256.Int).Add(totalShares, virtualShares), new(uint256.Int).Add(totalAssets, virtualAssets), false)
}
