package main

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func TestStagesByHand(t *testing.T) {
	// block ts 1000 s; seen 1000.090 s; queue 2 ms, headers 5 ms, morpho 80 ms, aave 13 ms -> total 100 ms
	seen := time.Unix(1000, 90*int64(time.Millisecond))
	s := stamps{block: 7, ts: 1000, seen: seen,
		dequeued:    seen.Add(2 * time.Millisecond),
		headersDone: seen.Add(7 * time.Millisecond),
		morphoDone:  seen.Add(87 * time.Millisecond),
		decided:     seen.Add(100 * time.Millisecond)}
	if got := s.produced(); got != 90*time.Millisecond {
		t.Fatalf("produced %v", got)
	}
	line := s.line()
	for _, want := range []string{"block 7", "produced->seen 90 ms", "queue 2 ms", "headers 5 ms",
		"morpho+logs 80 ms", "aave 13 ms", "seen->decided 100 ms"} {
		if !strings.Contains(line, want) {
			t.Fatalf("%q missing in %q", want, line)
		}
	}

	var st stageStats
	var buf bytes.Buffer
	st.print(&buf)
	if buf.Len() != 0 {
		t.Fatal("no blocks: print nothing")
	}
	for i := 0; i < 20; i++ { // totals 100 .. 119 ms (only aave grows)
		x := s
		x.decided = s.decided.Add(time.Duration(i) * time.Millisecond)
		st.add(x)
	}
	st.print(&buf)
	out := buf.String()
	// pct() on 100..119: p50 = index round(9.5) = 10 -> 110 ms; p95 = index round(18.05) = 18 -> 118 ms
	for _, want := range []string{"stages over 20 blocks", "p50   110 ms  p95   118 ms  max   119 ms",
		"p50     2 ms  p95     2 ms  max     2 ms"} {
		if !strings.Contains(out, want) {
			t.Fatalf("%q missing in\n%s", want, out)
		}
	}
}
