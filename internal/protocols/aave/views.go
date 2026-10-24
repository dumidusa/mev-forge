package aave

import (
	"encoding/binary"
	"fmt"

	"github.com/holiman/uint256"
)

// View functions used for the snapshot, the per-block re-read and the
// drift check. Signatures from aave-dao/aave-v3-origin (main, read
// 2026-10-18): IPool.sol, IScaledBalanceToken.sol, IAToken.sol,
// IPoolAddressesProvider.sol. Selectors are checked in views_test.go.
const (
	SigGetReservesList        = "getReservesList()"             // Pool -> address[] (no dropped reserves)
	SigGetReserveData         = "getReserveData(address)"       // Pool -> ReserveDataLegacy (15 static words)
	SigGetUserConfiguration   = "getUserConfiguration(address)" // Pool -> UserConfigurationMap (1 word)
	SigGetUserEMode           = "getUserEMode(address)"         // Pool -> uint256
	SigScaledBalanceOf        = "scaledBalanceOf(address)"      // aToken / variable debt token
	SigScaledTotalSupply      = "scaledTotalSupply()"           // aToken / variable debt token
	SigUnderlyingAssetAddress = "UNDERLYING_ASSET_ADDRESS()"    // aToken / variable debt token
	SigGetPoolConfigurator    = "getPoolConfigurator()"         // PoolAddressesProvider
	SigGetUserAccountData     = "getUserAccountData(address)"   // Pool -> (collateral, debt, availableBorrows, liqThreshold, ltv, healthFactor)

	// eMode (Pool v3.2+): (ltv, liquidationThreshold, liquidationBonus) and the collateral bitmap
	SigGetEModeCollateralConfig = "getEModeCategoryCollateralConfig(uint8)"
	SigGetEModeCollateralBitmap = "getEModeCategoryCollateralBitmap(uint8)"
)

var (
	SelectorGetReservesList        = selector(SigGetReservesList)
	SelectorGetReserveData         = selector(SigGetReserveData)
	SelectorGetUserConfiguration   = selector(SigGetUserConfiguration)
	SelectorGetUserEMode           = selector(SigGetUserEMode)
	SelectorScaledBalanceOf        = selector(SigScaledBalanceOf)
	SelectorScaledTotalSupply      = selector(SigScaledTotalSupply)
	SelectorUnderlyingAssetAddress = selector(SigUnderlyingAssetAddress)
	SelectorGetPoolConfigurator    = selector(SigGetPoolConfigurator)
	SelectorGetUserAccountData     = selector(SigGetUserAccountData)
	SelectorGetEModeConfig         = selector(SigGetEModeCollateralConfig)
	SelectorGetEModeBitmap         = selector(SigGetEModeCollateralBitmap)
)

func withAddr(sel []byte, a Addr) []byte {
	out := make([]byte, 4+32)
	copy(out, sel)
	copy(out[4+12:], a[:])
	return out
}

func ReservesListCall() []byte           { return append([]byte{}, SelectorGetReservesList...) }
func ReserveDataCall(asset Addr) []byte  { return withAddr(SelectorGetReserveData, asset) }
func UserConfigCall(user Addr) []byte    { return withAddr(SelectorGetUserConfiguration, user) }
func UserEModeCall(user Addr) []byte     { return withAddr(SelectorGetUserEMode, user) }
func ScaledBalanceCall(user Addr) []byte { return withAddr(SelectorScaledBalanceOf, user) }
func ScaledTotalSupplyCall() []byte      { return append([]byte{}, SelectorScaledTotalSupply...) }
func UnderlyingCall() []byte             { return append([]byte{}, SelectorUnderlyingAssetAddress...) }
func PoolConfiguratorCall() []byte       { return append([]byte{}, SelectorGetPoolConfigurator...) }
func UserAccountDataCall(u Addr) []byte  { return withAddr(SelectorGetUserAccountData, u) }

func EModeConfigCall(id uint8) []byte { return withUint8(SelectorGetEModeConfig, id) }
func EModeBitmapCall(id uint8) []byte { return withUint8(SelectorGetEModeBitmap, id) }

func withUint8(sel []byte, id uint8) []byte {
	out := append(append([]byte{}, sel...), make([]byte, 32)...)
	out[len(out)-1] = id
	return out
}

