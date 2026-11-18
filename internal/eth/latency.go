package eth

import (
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

// Response time per endpoint (2026-11-18: round-robin over 7 free providers sent the bot's URGENT calls, the
// M1 quotes, to slow members too: decide p50 1.4-2.5 s on the A1). Shared by every Client. Only answers that
// came back as a JSON-RPC result count (a provider that refuses at once must not look fast).
type latStat struct {
	ewmaUs atomic.Int64 // exponentially weighted mean, microseconds (alpha 1/5)
	n      atomic.Int64
}

var urlLat, labelLat sync.Map // url / provider label -> *latStat

func statOf(m *sync.Map, k string) *latStat {
	v, ok := m.Load(k)
	if !ok {
		v, _ = m.LoadOrStore(k, new(latStat))
	}
	return v.(*latStat)
}

func (s *latStat) add(d time.Duration) {
	us := d.Microseconds()
	if s.n.Add(1) == 1 {
		s.ewmaUs.Store(us)
		return
	}
	for {
		old := s.ewmaUs.Load()
		if s.ewmaUs.CompareAndSwap(old, old+(us-old)/5) {
			return
		}
	}
}

func recordLatency(url string, d time.Duration) {
	statOf(&urlLat, url).add(d)
	statOf(&labelLat, ProviderOf(url)).add(d)
}

// latencyOf: the endpoint's mean answer time; unknown = 1 s (ASSUMED: slower than a healthy free RPC, so an
// unmeasured member is not preferred, but the bulk round-robin measures every member within seconds).
func latencyOf(url string) time.Duration {
	if v, ok := urlLat.Load(url); ok && v.(*latStat).n.Load() > 0 {
		return time.Duration(v.(*latStat).ewmaUs.Load()) * time.Microsecond
	}
	return time.Second
}

// fastestFirst orders urls by mean answer time and rotates among the fast group: every endpoint within 2x of
// the fastest, at most 3 (so the urgent load is spread and no single free tier carries it), then the rest.
func fastestFirst(urls []string, turn uint64) []string {
	out := append([]string(nil), urls...)
	sort.SliceStable(out, func(i, j int) bool { return latencyOf(out[i]) < latencyOf(out[j]) })
	k := 1
	for k < len(out) && k < 3 && latencyOf(out[k]) <= 2*latencyOf(out[0]) {
		k++
	}
	r := int(turn % uint64(k))
	fast := append(append([]string(nil), out[r:k]...), out[:r]...)
	return append(fast, out[k:]...)
}

// ProviderSpeed is one provider's mean answer time (all clients).
type ProviderSpeed struct {
	Name string  `json:"name"`
	Ms   float64 `json:"ms"`
	N    int64   `json:"n"`
}

func ProviderSpeeds() []ProviderSpeed {
	var out []ProviderSpeed
	labelLat.Range(func(k, v any) bool {
		s := v.(*latStat)
		out = append(out, ProviderSpeed{k.(string), float64(s.ewmaUs.Load()) / 1000, s.n.Load()})
		return true
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Ms < out[j].Ms })
	return out
}
