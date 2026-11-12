package aave

import (
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/holiman/uint256"
)

type Addr [20]byte

func (a Addr) String() string { return "0x" + hex.EncodeToString(a[:]) }

// ParseAddr reads a 0x address (any case).
func ParseAddr(s string) (Addr, error) {
	var a Addr
	b, err := hex.DecodeString(strings.TrimPrefix(strings.ToLower(s), "0x"))
	if err != nil || len(b) != 20 {
		return a, fmt.Errorf("bad address %q", s)
	}
	copy(a[:], b)
	return a, nil
}

// Reserve is the part of the Pool's ReserveData the bot needs. Indexes and
// rates are ray (1e27). Config is the raw ReserveConfigurationMap word
// (LTV, liquidation threshold, bonus, decimals, flags, caps).
type Reserve struct {
	Asset, AToken, VDebt                Addr
	ID                                  uint16 // bit pair in every user's configuration
	Config                              uint256.Int
	LiquidityIndex, VariableBorrowIndex uint256.Int
	LiquidityRate, VariableBorrowRate   uint256.Int
	LastUpdate                          uint64 // block timestamp of the last index update
}

// Bal is a scaled balance in one reserve (aToken or variable debt token
// units divided by the index; the token's own decimals).
type Bal struct {
	ID     uint16
	Scaled uint256.Int
}

// User is one account on the Pool. Only what decides health is kept:
// scaled aToken balances of reserves it uses as collateral, scaled debt
// of reserves it borrows (both sorted by reserve id), and its eMode.
type User struct {
	Config uint256.Int // UserConfigurationMap: bit 2*id = borrowing, bit 2*id+1 = collateral
	EMode  uint8
	Coll   []Bal
	Debt   []Bal
}

// UserConfiguration.sol: isBorrowing = bit 2*id, isUsingAsCollateral = bit 2*id+1.
func IsBorrowing(cfg *uint256.Int, id uint16) bool  { return bit(cfg, 2*uint(id)) }
func IsCollateral(cfg *uint256.Int, id uint16) bool { return bit(cfg, 2*uint(id)+1) }

// uint256.Int is 4 little-endian uint64 limbs.
func bit(x *uint256.Int, n uint) bool { return n < 256 && x[n/64]>>(n%64)&1 == 1 }

// borrowBits has every even bit set: cfg & borrowBits != 0 means "has debt".
var borrowBits = uint256.Int{0x5555555555555555, 0x5555555555555555, 0x5555555555555555, 0x5555555555555555}

// Borrowing: the user borrows at least one reserve.
func (u *User) Borrowing() bool {
	var x uint256.Int
	return !x.And(&u.Config, &borrowBits).IsZero()
}

func (u *User) clone() *User {
	c := *u
	c.Coll = append([]Bal(nil), u.Coll...)
	c.Debt = append([]Bal(nil), u.Debt...)
	return &c
}

// Equal compares every field exactly.
func (u *User) Equal(o *User) bool {
	same := func(a, b []Bal) bool {
		if len(a) != len(b) {
			return false
		}
		for i := range a {
			if a[i].ID != b[i].ID || !a[i].Scaled.Eq(&b[i].Scaled) {
				return false
			}
		}
		return true
	}
	return u.Config.Eq(&o.Config) && u.EMode == o.EMode && same(u.Coll, o.Coll) && same(u.Debt, o.Debt)
}

func (u *User) String() string {
	f := func(bs []Bal) string {
		var parts []string
		for _, b := range bs {
			parts = append(parts, fmt.Sprintf("%d:%s", b.ID, b.Scaled.Dec()))
		}
		return "[" + strings.Join(parts, " ") + "]"
	}
	return fmt.Sprintf("cfg %s emode %d coll %s debt %s", u.Config.Hex(), u.EMode, f(u.Coll), f(u.Debt))
}

