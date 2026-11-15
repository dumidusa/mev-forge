package bid

// W6.6 step 4: P(win) of a waiting (validity) plan at our tip. All parked txs of one price update are promoted
// together and ordered by fee per gas, so we win a race iff our tip beats the winner's. Winners bid more on bigger
// liquidations (results/57: $-weighted p50 97 gwei vs 1.8 gwei per liquidation), so the OBSERVED winners' fees are
// kept per GROSS size bucket. A lane is worth NET x closeness x P(win): a big plan we always lose must not hold it
// (results/62: a $115 plan held our 1 lane for 230 blocks, then lost its fee race).

import "sort"

// winEdges: GROSS USD bucket lower edges: [0,5) [5,25) [25,100) [100,500) [500,inf) (ASSUMED: ~5x steps).
var winEdges = []float64{0, 5, 25, 100, 500}

// MinWinRows: a bucket answers only with at least this many observed winners (fewer: the caller keeps its ranking).
const MinWinRows = 5

func winBucket(grossUSD float64) int {
	b := 0
	for i, e := range winEdges {
		if grossUSD >= e {
			b = i
		}
	}
	return b
}

// WinModel holds the observed winners' priority fees per gas, per GROSS bucket. The zero value is empty.
type WinModel struct {
	prio   [5][]uint64
	sorted bool
}

// Add books one observed race: the liquidation's GROSS (USD) and its winner's priority fee per gas (wei).
func (m *WinModel) Add(grossUSD float64, prioWei uint64) {
	b := winBucket(grossUSD)
	m.prio[b] = append(m.prio[b], prioWei)
	m.sorted = false
}

// N is the number of races booked.
func (m *WinModel) N() int {
	n := 0
	for _, p := range m.prio {
		n += len(p)
	}
	return n
}

// P: share of the bucket's winners whose fee per gas is below tipWei (a tie counts half). ok=false: nil model or
// fewer than MinWinRows rows in that bucket. Pure after the last Add (sorts once; not safe for concurrent Add).
func (m *WinModel) P(grossUSD float64, tipWei uint64) (float64, bool) {
	if m == nil {
		return 0, false
	}
	if !m.sorted {
		for _, p := range m.prio {
			sort.Slice(p, func(i, j int) bool { return p[i] < p[j] })
		}
		m.sorted = true
	}
	p := m.prio[winBucket(grossUSD)]
	if len(p) < MinWinRows {
		return 0, false
	}
	below := sort.Search(len(p), func(i int) bool { return p[i] >= tipWei })
	equal := sort.Search(len(p), func(i int) bool { return p[i] > tipWei }) - below
	return (float64(below) + float64(equal)/2) / float64(len(p)), true
}
