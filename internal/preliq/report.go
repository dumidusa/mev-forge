package preliq

import (
	"encoding/csv"
	"fmt"
	"io"
	"math/big"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// FormatUnits renders an integer token amount with `dec` decimals.
func FormatUnits(v *big.Int, dec, places int) string {
	if v == nil {
		return "n/a"
	}
	r := new(big.Rat).SetFrac(v, new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(dec)), nil))
	return r.FloatString(places)
}

func pct(w *big.Int) string { // WAD -> "86.00%"
	if w == nil {
		return "n/a"
	}
	return FormatUnits(new(big.Int).Mul(w, big.NewInt(100)), 18, 2) + "%"
}

func lifPct(w *big.Int) string { // 1.05 WAD -> "5.00%"
	if w == nil {
		return "n/a"
	}
	return pct(new(big.Int).Sub(w, WAD))
}

var stables = map[string]bool{"USDC": true, "USDT": true, "DAI": true, "USDS": true, "USDBC": true, "USDT0": true,
	"PYUSD": true, "USDE": true, "FRAX": true, "GHO": true, "USDA": true, "EUSD": true, "MAI": true, "EURC": false}

func isStable(sym string) bool { return stables[strings.ToUpper(sym)] }

type tally struct {
	n             int
	repaid, bonus *big.Int
	dec           int
}

func (t *tally) add(repaid, bonus *big.Int) {
	t.n++
	t.repaid.Add(t.repaid, repaid)
	if bonus != nil {
		t.bonus.Add(t.bonus, bonus)
	}
}