// BuildUser keeps only the balances the configuration says matter.
// scaledA / scaledD give the chain's scaled balance per reserve id.
func BuildUser(cfg uint256.Int, eMode uint8, ids []uint16, scaledA, scaledD func(id uint16) uint256.Int) User {
	u := User{Config: cfg, EMode: eMode}
	sorted := append([]uint16(nil), ids...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	for _, id := range sorted {
		if IsCollateral(&cfg, id) {
			u.Coll = append(u.Coll, Bal{id, scaledA(id)})
		}
		if IsBorrowing(&cfg, id) {
			u.Debt = append(u.Debt, Bal{id, scaledD(id)})
		}
	}
	return u
}

var ErrUnknownReserve = errors.New("aave: unknown reserve")

// State holds every reserve and every user with a non-zero configuration.
// A user missing from the map has no collateral and no debt. One goroutine
// owns it.
type State struct {
	Reserves map[Addr]*Reserve // by underlying asset
	Users    map[Addr]*User

	byToken map[Addr]*Reserve // aToken and variable debt token -> its reserve
	byID    map[uint16]*Reserve
	journal map[uint64]*undo // block number -> how to undo it
	cur     *undo
}

type undo struct {
	reserves map[Addr]*Reserve // nil value = did not exist
	users    map[Addr]*User    // nil value = did not exist
}

func NewState() *State {
	return &State{Reserves: map[Addr]*Reserve{}, Users: map[Addr]*User{}, byToken: map[Addr]*Reserve{},
		byID: map[uint16]*Reserve{}, journal: map[uint64]*undo{}}
}

func (s *State) BeginBlock(n uint64) {
	s.cur = &undo{reserves: map[Addr]*Reserve{}, users: map[Addr]*User{}}
	s.journal[n] = s.cur
}

// Revert undoes block n. Call it for reverted blocks newest first.
func (s *State) Revert(n uint64) {
	u := s.journal[n]
	if u == nil {
		return
	}
	for a, r := range u.reserves {
		if r == nil {
			delete(s.Reserves, a)
		} else {
			s.Reserves[a] = r
		}
	}
	for a, x := range u.users {
		if x == nil {
			delete(s.Users, a)
		} else {
			s.Users[a] = x
		}
	}
	if len(u.reserves) > 0 {
		s.reindex()
	}
	delete(s.journal, n)
}

// Forget drops undo data for blocks older than n.
func (s *State) Forget(n uint64) {
	for b := range s.journal {
		if b < n {
			delete(s.journal, b)
		}
	}
}

func (s *State) reindex() {
	s.byToken, s.byID = map[Addr]*Reserve{}, map[uint16]*Reserve{}
	for _, r := range s.Reserves {
		s.byToken[r.AToken], s.byToken[r.VDebt], s.byID[r.ID] = r, r, r
	}
}

func (s *State) saveReserve(a Addr) {
	if s.cur == nil {
		return
	}
	if _, saved := s.cur.reserves[a]; saved {
		return
	}
	if old, ok := s.Reserves[a]; ok {
		c := *old
		s.cur.reserves[a] = &c
	} else {
		s.cur.reserves[a] = nil
	}
}

// SetReserve stores a reserve read from the chain (journaled).
func (s *State) SetReserve(r Reserve) {
	s.saveReserve(r.Asset)
	if old, ok := s.Reserves[r.Asset]; ok {
		*old = r // keep the pointer: byToken / byID stay valid
	} else {
		s.Reserves[r.Asset] = &r
	}
	s.reindex()
}

// ReplaceReserves makes rs the full reserve list (journaled): reserves not
// in rs are dropped. Ids must be unique.
func (s *State) ReplaceReserves(rs []Reserve) error {
	ids := map[uint16]Addr{}
	keep := map[Addr]bool{}
	for _, r := range rs {
		if other, dup := ids[r.ID]; dup {
			return fmt.Errorf("aave: reserves %s and %s both have id %d", other, r.Asset, r.ID)
		}
		ids[r.ID], keep[r.Asset] = r.Asset, true
	}
	for a := range s.Reserves {
		if !keep[a] {
			s.saveReserve(a)
			delete(s.Reserves, a)
		}
	}
	for _, r := range rs {
		s.saveReserve(r.Asset)
		if old, ok := s.Reserves[r.Asset]; ok {
			*old = r
		} else {
			c := r
			s.Reserves[r.Asset] = &c
		}
	}
	s.reindex()
	return nil
}

// SetUser stores a user read from the chain (journaled). A zero
// configuration means no collateral and no debt: the user is dropped.
func (s *State) SetUser(a Addr, u User) {
	if s.cur != nil {
		if _, saved := s.cur.users[a]; !saved {
			if old, ok := s.Users[a]; ok {
				s.cur.users[a] = old.clone()
			} else {
				s.cur.users[a] = nil
			}
		}
	}
	if u.Config.IsZero() {
		delete(s.Users, a)
		return
	}
	s.Users[a] = &u
}

// ReserveByToken finds the reserve of an aToken or variable debt token.
func (s *State) ReserveByToken(token Addr) *Reserve { return s.byToken[token] }

func (s *State) ReserveByID(id uint16) *Reserve { return s.byID[id] }

// IDs lists the reserve ids, sorted.
func (s *State) IDs() []uint16 {
	out := make([]uint16, 0, len(s.byID))
	for id := range s.byID {
		out = append(out, id)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// ApplyReserveDataUpdated copies the new rates and indexes from the event.
// Every Pool action calls updateState (indexes + lastUpdateTimestamp =
// block.timestamp) before updateInterestRatesAndVirtualBalance emits this
// event (ReserveLogic.sol, read 2026-10-18). The one exception,
// PoolConfigurator's syncRatesState, comes with configurator logs, and the
// syncer re-reads every reserve when it sees those.
func (s *State) ApplyReserveDataUpdated(l eth.Log, blockTime uint64) error {
	if len(l.Topics) < 2 || len(l.Data) < 5*32 {
		return fmt.Errorf("ReserveDataUpdated: short log")
	}
	asset, err := topicAddr(l.Topics[1])
	if err != nil {
		return err
	}
	r, ok := s.Reserves[asset]
	if !ok {
		return fmt.Errorf("%w %s", ErrUnknownReserve, asset)
	}
	s.saveReserve(asset)
	w := func(i int) uint256.Int { var x uint256.Int; x.SetBytes32(l.Data[32*i : 32*i+32]); return x }
	// (liquidityRate, stableBorrowRate (deprecated), variableBorrowRate, liquidityIndex, variableBorrowIndex)
	r.LiquidityRate, r.VariableBorrowRate = w(0), w(2)
	r.LiquidityIndex, r.VariableBorrowIndex = w(3), w(4)
	r.LastUpdate = blockTime
	return nil
}

// userTopics: which topics hold an account whose position the Pool event
// can change (IPool.sol). Callers / liquidators that only move tokens are
// covered by the aToken Transfer they cause.
var userTopics = map[string][]int{
	TopicSupply:                          {2}, // onBehalfOf
	TopicWithdraw:                        {2}, // user
	TopicBorrow:                          {2}, // onBehalfOf
	TopicRepay:                           {2}, // user
	TopicLiquidationCall:                 {3}, // user (borrower)
	TopicReserveUsedAsCollateralEnabled:  {2},
	TopicReserveUsedAsCollateralDisabled: {2},
	TopicUserEModeSet:                    {1},
	TopicDeficitCreated:                  {1},
}

// UserLogTopics is every topic0 that can change an account: the Pool events above plus the tokens' Transfer.
// A restart from the position cache scans exactly these (aavesync.Resume).
func UserLogTopics() []string {
	out := make([]string, 0, len(userTopics)+1)
	for t := range userTopics {
		out = append(out, t)
	}
	sort.Strings(out)
	return append(out, TopicTransfer)
}

// PoolLogUsers lists the accounts a Pool log touches (nil for other logs).
func PoolLogUsers(l eth.Log) []Addr {
	if len(l.Topics) == 0 {
		return nil
	}
	return addrsAt(l.Topics, userTopics[strings.ToLower(l.Topics[0])])
}

// TransferUsers lists from and to of a token Transfer (the zero address of
// a mint or burn is left out).
func TransferUsers(l eth.Log) []Addr {
	if len(l.Topics) < 3 || strings.ToLower(l.Topics[0]) != TopicTransfer {
		return nil
	}
	return addrsAt(l.Topics, []int{1, 2})
}

func addrsAt(topics []string, idx []int) []Addr {
	var out []Addr
	for _, i := range idx {
		if i >= len(topics) {
			continue
		}
		if a, err := topicAddr(topics[i]); err == nil && a != (Addr{}) {
			out = append(out, a)
		}
	}
	return out
}

func topicAddr(t string) (Addr, error) {
	var a Addr
	b, err := hex.DecodeString(strings.TrimPrefix(strings.ToLower(t), "0x"))
	if err != nil || len(b) != 32 {
		return a, fmt.Errorf("bad topic %q", t)
	}
	copy(a[:], b[12:])
	return a, nil
}
