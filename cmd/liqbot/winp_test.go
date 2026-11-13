package main

import (
	"os"
	"path/filepath"
	"testing"
)

// W6.6 step 4 loader: a detect / backtest races.csv joined with its winners.csv by tx; only SAME-BLOCK races count
// (the fee races; SVR auction wins are UNEXPLAINED and their ~0 fee is not a bid we can beat). Also an
// svr_public groups.csv (classes A and B = public SVR fee races, prio in gwei).
func TestLoadWinModel(t *testing.T) {
	dir := t.TempDir()
	w := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	races := w("detect_x_races.csv", "block,tx,key,class,race,our_first_block,waiting,our_last_action,our_net_cents,our_tip_wei,gross_usd\n"+
		"1,0xa,k,SAME-BLOCK,no-plan,0,false,,0,0,60\n"+
		"1,0xb,k,SAME-BLOCK,no-plan,0,false,,0,0,61\n"+
		"1,0xc,k,SAME-BLOCK,no-plan,0,false,,0,0,62\n"+
		"1,0xd,k,UNEXPLAINED,no-plan,0,false,,0,0,63\n"+ // auction-like: out
		"1,0xe,k,SAME-BLOCK,no-plan,0,false,,0,0,\n"+ // no gross: out
		"1,0xf,k,SAME-BLOCK,no-plan,0,false,,0,0,64\n") // winner unknown: out
	w("detect_x_winners.csv", "tx,block,gas_used,liqs,gas_per_liq,prio_wei\n"+
		"0xa,1,1,1,1,10000000000\n0xb,1,1,1,1,20000000000\n0xc,1,1,1,1,30000000000\n0xd,1,1,1,1,1\n0xe,1,1,1,1,5\n")
	groups := w("groups.csv", "cls,block,txi,tx,day,pair,market,borrower,gross_usd,healthy_before,winner,sender,prio_gwei\n"+
		"A,1,0,0x1,d,p,m,b,70,True,w,s,40\nB,1,0,0x2,d,p,m,b,80,True,w,s,50\nAUCTION,1,0,0x3,d,p,m,b,90,True,w,s,0.001\n"+
		"B_LATE,1,0,0x4,d,p,m,b,95,True,w,s,0.5\n")
	m, n, err := loadWinModel([]string{races, groups})
	if err != nil {
		t.Fatal(err)
	}
	if n != 5 || m.N() != 5 {
		t.Fatalf("rows %d / %d, want 3 SAME-BLOCK + 2 SVR public", n, m.N())
	}
	// bucket $25-100: 10 20 30 40 50 gwei -> tip 35 gwei = 0.6 (hand, as bid.TestWinModel)
	if p, ok := m.P(75, 35e9); !ok || p != 0.6 {
		t.Fatalf("P %v %v", p, ok)
	}
	if _, _, err := loadWinModel([]string{filepath.Join(dir, "missing.csv")}); err == nil {
		t.Fatal("a missing file is an error")
	}
	if _, _, err := loadWinModel([]string{w("other.csv", "a,b\n1,2\n")}); err == nil {
		t.Fatal("a file without gross_usd is an error")
	}
}