// WriteReport prints a human-readable summary.
func WriteReport(w io.Writer, chain string, r *Result) {
	bar := strings.Repeat("=", 78)
	p := func(f string, a ...any) { fmt.Fprintf(w, f+"\n", a...) }
	p(bar)
	p("MORPHO PRE-LIQUIDATION SCAN   chain=%s   blocks %d..%d   snapshot @ %d", chain, r.From, r.To, r.SnapshotBlock)
	p(bar)

	// ---- adoption
	byContract := map[string]*Contract{}
	for i := range r.Contracts {
		byContract[r.Contracts[i].Address] = &r.Contracts[i]
	}
	withDebt := map[string]int{}
	for _, s := range r.Snapshots {
		if s.Quote.Zone != ZoneNoDebt {
			withDebt[s.Contract]++
		}
	}
	p("\n1) ADOPTION")
	p("   pre-liq contracts: %d   markets: %d   borrowers opted in now: %d (ever: %d)   with debt now: %d",
		len(r.Contracts), len(r.Markets), countPairs(r.OptIns), r.EverOptedIn, sumMap(withDebt))
	if len(r.Contracts) > 0 {
		p("\n   %-24s %-7s %-8s %-15s %-15s %6s %6s", "market", "LLTV", "preLLTV", "bonus (LIF-1)", "close factor", "opted", "debt")
		cs := append([]Contract{}, r.Contracts...)
		sort.Slice(cs, func(i, j int) bool { return len(r.OptIns[cs[i].Address]) > len(r.OptIns[cs[j].Address]) })
		for i, c := range cs {
			if i == 25 {
				p("   ... %d more (see contracts.csv)", len(cs)-25)
				break
			}
			m := r.Markets[c.MarketID]
			p("   %-24s %-7s %-8s %-15s %-15s %6d %6d", trunc(m.Label(), 24), pct(m.LLTV), pct(c.Params.PreLltv),
				lifPct(c.Params.PreLIF1)+"→"+lifPct(c.Params.PreLIF2), pct(c.Params.PreLCF1)+"→"+pct(c.Params.PreLCF2),
				len(r.OptIns[c.Address]), withDebt[c.Address])
		}
	}

	// ---- history
	p("\n2) HISTORY: PreLiquidate events = %d", len(r.Events))
	if len(r.Events) > 0 {
		bySym := map[string]*tally{}
		liqs := map[string]int{}
		var gas []*big.Int
		for _, e := range r.Events {
			m := r.Markets[e.MarketID]
			sym, dec := "?", 18
			if m != nil {
				sym, dec = m.LoanSym, m.LoanDecimals
			}
			t := bySym[sym]
			if t == nil {
				t = &tally{repaid: new(big.Int), bonus: new(big.Int), dec: dec}
				bySym[sym] = t
			}
			t.add(e.RepaidAssets, e.Bonus)
			liqs[e.Liquidator]++
			if e.GasWei != nil {
				gas = append(gas, e.GasWei)
			}
		}
		p("   %-10s %6s %22s %18s", "loan token", "count", "repaid (volume)", "gross bonus")
		for _, sym := range sortedKeys(bySym) {
			t := bySym[sym]
			usd := ""
			if isStable(sym) {
				usd = "  (≈USD)"
			}
			p("   %-10s %6d %22s %18s%s", sym, t.n, FormatUnits(t.repaid, t.dec, 2), FormatUnits(t.bonus, t.dec, 2), usd)
		}
		p("\n   competition: %d distinct liquidator addresses", len(liqs))
		type kv struct {
			k string
			v int
		}
		var top []kv
		for k, v := range liqs {
			top = append(top, kv{k, v})
		}
		sort.Slice(top, func(i, j int) bool { return top[i].v > top[j].v || top[i].v == top[j].v && top[i].k < top[j].k })
		for i, t := range top {
			if i == 5 {
				break
			}
			p("     %s  %4d  (%.0f%%)", t.k, t.v, float64(t.v)*100/float64(len(r.Events)))
		}
		if len(gas) > 0 {
			sort.Slice(gas, func(i, j int) bool { return gas[i].Cmp(gas[j]) < 0 })
			p("   tx fee (native, incl. L1 fee): median %s, max %s", FormatUnits(gas[len(gas)/2], 18, 6), FormatUnits(gas[len(gas)-1], 18, 6))
		}
	}

	// ---- missed
	p("\n3) MISSED WINDOWS: normal Morpho liquidations of opted-in borrowers = %d", len(r.MissedLiquidations))
	if len(r.MissedLiquidations) > 0 {
		p("   (position crossed preLLTV→LLTV without anyone pre-liquidating, or crashed through in one price move)")
	}
	if len(r.Events)+len(r.MissedLiquidations) > 0 {
		monthTable(p, r)
	}

	// ---- snapshot
	p("\n4) SNAPSHOT @ block %d", r.SnapshotBlock)
	zones := map[Zone]int{}
	buckets := map[string]int{}
	var inZone, near []Snapshot
	for _, s := range r.Snapshots {
		zones[s.Quote.Zone]++
		if s.Quote.Zone == ZoneHealthy && s.Quote.LTV != nil {
			c := byContract[s.Contract]
			ratio := new(big.Rat).SetFrac(s.Quote.LTV, c.Params.PreLltv)
			f, _ := ratio.Float64()
			switch {
			case f >= 0.97:
				buckets["a) 97-100% of preLLTV"]++
				near = append(near, s)
			case f >= 0.90:
				buckets["b) 90-97%"]++
				near = append(near, s)
			case f >= 0.75:
				buckets["c) 75-90%"]++
			default:
				buckets["d) <75%"]++
			}
		}
		if s.Quote.Zone == ZonePreLiq {
			inZone = append(inZone, s)
		}
	}
	p("   no-debt %d | healthy %d | PRE-LIQ NOW %d | liquidatable %d",
		zones[ZoneNoDebt], zones[ZoneHealthy], zones[ZonePreLiq], zones[ZoneLiquidatable])
	if zones[ZoneHealthy] > 0 {
		p("   healthy positions, distance to the pre-liq trigger (LTV / preLLTV):")
		for _, k := range sortedKeys(buckets) {
			p("     %-24s %d", k[3:], buckets[k])
		}
	}
	if len(inZone) > 0 {
		sort.Slice(inZone, func(i, j int) bool { return inZone[i].Quote.Bonus.Cmp(inZone[j].Quote.Bonus) > 0 })
		p("\n   PRE-LIQUIDATABLE NOW (max quote, gross bonus before gas/swap):")
		for _, s := range inZone {
			m := r.Markets[s.MarketID]
			p("     %s %-20s LTV %s  repay %s %s  seize %s %s  bonus %s %s", s.Borrower, trunc(m.Label(), 20), pct(s.Quote.LTV),
				FormatUnits(s.Quote.RepaidAssets, m.LoanDecimals, 2), m.LoanSym,
				FormatUnits(s.Quote.SeizedAssets, m.CollDecimals, 4), m.CollSym,
				FormatUnits(s.Quote.Bonus, m.LoanDecimals, 2), m.LoanSym)
		}
	}
	if len(near) > 0 {
		sort.Slice(near, func(i, j int) bool { return ratioOf(near[i], byContract) > ratioOf(near[j], byContract) })
		p("\n   closest to the trigger:")
		for i, s := range near {
			if i == 10 {
				break
			}
			m := r.Markets[s.MarketID]
			c := byContract[s.Contract]
			p("     %s %-20s LTV %s (trigger %s)  debt %s %s", s.Borrower, trunc(m.Label(), 20), pct(s.Quote.LTV), pct(c.Params.PreLltv),
				FormatUnits(s.Quote.Borrowed, m.LoanDecimals, 2), m.LoanSym)
		}
	}

	p("\nNot modelled: interest accrued since each market's lastUpdate (debt slightly understated);")
	p("gas and swap cost of selling seized collateral; competition for the same window.")
	p(bar)
}

