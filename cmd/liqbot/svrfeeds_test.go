package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSVRFeedsRoundTrip(t *testing.T) {
	dir := t.TempDir()
	seed, data := filepath.Join(dir, "seed.json"), filepath.Join(dir, "sub", "seen.json")
	if err := os.WriteFile(seed, []byte(`["0x05c84a58fe042275b37db038baacd15f410c7bb0","0x540E67A10128A32BD7DEE10067FD6E9C528201D3"]`), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := loadSVRFeeds(seed, data) // data file missing = fine
	if err != nil || len(got) != 2 {
		t.Fatalf("%v %v", got, err)
	}
	if err := saveSVRFeeds(data, got[1:]); err != nil { // write one again into the second file
		t.Fatal(err)
	}
	both, err := loadSVRFeeds(seed, data)
	if err != nil || len(both) != 2 {
		t.Fatalf("the same feed in two files counts once (case-insensitive): %v %v", both, err)
	}
	if err := os.WriteFile(seed, []byte(`["not an address"]`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadSVRFeeds(seed); err == nil {
		t.Fatal("a bad address must be an error, not a silent skip")
	}
}
