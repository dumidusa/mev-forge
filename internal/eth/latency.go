package eth

import (
	"os"
	"sort"
	"strconv"
	"strings"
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
	// over-budget providers rank after every provider that still has budget (then by speed)
	sort.SliceStable(out, func(i, j int) bool {
		if oi, oj := overBudget(out[i]), overBudget(out[j]); oi != oj {
			return oj
		}
		return latencyOf(out[i]) < latencyOf(out[j])
	})
	if len(out) > 0 && !overBudget(out[0]) {
		for k := range out { // the fast group never includes an over-budget provider
			if overBudget(out[k]) {
				rest := fastestFirst2(out[:k], turn)
				return append(rest, out[k:]...)
			}
		}
	}
	return fastestFirst2(out, turn)
}

// fastestFirst2: rotate among the fast group of urls already sorted by speed.
func fastestFirst2(out []string, turn uint64) []string {
	if len(out) == 0 {
		return out
	}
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

// ---- daily budgets (2026-11-18): the fast lane sent 45 % of all calls to Alchemy (pace ~148K/day vs ~50K free).
// A provider whose request pace is over its free tier leaves the fast group (it keeps its plain round-robin share).
// Requests per day, ASSUMED from each free tier (override: env RPC_DAILY_BUDGET="Alchemy=45000,dRPC=40000").
var (
	startedAt = time.Now()
	budgets   = map[string]float64{
		"dRPC":       40_000, // 25M CU/month after 2026-12-01 / ~19 CU per request (OBSERVED on its dashboard) / 30, -10 %
		"Alchemy":    45_000, // 30M CU/month / ~20 CU per request / 30, -10 %
		"Chainstack": 90_000, // ~3M requests/month, -10 %
	}
	budgetMinUp = 30 * time.Minute // the first minutes (catch-up after a restart) would look like a huge pace
)

func init() {
	for _, kv := range strings.Split(os.Getenv("RPC_DAILY_BUDGET"), ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(kv), "=")
		if n, err := strconv.ParseFloat(v, 64); ok && err == nil && n > 0 {
			budgets[strings.TrimSpace(k)] = n
		}
	}
}

func providerRequests(label string) int64 {
	if v, ok := providerCalls.Load(label); ok {
		return v.(*atomic.Int64).Load()
	}
	return 0
}

// PacePerDay: this run's requests of a provider scaled to 24 h (0 before budgetMinUp).
func PacePerDay(label string) float64 {
	up := time.Since(startedAt)
	if up < budgetMinUp {
		return 0
	}
	return float64(providerRequests(label)) / up.Seconds() * 86400
}

func overBudget(url string) bool {
	l := ProviderOf(url)
	b, ok := budgets[l]
	return ok && PacePerDay(l) > b
}

// Budgets returns the daily budget per provider label (for the dashboard).
func Budgets() map[string]float64 {
	out := make(map[string]float64, len(budgets))
	for k, v := range budgets {
		out[k] = v
	}
	return out
}
