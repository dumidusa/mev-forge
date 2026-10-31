package pnl

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func at(day string, h int) time.Time {
	t, _ := time.Parse("2006-01-02", day)
	return t.Add(time.Duration(h) * time.Hour)
}

// hand-made ledger: market A wins big then reverts, market B wins small; day 3 loses
func rows() []Row {
	return []Row{
		{Time: at("2026-11-03", 1), Module: "M1", Markets: "0xA", Status: "landed", NetCents: 51_226, GasCents: 4, TipCents: 1, L1Cents: 1, ProfitCents: 51_230},
		{Time: at("2026-11-03", 2), Module: "M1", Markets: "0xA", Status: "reverted", NetCents: -3, GasCents: 3, TipCents: 1},
		{Time: at("2026-11-03", 3), Module: "M1", Markets: "0xB", Status: "not-included"},
		{Time: at("2026-11-04", 1), Module: "M1", Markets: "0xB", Status: "landed", NetCents: 998, GasCents: 2, TipCents: -1, ProfitCents: 1_000},
		{Time: at("2026-11-05", 1), Module: "M1", Markets: "0xA", Status: "reverted", NetCents: -5, GasCents: 5, TipCents: 2},
		{Time: at("2026-11-06", 9), Module: "M1", Markets: "0xB", Status: "landed", NetCents: 100, GasCents: 1, ProfitCents: 101},
	}
}

func TestSummarize(t *testing.T) {
	s := Summarize(rows(), time.Time{})
	if strings.Join(s.Days, ",") != "2026-11-03,2026-11-04,2026-11-05,2026-11-06" {
		t.Fatalf("days %v", s.Days)
	}
	if strings.Join(s.Markets, ",") != "0xA,0xB" || s.Market["0xA"].Net != 51_218 || s.Market["0xB"].Net != 1_098 {
		t.Fatalf("markets by NET: %v A %d B %d", s.Markets, s.Market["0xA"].Net, s.Market["0xB"].Net)
	}
	c := s.Cells[[2]string{"2026-11-03", "0xA"}]
	if c.Txs != 2 || c.Landed != 1 || c.Reverted != 1 || c.Net != 51_223 || c.Gas != 7 || c.Tip != 2 || c.L1 != 1 {
		t.Fatalf("day 1 market A: %+v", c)
	}
	if d := s.Day["2026-11-04"]; d.TipUnknown != 1 || d.Tip != 0 || d.Net != 998 {
		t.Fatalf("an unknown tip is counted, not guessed: %+v", d)
	}
	if s.All.Txs != 6 || s.All.Net != 52_316 || s.All.Lost != 1 {
		t.Fatalf("all %+v", s.All)
	}
	if s.Clean != 1 || s.LastDirty != "2026-11-05" {
		t.Fatalf("clean streak after the losing day: %d %s", s.Clean, s.LastDirty)
	}
	if s2 := Summarize(rows(), at("2026-11-04", 0)); s2.All.Txs != 3 || len(s2.Days) != 3 {
		t.Fatalf("since: %+v", s2.All)
	}
	var b bytes.Buffer
	s.Write(&b, nil)
	out := b.String()
	for _, want := range []string{"NET    $512.23", "= ALL", "NET    $523.16", "concentration: one market = 98 %", "clean days in a row (an included tx and NET >= 0): 1 of 14, last losing day 2026-11-05 -> keep the caps", "(+1 ?)"} {
		if !strings.Contains(out, want) {
			t.Errorf("report misses %q:\n%s", want, out)
		}
	}
}

func TestCleanStreakReachesTheGate(t *testing.T) {
	var rs []Row
	start := at("2026-11-01", 12)
	for i := 0; i < 15; i++ {
		if i == 7 {
			continue // a day without txs neither counts nor breaks the streak
		}
		if i == 3 { // a day with only a lost race: no evidence either
			rs = append(rs, Row{Time: start.AddDate(0, 0, i), Markets: "0xA", Status: "not-included"})
			continue
		}
		rs = append(rs, Row{Time: start.AddDate(0, 0, i), Markets: "0xA", Status: "landed", NetCents: 1})
	}
	s := Summarize(rs, time.Time{})
	if s.Clean != 13 || s.LastDirty != "" {
		t.Fatalf("13 clean days (15 - no-tx day - lost-only day): %d", s.Clean)
	}
	rs = append(rs, Row{Time: start.AddDate(0, 0, 15), Markets: "0xA", Status: "landed", NetCents: 1})
	s = Summarize(rs, time.Time{})
	if s.Clean != 14 {
		t.Fatalf("the 14th clean day reaches the gate: %d", s.Clean)
	}
	var b bytes.Buffer
	s.Write(&b, func(m string) string { return "cbBTC/USDC" })
	if !strings.Contains(b.String(), "W6.4 may raise the caps one step") || !strings.Contains(b.String(), "cbBTC/USDC") {
		t.Fatal(b.String())
	}
}

func TestAppendLoadRoundTrip(t *testing.T) {
	p := filepath.Join(t.TempDir(), "data", "pnl_base.csv")
	if rs, err := Load(p); err != nil || rs != nil {
		t.Fatalf("missing ledger = no rows: %v %v", rs, err)
	}
	in := rows()
	if err := Append(p, in[:2]); err != nil {
		t.Fatal(err)
	}
	if err := Append(p, in[2:]); err != nil { // second append: no second header
		t.Fatal(err)
	}
	got, err := Load(p)
	if err != nil || len(got) != len(in) {
		t.Fatalf("round trip: %d rows, %v", len(got), err)
	}
	for i := range in {
		if !got[i].Time.Equal(in[i].Time) || got[i].NetCents != in[i].NetCents || got[i].TipCents != in[i].TipCents || got[i].Status != in[i].Status {
			t.Fatalf("row %d: %+v vs %+v", i, got[i], in[i])
		}
	}
	if _, err := Read(strings.NewReader("a,b\n1,2\n")); err == nil {
		t.Fatal("a foreign file must be refused")
	}
	if _, err := Read(strings.NewReader(strings.Join(header, ",") + "\nbad\n")); err == nil {
		t.Fatal("a broken line must be an error")
	}
}

func TestMarketsOf(t *testing.T) {
	if got := MarketsOf([]string{"0xA:0x1", "0xA:0x2", "0xB:0x3", ""}); got != "0xA 0xB" {
		t.Fatalf("%q", got)
	}
}
