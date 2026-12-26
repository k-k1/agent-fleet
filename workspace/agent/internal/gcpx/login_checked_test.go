package gcpx

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Landed takes a missing profile for a changed one, so a failed read must be told apart from it.
func TestStateCheckedTellsAFailedRead(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	b := loginBackend{}
	if _, err := b.StateChecked("af-dev"); err == nil {
		t.Fatal("a missing index reads as a removed profile")
	}
	root := ConfigRoot()
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, stateFile)
	if err := os.WriteFile(path, []byte(`{"dev":{"id":"p1"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	held, err := b.StateChecked("af-dev")
	if err != nil || held.Profile == "" {
		t.Fatalf("%+v %v", held, err)
	}
	if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if cur, err := b.StateChecked("af-dev"); err != nil || !b.Landed(cur, held, time.Now()) {
		t.Fatalf("%+v %v: want a removed profile to settle its request", cur, err)
	}
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if cur, err := b.StateChecked("af-dev"); err == nil || !b.Landed(cur, held, time.Now()) {
		t.Fatalf("%+v %v: want an error where the state alone reads as landed", cur, err)
	}
}