func ratioOf(s Snapshot, byContract map[string]*Contract) float64 {
	f, _ := new(big.Rat).SetFrac(s.Quote.LTV, byContract[s.Contract].Params.PreLltv).Float64()
	return f
}

// period is the UTC month of a block, or its 1M-block bucket without dates.
func period(r *Result, block uint64) string {
	if t, ok := r.Time(block); ok {
		return time.Unix(int64(t), 0).UTC().Format("2006-01")
	}
	return fmt.Sprintf("block %4dM", block/1_000_000)
}

func dateOf(r *Result, block uint64) (string, string) {
	if t, ok := r.Time(block); ok {
		return fmt.Sprint(t), time.Unix(int64(t), 0).UTC().Format("2006-01-02 15:04")
	}
	return "", ""
}

// usd values a loan-token amount when the loan token is a USD stablecoin.
func usd(v *big.Int, m *Market) (float64, bool) {
	if v == nil || m == nil || !isStable(m.LoanSym) {
		return 0, false
	}
	f, _ := new(big.Rat).SetFrac(v, new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(m.LoanDecimals)), nil)).Float64()
	return f, true
}

type monthRow struct {
	events, missed, other int
	repaid, bonus         float64
	bots                  map[string]int
}

// monthTable answers "does the money repeat, and is it growing or dying?"
func monthTable(p func(string, ...any), r *Result) {
	rows := map[string]*monthRow{}
	get := func(k string) *monthRow {
		if rows[k] == nil {
			rows[k] = &monthRow{bots: map[string]int{}}
		}
		return rows[k]
	}
	for _, e := range r.Events {
		row := get(period(r, e.Block))
		row.events++
		row.bots[e.Liquidator]++
		m := r.Markets[e.MarketID]
		rep, ok := usd(e.RepaidAssets, m)
		if !ok {
			row.other++
			continue
		}
		row.repaid += rep
		if b, ok := usd(e.Bonus, m); ok {
			row.bonus += b
		}
	}
	for _, l := range r.MissedLiquidations {
		get(period(r, l.Block)).missed++
	}
	label := "MONTH BY MONTH (UTC; dates interpolated from block timestamps)"
	if len(r.Anchors) == 0 {
		label = "BY 1M BLOCKS (no block dates available)"
	}
	p("\n   %s", label)
	p("   %-11s %8s %13s %12s %5s %6s %7s %7s", "period", "pre-liqs", "repaid $", "bonus $", "bots", "top%", "other", "missed")
	var tot monthRow
	for _, k := range sortedKeys(rows) {
		row := rows[k]
		top := 0
		for _, n := range row.bots {
			if n > top {
				top = n
			}
		}
		topPct := "-"
		if row.events > 0 {
			topPct = fmt.Sprintf("%.0f%%", float64(top)*100/float64(row.events))
		}
		p("   %-11s %8d %13s %12s %5d %6s %7d %7d", k, row.events, money(row.repaid), money(row.bonus), len(row.bots), topPct, row.other, row.missed)
		tot.events += row.events
		tot.missed += row.missed
		tot.other += row.other
		tot.repaid += row.repaid
		tot.bonus += row.bonus
	}
	p("   %-11s %8d %13s %12s %5s %6s %7d %7d", "TOTAL", tot.events, money(tot.repaid), money(tot.bonus), "", "", tot.other, tot.missed)
	p("   repaid/bonus $ = stablecoin loan markets only (gross, before gas/swap); other = events in non-USD markets")
}

func money(f float64) string {
	s := fmt.Sprintf("%.0f", f)
	var b strings.Builder
	for i, c := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(c)
	}
	return b.String()
}

func sortedKeys[V any](m map[string]V) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

func sumMap(m map[string]int) int {
	n := 0
	for _, v := range m {
		n += v
	}
	return n
}

