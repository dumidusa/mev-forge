package snapcache

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type doc struct {
	Block uint64 `json:"block"`
	Hash  string `json:"hash"`
}

func TestSaveLoadRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "pos.json") // the directory does not exist yet
	if err := Save(path, doc{Block: 42, Hash: "0xabc"}); err != nil {
		t.Fatal(err)
	}
	var got doc
	found, err := Load(path, &got)
	if err != nil || !found {
		t.Fatalf("Load: found=%v err=%v", found, err)
	}
	if got != (doc{Block: 42, Hash: "0xabc"}) {
		t.Fatalf("got %+v", got)
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o644 {
		t.Fatalf("mode %v, want 0644", fi.Mode().Perm())
	}
}

func TestSaveLeavesNoTempFiles(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "pos.json")
	for i := 0; i < 3; i++ { // overwrite twice
		if err := Save(path, doc{Block: uint64(i)}); err != nil {
			t.Fatal(err)
		}
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 || entries[0].Name() != "pos.json" {
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("dir holds %v, want only pos.json", names)
	}
	var got doc
	if _, err := Load(path, &got); err != nil || got.Block != 2 {
		t.Fatalf("last save not kept: %+v %v", got, err)
	}
}

func TestSaveFailureKeepsOldFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "pos.json")
	if err := Save(path, doc{Block: 7}); err != nil {
		t.Fatal(err)
	}
	if err := Save(path, map[string]any{"bad": make(chan int)}); err == nil { // cannot be marshalled
		t.Fatal("want a marshal error")
	}
	var got doc
	if _, err := Load(path, &got); err != nil || got.Block != 7 {
		t.Fatalf("old file lost: %+v %v", got, err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Fatalf("temp file left behind: %d entries", len(entries))
	}
}

func TestLoadMissingAndCorrupt(t *testing.T) {
	dir := t.TempDir()
	var d doc
	found, err := Load(filepath.Join(dir, "none.json"), &d)
	if found || err != nil {
		t.Fatalf("missing file: found=%v err=%v, want false, nil", found, err)
	}
	bad := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(bad, []byte("{trunc"), 0o644); err != nil {
		t.Fatal(err)
	}
	found, err = Load(bad, &d)
	if found || err == nil || !strings.Contains(err.Error(), "bad.json") {
		t.Fatalf("corrupt file: found=%v err=%v, want an error naming the file", found, err)
	}
	empty := filepath.Join(dir, "empty.json") // what a crash without fsync could leave
	if err := os.WriteFile(empty, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if found, err = Load(empty, &d); found || err == nil {
		t.Fatalf("empty file: found=%v err=%v, want an error", found, err)
	}
}

func TestFingerprint(t *testing.T) {
	items := [][]byte{[]byte("a"), []byte("b"), []byte("c")}
	at := func(i int) []byte { return items[i] }
	if Fingerprint(2, at) != Fingerprint(2, at) {
		t.Fatal("not deterministic")
	}
	if Fingerprint(2, at) == Fingerprint(3, at) {
		t.Fatal("a longer prefix must change the fingerprint")
	}
	swapped := func(i int) []byte { return [][]byte{[]byte("b"), []byte("a")}[i] }
	if Fingerprint(2, at) == Fingerprint(2, swapped) {
		t.Fatal("another order must change the fingerprint")
	}
	// sha256 of the empty input (hand-checked constant)
	if got := Fingerprint(0, at); got != "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855" {
		t.Fatalf("empty fingerprint %s", got)
	}
}

func TestOnChain(t *testing.T) {
	ctx := context.Background()
	chain := map[uint64]string{100: "0xaaa", 101: "0xbbb"}
	src := Source{Canonical: func(_ context.Context, n uint64) (string, error) {
		if h, ok := chain[n]; ok {
			return h, nil
		}
		return "", errors.New("unknown block")
	}}
	cases := []struct {
		name               string
		block              uint64
		hash               string
		atNumber           uint64
		atHash             string
		wantStale, wantErr bool
	}{
		{"same block, same hash", 101, "0xbbb", 101, "0xbbb", false, false},
		{"same block, other hash (reorg)", 101, "0xbbb", 101, "0xccc", true, true},
		{"older block still canonical", 100, "0xaaa", 101, "0xbbb", false, false},
		{"older block reorged", 100, "0xddd", 101, "0xbbb", true, true},
		{"no hash in the cache", 100, "", 101, "0xbbb", true, true},
		{"cache after the restart block", 102, "0xeee", 101, "0xbbb", true, true},
		{"header read fails", 99, "0xfff", 101, "0xbbb", false, true},
	}
	for _, c := range cases {
		err := src.OnChain(ctx, c.block, c.hash, c.atNumber, c.atHash)
		if (err != nil) != c.wantErr {
			t.Errorf("%s: err=%v, wantErr=%v", c.name, err, c.wantErr)
			continue
		}
		if c.wantErr && errors.Is(err, ErrStale) != c.wantStale {
			t.Errorf("%s: ErrStale=%v, want %v (%v)", c.name, errors.Is(err, ErrStale), c.wantStale, err)
		}
	}
}

func TestErrorKinds(t *testing.T) {
	if !errors.Is(Stale("x %d", 1), ErrStale) || errors.Is(Stale("x"), ErrMismatch) {
		t.Fatal("Stale must wrap ErrStale only")
	}
	if !errors.Is(Mismatch("y"), ErrMismatch) || errors.Is(Mismatch("y"), ErrStale) {
		t.Fatal("Mismatch must wrap ErrMismatch only")
	}
	if got := Stale("block %d", 5).Error(); !strings.HasSuffix(got, "block 5") {
		t.Fatalf("message %q", got)
	}
}
