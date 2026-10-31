// Package pnl is the W6.3 money ledger: one CSV row per finished live tx (receipt watcher), and the
// daily NET per market read back from it (`liqbot pnl`).
//
//	NET   = profit paid to OWNER - gas (base fee + our tip) - L1 data fee      (per tx, OBSERVED receipts)
//	clean = a UTC day with an INCLUDED tx (landed or reverted) and NET >= 0; days with only lost races or no txs
//	        are no evidence (they neither count nor break the streak). W6.4: caps up only after 14 clean days
//
// Money is int64 US cents (the receipt watcher's USD prices are the bot's own snapshot, ESTIMATED).
package pnl

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Row is one finished tx.
type Row struct {
	Time        time.Time // when the receipt watcher booked it (UTC)
	Module      string
	Markets     string // market ids of the tx's positions, space separated (one for an M1 batch)
	Key         string
	Status      string // landed / reverted / not-included
	Hash        string
	NetCents    int64
	GasCents    int64 // all gas paid incl. tip and L1 fee
	TipCents    int64 // priority fee part (-1 = base fee unknown)
	L1Cents     int64
	ProfitCents int64
}

var header = []string{"time", "day", "module", "markets", "key", "status", "hash", "net_cents", "gas_cents", "tip_cents", "l1_cents", "profit_cents"}

// MarketsOf turns cooldown groups ("market:borrower") into the unique market ids, in order. Pure: tested.
func MarketsOf(groups []string) string {
	var out []string
	seen := map[string]bool{}
	for _, g := range groups {
		m, _, _ := strings.Cut(g, ":")
		if m != "" && !seen[m] {
			seen[m] = true
			out = append(out, m)
		}
	}
	return strings.Join(out, " ")
}

