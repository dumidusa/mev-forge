package main

import (
	"fmt"
	"io"
	"time"
)

// Stage timestamps for one head (ENGINEERING_GUIDELINES: timestamp every stage).
//
//	block ts ──produced──► seen ──queue──► dequeued ──headers──► headersDone
//	         ──morpho (incl. the one eth_getLogs)──► morphoDone ──aave──► decided
//
// "decided" = all positions updated for this head. Until the W2.3 detector
// exists that is the last thing the bot does; the detector will add its check
// between morphoDone/aaveDone and decided.
type stamps struct {
	block       uint64
	ts          uint64 // block timestamp, unix seconds
	seen        time.Time
	dequeued    time.Time
	headersDone time.Time
	morphoDone  time.Time
	decided     time.Time
}

// produced -> seen. ESTIMATED: block timestamps have 1 s resolution, so this
// can be off by up to 1 s (and even negative).
func (s stamps) produced() time.Duration { return s.seen.Sub(time.Unix(int64(s.ts), 0)) }

func (s stamps) line() string {
	return fmt.Sprintf("STAGES block %d: seen %s decided %s · produced->seen %s · queue %s · headers %s · morpho+logs %s · aave %s · seen->decided %s",
		s.block, s.seen.Format("15:04:05.000"), s.decided.Format("15:04:05.000"), ms(s.produced()),
		ms(s.dequeued.Sub(s.seen)), ms(s.headersDone.Sub(s.dequeued)), ms(s.morphoDone.Sub(s.headersDone)),
		ms(s.decided.Sub(s.morphoDone)), ms(s.decided.Sub(s.seen)))
}

// stageStats collects every stage over a run and prints p50 / p95 / max at exit.
type stageStats struct {
	produced, queue, headers, morpho, aave, total []time.Duration
}

func (t *stageStats) add(s stamps) {
	t.produced = append(t.produced, s.produced())
	t.queue = append(t.queue, s.dequeued.Sub(s.seen))
	t.headers = append(t.headers, s.headersDone.Sub(s.dequeued))
	t.morpho = append(t.morpho, s.morphoDone.Sub(s.headersDone))
	t.aave = append(t.aave, s.decided.Sub(s.morphoDone))
	t.total = append(t.total, s.decided.Sub(s.seen))
}

func (t *stageStats) print(w io.Writer) {
	if len(t.total) == 0 {
		return
	}
	fmt.Fprintf(w, "stages over %d blocks (OBSERVED; produced->seen ESTIMATED, 1 s timestamps)\n", len(t.total))
	for _, r := range []struct {
		name string
		v    []time.Duration
	}{
		{"  block produced -> seen", t.produced},
		{"  seen -> dequeued (queue)", t.queue},
		{"  headers (reorg check)", t.headers},
		{"  morpho + eth_getLogs", t.morpho},
		{"  aave (+ re-reads)", t.aave},
		{"  seen -> decided (total)", t.total},
	} {
		p50, p95, max := pct(r.v)
		fmt.Fprintf(w, "%-28s p50 %8s  p95 %8s  max %8s\n", r.name, ms(p50), ms(p95), ms(max))
	}
}
