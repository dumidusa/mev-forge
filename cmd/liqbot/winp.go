package main

// W6.6 step 4: the win-probability model's data (-m1-winp). Files we already write:
//   detect_*_races.csv (gross_usd, from 2026-11-13) + its detect_*_winners.csv (prio_wei by tx): SAME-BLOCK races only
//   results/57-svr-public/groups.csv (tools/svr_public.py): classes A and B (public SVR fee races, prio_gwei)

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/dumidu/mev-sim/internal/bid"
)

// loadWinModel books every usable row of the files into one model; returns the rows used.
func loadWinModel(paths []string) (*bid.WinModel, int, error) {
	m := &bid.WinModel{}
	used := 0
	for _, p := range paths {
		rows, err := readCSV(p)
		if err != nil {
			return nil, 0, err
		}
		if len(rows) == 0 {
			continue
		}
		if _, ok := rows[0]["gross_usd"]; !ok {
			return nil, 0, fmt.Errorf("%s: no gross_usd column (a races.csv from before 2026-11-13, or not a race file)", p)
		}
		gross := func(r map[string]string) (float64, bool) {
			g, err := strconv.ParseFloat(r["gross_usd"], 64)
			return g, err == nil && g >= 0 && !math.IsInf(g, 0)
		}
		switch {
		case hasCol(rows[0], "prio_gwei"): // svr_public groups.csv
			for _, r := range rows {
				g, ok := gross(r)
				pg, err := strconv.ParseFloat(r["prio_gwei"], 64)
				if !ok || err != nil || pg < 0 || (r["cls"] != "A" && r["cls"] != "B") {
					continue
				}
				m.Add(g, uint64(math.Round(pg*1e9)))
				used++
			}
		case hasCol(rows[0], "tx") && hasCol(rows[0], "class"): // races.csv + winners.csv
			wp := strings.TrimSuffix(p, "_races.csv") + "_winners.csv"
			if wp == p {
				return nil, 0, fmt.Errorf("%s: a races file must be named *_races.csv (its winners file is *_winners.csv)", p)
			}
			ws, err := readCSV(wp)
			if err != nil {
				return nil, 0, err
			}
			prio := map[string]uint64{}
			for _, w := range ws {
				if v, err := strconv.ParseUint(w["prio_wei"], 10, 64); err == nil && w["tx"] != "" {
					prio[w["tx"]] = v
				}
			}
			for _, r := range rows {
				g, ok := gross(r)
				v, known := prio[r["tx"]]
				if !ok || !known || r["class"] != ClsSameBlock {
					continue
				}
				m.Add(g, v)
				used++
			}
		default:
			return nil, 0, errors.New(p + ": neither a races.csv nor a groups.csv")
		}
	}
	return m, used, nil
}

func hasCol(r map[string]string, c string) bool { _, ok := r[c]; return ok }

// winPFrom: the M1 WinP hook from -m1-winp ("" = off: nil, the old ranking). The model is sorted here, before
// the module goroutine reads it.
func winPFrom(list string) (func(float64, uint64) (float64, bool), string, error) {
	if strings.TrimSpace(list) == "" {
		return nil, "off: lane priority = NET x closeness", nil
	}
	var paths []string
	for _, p := range strings.Split(list, ",") {
		if p = strings.TrimSpace(p); p != "" {
			paths = append(paths, p)
		}
	}
	m, n, err := loadWinModel(paths)
	if err != nil {
		return nil, "", err
	}
	m.P(0, 0) // sort once, now
	return m.P, fmt.Sprintf("ON: lane priority x P(win at our tip), %d OBSERVED fee races from %d file(s) (buckets with < %d rows keep the old ranking)",
		n, len(paths), bid.MinWinRows), nil
}
