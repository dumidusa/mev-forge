package pnl

import (
	"bytes"
	"testing"
	"time"
)

func rows0Time() time.Time { return time.Time{} }

// X13: Read never panics on any file content (a hand-edited or half-written ledger is an error, not a crash).
func FuzzRead(f *testing.F) {
	f.Add([]byte("time,day,module,markets,key,status,hash,net_cents,gas_cents,tip_cents,l1_cents,profit_cents\n2026-11-03T10:00:00Z,2026-11-03,M1,0xa,k,landed,0x1,1,2,3,4,5\n"))
	f.Add([]byte("a,b\n\"unterminated"))
	f.Fuzz(func(t *testing.T, data []byte) {
		rows, err := Read(bytes.NewReader(data))
		if err == nil {
			_ = Summarize(rows, rows0Time())
		}
	})
}
