package morpho

import (
	"math/big"
	"testing"

	"github.com/holiman/uint256"
)

func BenchmarkAccruedExact(b *testing.B) {
	m := &Market{LastUpdate: 1000}
	m.TotalSupplyAssets, m.TotalBorrowAssets = *uint256.NewInt(1_000_000_000_000), *uint256.NewInt(950_000_000_000)
	m.TotalBorrowShares = *uint256.NewInt(950_000_000_000_000_000)
	rt := new(big.Int).Quo(big.NewInt(4e16), big.NewInt(365*24*3600))
	for i := 0; i < b.N; i++ {
		_, _ = AccruedExact(m, rt, 1000+3600)
	}
}