func trunc(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n-1] + "…"
}

// ---- CSV ------------------------------------------------------------------------

func WriteCSVs(dir string, r *Result) ([]string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	str := func(v *big.Int) string {
		if v == nil {
			return ""
		}
		return v.String()
	}
	files := map[string][][]string{}

	rows := [][]string{{"contract", "market_id", "market", "loan", "collateral", "lltv", "pre_lltv", "pre_lcf1", "pre_lcf2", "pre_lif1", "pre_lif2", "pre_oracle", "created_block", "opted_in_now"}}
	for _, c := range r.Contracts {
		m := r.Markets[c.MarketID]
		rows = append(rows, []string{c.Address, c.MarketID, m.Label(), m.Loan, m.Collateral, str(m.LLTV), str(c.Params.PreLltv),
			str(c.Params.PreLCF1), str(c.Params.PreLCF2), str(c.Params.PreLIF1), str(c.Params.PreLIF2), c.Params.Oracle,
			fmt.Sprint(c.CreatedBlock), fmt.Sprint(len(r.OptIns[c.Address]))})
	}
	files["contracts.csv"] = rows

	rows = [][]string{{"block", "time", "date_utc", "log_index", "tx", "contract", "market", "liquidator", "tx_from", "borrower", "repaid_assets", "repaid_shares", "seized_assets", "oracle_price", "gross_bonus_loan_units", "loan_decimals", "bonus_usd", "tx_fee_wei"}}
	for _, e := range r.Events {
		m := r.Markets[e.MarketID]
		label, dec := "?", 18
		if m != nil {
			label, dec = m.Label(), m.LoanDecimals
		}
		ts, date := dateOf(r, e.Block)
		bonusUSD := ""
		if b, ok := usd(e.Bonus, m); ok {
			bonusUSD = fmt.Sprintf("%.2f", b)
		}
		rows = append(rows, []string{fmt.Sprint(e.Block), ts, date, fmt.Sprint(e.LogIndex), e.Tx, e.Contract, label, e.Liquidator, e.TxFrom, e.Borrower,
			str(e.RepaidAssets), str(e.RepaidShares), str(e.SeizedAssets), str(e.Price), str(e.Bonus), fmt.Sprint(dec), bonusUSD, str(e.GasWei)})
	}
	files["events.csv"] = rows

	rows = [][]string{{"block", "time", "date_utc", "tx", "market", "liquidator", "borrower", "repaid_assets", "seized_assets", "bad_debt_assets"}}
	for _, l := range r.MissedLiquidations {
		ts, date := dateOf(r, l.Block)
		rows = append(rows, []string{fmt.Sprint(l.Block), ts, date, l.Tx, r.Markets[l.MarketID].Label(), l.Liquidator, l.Borrower, str(l.Repaid), str(l.Seized), str(l.BadDebt)})
	}
	files["missed_liquidations.csv"] = rows

	rows = [][]string{{"contract", "market", "borrower", "zone", "ltv_wad", "pre_lltv_wad", "lltv_wad", "borrowed", "collateral", "price", "max_repaid_assets", "max_seized_assets", "gross_bonus_loan_units"}}
	for _, s := range r.Snapshots {
		c := findContract(r, s.Contract)
		m := r.Markets[s.MarketID]
		rows = append(rows, []string{s.Contract, m.Label(), s.Borrower, s.Quote.Zone.String(), str(s.Quote.LTV), str(c.Params.PreLltv), str(m.LLTV),
			str(s.Quote.Borrowed), str(s.Collateral), str(s.Price), str(s.Quote.RepaidAssets), str(s.Quote.SeizedAssets), str(s.Quote.Bonus)})
	}
	files["positions.csv"] = rows

	var written []string
	for _, name := range sortedKeys(files) {
		path := filepath.Join(dir, name)
		f, err := os.Create(path)
		if err != nil {
			return written, err
		}
		cw := csv.NewWriter(f)
		cw.WriteAll(files[name])
		cw.Flush()
		if err := cw.Error(); err != nil {
			f.Close()
			return written, err
		}
		if err := f.Close(); err != nil {
			return written, err
		}
		written = append(written, path)
	}
	return written, nil
}

func findContract(r *Result, addr string) *Contract {
	for i := range r.Contracts {
		if r.Contracts[i].Address == addr {
			return &r.Contracts[i]
		}
	}
	return &Contract{Params: Params{}}
}
