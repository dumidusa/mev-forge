package chain

import (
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
		t.Error("missing payload_id must fail")
	}
}
