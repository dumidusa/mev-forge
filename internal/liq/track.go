package liq

import "time"

// Flag is one position while it is liquidatable (and a while after, so a
// Liquidate event a few blocks later can still be matched: W2.6).
type Flag[K comparable, H any] struct {
	Key        K
	FirstBlock uint64    // first block whose end state made it liquidatable
	FirstSeen  time.Time // when we decided that (wall clock)
	LastBlock  uint64    // last block it was still liquidatable
	Hit        H         // latest exact result
	Gone       bool      // healthy again, liquidated or closed
	GoneBlock  uint64
}

// Tracker turns "unhealthy at block N" lists into NEW / GONE events.
// Keep is how many blocks a gone flag is remembered.
type Tracker[K comparable, H any] struct {
	Live   map[K]*Flag[K, H]
	gone   map[K]*Flag[K, H]
	Keep   uint64
	Opened int // NEW events so far
}

func NewTracker[K comparable, H any](keep uint64) *Tracker[K, H] {
	return &Tracker[K, H]{Live: map[K]*Flag[K, H]{}, gone: map[K]*Flag[K, H]{}, Keep: keep}
}

// Update records the unhealthy set at the end of `block` and returns the
// flags that opened and closed with it.
func (t *Tracker[K, H]) Update(block uint64, decided time.Time, keys []K, hits []H) (opened, closed []*Flag[K, H]) {
	now := make(map[K]bool, len(keys))
	for i, k := range keys {
		now[k] = true
		if f := t.Live[k]; f != nil {
			f.LastBlock, f.Hit = block, hits[i]
			continue
		}
		f := &Flag[K, H]{Key: k, FirstBlock: block, FirstSeen: decided, LastBlock: block, Hit: hits[i]}
		delete(t.gone, k)
		t.Live[k] = f
		t.Opened++
		opened = append(opened, f)
	}
	for k, f := range t.Live {
		if !now[k] {
			f.Gone, f.GoneBlock = true, block
			delete(t.Live, k)
			t.gone[k] = f
			closed = append(closed, f)
		}
	}
	for k, f := range t.gone {
		if block > f.GoneBlock+t.Keep {
			delete(t.gone, k)
		}
	}
	return opened, closed
}

// Find returns the flag of k (live, or gone within Keep blocks).
func (t *Tracker[K, H]) Find(k K) *Flag[K, H] {
	if f := t.Live[k]; f != nil {
		return f
	}
	return t.gone[k]
}
