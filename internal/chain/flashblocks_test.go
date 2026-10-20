package chain

import (
	"strconv"
	"strings"
	"testing"
	"time"
)

// Shape from the docs' "Index 0" example; tx hashes = pycryptodome keccak of the raw bytes.
func TestParseFlashblock(t *testing.T) {
	b := []byte(`{"payload_id":"0x03997352d799c31a","index":0,"base":{"parent_hash":"0x9e","block_number":"0x158a0e9","timestamp":"0x67bf8332"},
		"diff":{"state_root":"0x1","transactions":["0x7ef8f8a0","0x02f86b8221050180"]},"metadata":{"block_number":22585577}}`)
	f, err := ParseFlashblock(b, time.Unix(1, 0))
	if err != nil {
		t.Fatal(err)
	}
	if f.PayloadID != "0x03997352d799c31a" || f.Index != 0 || f.Block != 0x158a0e9 || len(f.TxHashes) != 2 ||
		f.TxHashes[0] != "0xae6d5bdc4918efb1afaf3ef5fbbbb06d994753c4fd74ae2665a77b758db7261d" ||
		f.TxHashes[1] != "0xb43ea582da3a1894c5e7f4f9d5799c984758a1d1e874e1b62e2a1e17b757c08b" {
		t.Errorf("%+v", f)
	}
	// index > 0: no base, block number from metadata
	f, err = ParseFlashblock([]byte(`{"payload_id":"0x03","index":3,"diff":{"transactions":[]},"metadata":{"block_number":22585577}}`), time.Now())
	if err != nil || f.Block != 22585577 || f.Index != 3 {
		t.Errorf("%+v %v", f, err)
	}
	if _, err := ParseFlashblock([]byte(`{"index":1}`), time.Now()); err == nil {
		t.Error("no payload_id and no number must fail")
	}
}

// Base RPC form (base/base flashblocks_rpc.rs test): every message is the
// pending BLOCK so far; 2nd message of the same number = 1 + 9 txs. The
// differ must emit only the new txs, with a growing piece index.
func TestPendingBlockForm(t *testing.T) {
	msg := func(n string, hashes ...string) []byte {
		b := `{"number":"` + n + `","hash":"0xaa","parentHash":"0xbb","transactions":[`
		for i, h := range hashes {
			if i > 0 {
				b += ","
			}
			if i%2 == 0 { // full tx object
				b += `{"hash":"` + h + `","nonce":"0x1"}`
			} else { // hash only
				b += `"` + h + `"`
			}
		}
		return []byte(b + `]}`)
	}
	var d differ
	steps := []struct {
		raw      []byte
		emit     bool
		idx      int
		newTxs   []string
		blockNum uint64
	}{
		{msg("0x10", "0xA1"), true, 0, []string{"0xa1"}, 16},
		{msg("0x10", "0xA1", "0xa2", "0xa3"), true, 1, []string{"0xa2", "0xa3"}, 16},
		{msg("0x11", "0xb1"), true, 0, []string{"0xb1"}, 17},
		{msg("0x10", "0xA1", "0xa2", "0xa3", "0xa4"), false, 0, nil, 16}, // late message of an old block
		{msg("0x11", "0xb1", "0xb2"), true, 1, []string{"0xb2"}, 17},
	}
	for i, s := range steps {
		f, err := ParseFlashblock(s.raw, time.Now())
		if err != nil || !f.Accumulated || f.Block != s.blockNum {
			t.Fatalf("step %d: %+v %v", i, f, err)
		}
		g, ok := d.apply(f)
		if ok != s.emit {
			t.Fatalf("step %d: emit %v, want %v", i, ok, s.emit)
		}
		if !ok {
			continue
		}
		if g.Index != s.idx || strings.Join(g.TxHashes, ",") != strings.Join(s.newTxs, ",") || g.PayloadID != "block:"+strconv.FormatUint(s.blockNum, 10) {
			t.Errorf("step %d: index %d txs %v id %s", i, g.Index, g.TxHashes, g.PayloadID)
		}
	}
	if _, err := ParseFlashblock([]byte(`{"foo":1}`), time.Now()); err == nil {
		t.Error("unknown shape must fail")
	}
}
