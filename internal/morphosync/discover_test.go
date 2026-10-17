package morphosync

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/dumidu/mev-sim/internal/protocols/morpho"
)

func word(b byte) string { return fmt.Sprintf("0x%064x", b) }

func addrTopic(b byte) string { return fmt.Sprintf("0x%064x", b) } // address left-padded to 32 bytes

func TestDiscoveryAddDedupesAndCaches(t *testing.T) {
	m1, m2 := word(1), word(2)
	create := func(id string, n uint64) eth.Log {
		return eth.Log{Topics: []string{morpho.TopicCreateMarket, id}, BlockNumber: n, Data: []byte{1, 2}}
	}
	// SupplyCollateral(id, caller, onBehalf, assets): owner is topic 3
	coll := func(id string, caller, owner byte) eth.Log {
		return eth.Log{Topics: []string{morpho.TopicSupplyCollateral, id, addrTopic(caller), addrTopic(owner)}}
	}
	d := &Discovery{ChainID: 8453, Morpho: "0xbb", FromBlock: 1000}
	m, p := d.Add([]eth.Log{create(m1, 1000), coll(m1, 9, 1), coll(m1, 8, 1), coll(m1, 9, 2), create(m1, 1000), create(m2, 1001), coll(m2, 9, 1)})
	if m != 2 || p != 3 { // (m1,1) (m1,2) (m2,1); caller is not the owner
		t.Fatalf("new markets %d pairs %d, want 2 and 3", m, p)
	}
	d.ToBlock = 5000
	path := filepath.Join(t.TempDir(), "sub", "disc.json")
	if err := d.Save(path); err != nil {
		t.Fatal(err)
	}

	got, err := LoadDiscovery(path, 8453, "0xBB")
	if err != nil {
		t.Fatal(err)
	}
	if got.ToBlock != 5000 || len(got.CreateLogs) != 2 || string(got.CreateLogs[0].Data) != "\x01\x02" {
		t.Fatalf("reload: %+v", got)
	}
	if got.NextFrom() != 4701 { // 5000 + 1 - 300
		t.Fatalf("next from %d, want 4701", got.NextFrom())
	}
	// the rescan sees old logs again: nothing new
	if m, p := got.Add([]eth.Log{create(m2, 1001), coll(m1, 9, 2), coll(m2, 7, 3)}); m != 0 || p != 1 {
		t.Fatalf("after reload new %d/%d, want 0/1", m, p)
	}
	keys, err := got.Keys()
	if err != nil || len(keys) != 4 || keys[3].User[19] != 0x03 || keys[3].Market[31] != 2 {
		t.Fatalf("keys %v %v", keys, err)
	}

	// other chain: ignored, start from scratch
	if o, err := LoadDiscovery(path, 1, "0xbb"); err != nil || len(o.Pairs) != 0 {
		t.Fatalf("other chain: %+v %v", o, err)
	}
	// missing file: empty
	if o, err := LoadDiscovery(path+".nope", 8453, "0xbb"); err != nil || o.ToBlock != 0 {
		t.Fatalf("missing: %+v %v", o, err)
	}
}

func TestNextFromNearDeploy(t *testing.T) {
	d := &Discovery{FromBlock: 1000}
	if d.NextFrom() != 1000 {
		t.Fatal("fresh cache must start at deploy block")
	}
	d.ToBlock = 1100 // rescan would go below deploy
	if d.NextFrom() != 1000 {
		t.Fatalf("got %d", d.NextFrom())
	}
}

func TestDeployBlock(t *testing.T) {
	const deploy = 13_977_148
	calls := 0
	has := func(_ context.Context, n uint64) (bool, error) { calls++; return n >= deploy, nil }
	got, err := DeployBlock(context.Background(), has, 0, 52_736_222)
	if err != nil || got != deploy {
		t.Fatalf("got %d %v", got, err)
	}
	if calls > 27 { // 1 + ceil(log2(52.7M)) = 1 + 26
		t.Fatalf("%d calls, want <= 27", calls)
	}
	if _, err := DeployBlock(context.Background(), has, 0, deploy-1); err == nil {
		t.Fatal("want error when there is no code at hi")
	}
}