// Append adds rows to the ledger (creates it with a header). The file only grows: a crash loses at most
// the rows of the last poll, never earlier days.
func Append(path string, rows []Row) error {
	if len(rows) == 0 {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return err
	}
	w := csv.NewWriter(f)
	if st.Size() == 0 {
		_ = w.Write(header)
	}
	for _, r := range rows {
		t := r.Time.UTC()
		_ = w.Write([]string{t.Format(time.RFC3339), t.Format("2006-01-02"), r.Module, r.Markets, r.Key, r.Status, r.Hash,
			fmt.Sprint(r.NetCents), fmt.Sprint(r.GasCents), fmt.Sprint(r.TipCents), fmt.Sprint(r.L1Cents), fmt.Sprint(r.ProfitCents)})
	}
	w.Flush()
	if err := w.Error(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// Load reads the ledger (missing file = no rows). A broken line is an error, never silently skipped.
func Load(path string) ([]Row, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return Read(f)
}

// Read parses ledger CSV. Pure: tested.
func Read(r io.Reader) ([]Row, error) {
	cr := csv.NewReader(r)
	recs, err := cr.ReadAll()
	if err != nil {
		return nil, err
	}
	if len(recs) == 0 {
		return nil, nil
	}
	if strings.Join(recs[0], ",") != strings.Join(header, ",") {
		return nil, fmt.Errorf("pnl ledger: unexpected header %v", recs[0])
	}
	out := make([]Row, 0, len(recs)-1)
	for i, rec := range recs[1:] {
		if len(rec) != len(header) {
			return nil, fmt.Errorf("pnl ledger line %d: %d fields", i+2, len(rec))
		}
		t, err := time.Parse(time.RFC3339, rec[0])
		if err != nil {
			return nil, fmt.Errorf("pnl ledger line %d: %w", i+2, err)
		}
		var n [5]int64
		for j := range n {
			if n[j], err = strconv.ParseInt(rec[7+j], 10, 64); err != nil {
				return nil, fmt.Errorf("pnl ledger line %d: %w", i+2, err)
			}
		}
		out = append(out, Row{Time: t, Module: rec[2], Markets: rec[3], Key: rec[4], Status: rec[5], Hash: rec[6],
			NetCents: n[0], GasCents: n[1], TipCents: n[2], L1Cents: n[3], ProfitCents: n[4]})
	}
	return out, nil
}

// Cell is the money of one (day, market) or one total.
type Cell struct {
	Txs, Landed, Reverted, Lost int
	Net, Gas, Tip, L1, Profit   int64
	TipUnknown                  int // txs whose tip could not be split off (base fee unknown)
}

func (c *Cell) add(r Row) {
	c.Txs++
	switch r.Status {
	case "landed":
		c.Landed++
	case "reverted":
		c.Reverted++
	default:
		c.Lost++
	}
	c.Net += r.NetCents
	c.Gas += r.GasCents
	c.L1 += r.L1Cents
	c.Profit += r.ProfitCents
	if r.TipCents < 0 {
		c.TipUnknown++
	} else {
		c.Tip += r.TipCents
	}
}

// Summary is the ledger grouped by UTC day and market.
type Summary struct {
	Days      []string // ascending
	Markets   []string // by total NET, best first
	Cells     map[[2]string]*Cell
	Day       map[string]*Cell
	Market    map[string]*Cell
	All       Cell
	Clean     int // clean days in a row up to the last day with txs (W6.4)
	LastDirty string
}

// CleanNeeded is W6.4: 2+ clean weeks before any cap is raised.
const CleanNeeded = 14

// Summarize groups rows from `since` on (zero = all). Pure: tested.
func Summarize(rows []Row, since time.Time) Summary {
	s := Summary{Cells: map[[2]string]*Cell{}, Day: map[string]*Cell{}, Market: map[string]*Cell{}}
	for _, r := range rows {
		if r.Time.Before(since) {
			continue
		}
		d := r.Time.UTC().Format("2006-01-02")
		m := r.Markets
		if m == "" {
			m = "?"
		}
		get := func(mp map[string]*Cell, k string) *Cell {
			c := mp[k]
			if c == nil {
				c = &Cell{}
				mp[k] = c
			}
			return c
		}
		if s.Day[d] == nil {
			s.Days = append(s.Days, d)
		}
		get(s.Day, d).add(r)
		get(s.Market, m).add(r)
		k := [2]string{d, m}
		if s.Cells[k] == nil {
			s.Cells[k] = &Cell{}
		}
		s.Cells[k].add(r)
		s.All.add(r)
	}
	sort.Strings(s.Days)
	for m := range s.Market {
		s.Markets = append(s.Markets, m)
	}
	sort.Slice(s.Markets, func(i, j int) bool {
		a, b := s.Market[s.Markets[i]], s.Market[s.Markets[j]]
		if a.Net != b.Net {
			return a.Net > b.Net
		}
		return s.Markets[i] < s.Markets[j]
	})
	// days with no included tx (none, or only lost races) are no evidence: they neither count nor break the streak
	for i := len(s.Days) - 1; i >= 0; i-- {
		c := s.Day[s.Days[i]]
		switch {
		case c.Landed+c.Reverted == 0:
			continue
		case c.Net < 0:
			s.LastDirty = s.Days[i]
		default:
			s.Clean++
			continue
		}
		break
	}
	return s
}

func usd(c int64) string {
	sign := ""
	if c < 0 {
		sign, c = "-", -c
	}
	return fmt.Sprintf("%s$%d.%02d", sign, c/100, c%100)
}

func short(m string) string {
	if len(m) > 14 {
		return m[:10] + "…" + m[len(m)-3:]
	}
	return m
}

// Write prints the per-day x market table, the totals and the W6.4 line.
func (s Summary) Write(w io.Writer, name func(market string) string) {
	if name == nil {
		name = short
	}
	if s.All.Txs == 0 {
		fmt.Fprintln(w, "no live txs in the ledger yet (W6 writes data/pnl_<chain>.csv when the bot sends)")
		return
	}
	line := func(label string, c *Cell) {
		tip := usd(c.Tip)
		if c.TipUnknown > 0 {
			tip += fmt.Sprintf(" (+%d ?)", c.TipUnknown)
		}
		fmt.Fprintf(w, "  %-26s %4d tx  %3d won %3d rev %3d lost   profit %10s  gas %8s  (tip %s · L1 %s)  NET %10s\n",
			label, c.Txs, c.Landed, c.Reverted, c.Lost, usd(c.Profit), usd(c.Gas), tip, usd(c.L1), usd(c.Net))
	}
	fmt.Fprintln(w, "PNL (W6.3) - NET = profit to OWNER - gas (incl. tip + L1 fee), per UTC day (OBSERVED receipts, USD ESTIMATED)")
	for _, d := range s.Days {
		fmt.Fprintf(w, "%s\n", d)
		for _, m := range s.Markets {
			if c := s.Cells[[2]string{d, m}]; c != nil {
				line(name(m), c)
			}
		}
		line("= day", s.Day[d])
	}
	fmt.Fprintln(w, "by market (whole period)")
	for _, m := range s.Markets {
		line(name(m), s.Market[m])
	}
	line("= ALL", &s.All)
	if s.All.Net > 0 {
		var best int64
		for _, m := range s.Markets {
			best = max(best, s.Market[m].Net)
		}
		if share := float64(best) / float64(s.All.Net); share > 0.5 {
			fmt.Fprintf(w, "⚠ concentration: one market = %.0f %% of the NET\n", 100*share)
		}
	}
	verdict := "keep the caps"
	if s.Clean >= CleanNeeded {
		verdict = "W6.4 may raise the caps one step (a person decides)"
	}
	dirty := ""
	if s.LastDirty != "" {
		dirty = fmt.Sprintf(", last losing day %s", s.LastDirty)
	}
	fmt.Fprintf(w, "clean days in a row (an included tx and NET >= 0): %d of %d%s -> %s\n", s.Clean, CleanNeeded, dirty, verdict)
}
