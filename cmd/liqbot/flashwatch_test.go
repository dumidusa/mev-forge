package main

import (
	"testing"
	"time"

	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/dumidu/mev-sim/internal/oracle"
	"github.com/dumidu/mev-sim/internal/protocols/aave"
	"github.com/dumidu/mev-sim/internal/protocols/morpho"
)

// flashwatch on pendingLogs, by hand (T = when the price update was seen in the stream):
//
//	stream: U  update   block 100 tx#10   T
//	        L1 liq      block 100 tx#12   T + 0.5 ms   same burst  -> SAME-PIECE-NEXT-TX (gap 2)
//	        L2 liq      block 100 tx#50   T + 400 ms   next burst  -> LATER-PIECE(+1), 400 ms
//	block 101: L3 liq   tx#3, never in the stream               -> NEXT-BLOCK
//	           L4 liq   no known feeds                            -> FEEDS-UNKNOWN
//	           X  Liquidate topic from ANOTHER contract          -> ignored
//	head 100 seen at T + 1 s -> stream lead 1,000 ms; coverage 3 of 5 logs seen first
func TestFlashStateClassifies(t *testing.T) {
	const agg, pool, other = "0x00000000000000000000000000000000000000a9", "0x00000000000000000000000000000000000000aa", "0x00000000000000000000000000000000000000ee"
	st := newFlashState(morphoA, pool)
	t0 := time.Unix(1_700_000_000, 0)
	logAt := func(tx string, d time.Duration) chain.PendingLog {
		return chain.PendingLog{Log: eth.Log{TxHash: tx}, SeenAt: t0.Add(d)}
	}
	st.onLog(logAt("0xu", 0))
	st.onLog(logAt("0xl1", 500*time.Microsecond))
	st.onLog(logAt("0xl1", 600*time.Microsecond)) // a 2nd log of the same tx: first sighting kept
	st.onLog(logAt("0xl2", 400*time.Millisecond))
	st.headSeen[100] = t0.Add(time.Second)

	upd := eth.Log{Address: agg, Topics: []string{oracle.TopicAnswerUpdated}, TxHash: "0xu", TxIndex: 10}
	liq := func(tx string, txi uint64, addr string) eth.Log {
		return eth.Log{Address: addr, Topics: []string{morpho.TopicLiquidate}, TxHash: tx, TxIndex: txi}
	}
	ups, liqs := st.onBlock(chain.Header{Number: 100}, []eth.Log{upd, liq("0xl1", 12, morphoA), liq("0xl2", 50, morphoA)},
		map[int][]string{1: {agg}, 2: {agg}})
	if len(ups) != 1 || ups[0][3] != "1" || ups[0][5] != "1000" {
		t.Fatalf("update row %v: want burst 1, lead 1000 ms", ups)
	}
	if len(liqs) != 2 || liqs[0].class != "SAME-PIECE-NEXT-TX" || liqs[0].gap != "2" || !liqs[0].inStream {
		t.Fatalf("L1: %+v", liqs)
	}
	if liqs[1].class != "LATER-PIECE(+1)" || liqs[1].dms != "400" || liqs[1].updTxi != "10" {
		t.Fatalf("L2: %+v", liqs[1])
	}
	aaveLiq := eth.Log{Address: pool, Topics: []string{aave.TopicLiquidationCall}, TxHash: "0xl4", TxIndex: 9}
	_, liqs = st.onBlock(chain.Header{Number: 101}, []eth.Log{liq("0xl3", 3, morphoA), liq("0xx", 4, other), aaveLiq},
		map[int][]string{0: {agg}})
	if len(liqs) != 2 || liqs[0].class != "NEXT-BLOCK" || liqs[0].inStream || liqs[1].class != "FEEDS-UNKNOWN" || liqs[1].proto != "aave" {
		t.Fatalf("block 101: %+v", liqs)
	}
	if st.covTx != 5 || st.covSeen != 3 || st.plCount != 4 {
		t.Fatalf("coverage %d/%d, stream logs %d", st.covSeen, st.covTx, st.plCount)
	}
	if st.classes["LATER-PIECE"] != 1 || st.classes["SAME-PIECE-NEXT-TX"] != 1 || st.classes["NEXT-BLOCK"] != 1 || len(st.deltaMs) != 1 {
		t.Fatalf("classes %v deltaMs %v", st.classes, st.deltaMs)
	}
}