// ParseHealthFactor reads healthFactor (word 5, 1e18 = 1.0) from
// getUserAccountData. A user without debt gets type(uint256).max.
func ParseHealthFactor(b []byte) (uint256.Int, error) {
	if len(b) < 6*32 {
		return uint256.Int{}, fmt.Errorf("getUserAccountData: %d bytes", len(b))
	}
	var hf uint256.Int
	hf.SetBytes32(b[5*32 : 6*32])
	return hf, nil
}

// ParseWord decodes a single uint256 answer.
func ParseWord(b []byte) (uint256.Int, error) {
	var x uint256.Int
	if len(b) < 32 {
		return x, fmt.Errorf("answer has %d bytes, want 32", len(b))
	}
	x.SetBytes32(b[:32])
	return x, nil
}

// ParseAddress decodes a single address answer (upper 12 bytes must be 0).
func ParseAddress(b []byte) (Addr, error) {
	var a Addr
	if len(b) < 32 {
		return a, fmt.Errorf("answer has %d bytes, want 32", len(b))
	}
	for _, x := range b[:12] {
		if x != 0 {
			return a, fmt.Errorf("not an address: %x", b[:32])
		}
	}
	copy(a[:], b[12:32])
	return a, nil
}

// ParseEMode decodes getUserEMode (a uint256 that holds a uint8 category).
func ParseEMode(b []byte) (uint8, error) {
	w, err := ParseWord(b)
	if err != nil {
		return 0, err
	}
	if !w.IsUint64() || w.Uint64() > 255 {
		return 0, fmt.Errorf("eMode %s is not a uint8", w.Dec())
	}
	return uint8(w.Uint64()), nil
}

// ParseReservesList decodes address[]: offset, length, then one word each.
func ParseReservesList(b []byte) ([]Addr, error) {
	small := func(at int) (int, error) {
		if at+32 > len(b) {
			return 0, fmt.Errorf("reserves list: answer too short")
		}
		for _, x := range b[at : at+24] {
			if x != 0 {
				return 0, fmt.Errorf("reserves list: bad word at %d", at)
			}
		}
		return int(binary.BigEndian.Uint64(b[at+24 : at+32])), nil
	}
	off, err := small(0)
	if err != nil {
		return nil, err
	}
	n, err := small(off)
	if err != nil {
		return nil, err
	}
	if n > 128 || off+32+32*n > len(b) { // MAX_RESERVES_COUNT = 128 (UserConfiguration bitmap)
		return nil, fmt.Errorf("reserves list: bad length %d", n)
	}
	out := make([]Addr, n)
	for i := range out {
		if out[i], err = ParseAddress(b[off+32+32*i:]); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// ParseReserveData decodes getReserveData (DataTypes.ReserveDataLegacy):
//
//	0 configuration  1 liquidityIndex  2 currentLiquidityRate  3 variableBorrowIndex
//	4 currentVariableBorrowRate  5 currentStableBorrowRate (deprecated)
//	6 lastUpdateTimestamp  7 id  8 aTokenAddress  9 stableDebtTokenAddress (deprecated)
//	10 variableDebtTokenAddress  11..14 strategy, accruedToTreasury, unbacked, isolationModeTotalDebt
func ParseReserveData(b []byte, asset Addr) (Reserve, error) {
	r := Reserve{Asset: asset}
	if len(b) < 15*32 {
		return r, fmt.Errorf("getReserveData: %d bytes, want %d", len(b), 15*32)
	}
	w := func(i int) *uint256.Int { return new(uint256.Int).SetBytes32(b[32*i : 32*i+32]) }
	r.Config = *w(0)
	r.LiquidityIndex, r.LiquidityRate = *w(1), *w(2)
	r.VariableBorrowIndex, r.VariableBorrowRate = *w(3), *w(4)
	ts, id := w(6), w(7)
	if !ts.IsUint64() || !id.IsUint64() || id.Uint64() >= 128 {
		return r, fmt.Errorf("getReserveData: bad timestamp %s or id %s", ts.Dec(), id.Dec())
	}
	r.LastUpdate, r.ID = ts.Uint64(), uint16(id.Uint64())
	var err error
	if r.AToken, err = ParseAddress(b[8*32:]); err != nil {
		return r, err
	}
	if r.VDebt, err = ParseAddress(b[10*32:]); err != nil {
		return r, err
	}
	if r.AToken == (Addr{}) || r.VDebt == (Addr{}) {
		return r, fmt.Errorf("getReserveData %s: zero token address (not a reserve?)", asset)
	}
	return r, nil
}
