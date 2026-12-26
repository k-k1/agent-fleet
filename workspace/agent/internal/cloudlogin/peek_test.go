package cloudlogin

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

type peekBackend struct{ Backend[string] }

func (peekBackend) State(string) string                      { return "s" }
func (peekBackend) Landed(cur, rec string, _ time.Time) bool { return cur != rec }

type checkedPeekBackend struct{ peekBackend }

func (checkedPeekBackend) StateChecked(string) (string, error) { return "", errors.New("io") }

// Sweep answers nothing and deletes the file for each of the unreadable cases here.
func TestPeekSettlesNothingAndSaysWhatItCouldNotRead(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s := &Store[string]{Dir: "peek-test", Backend: peekBackend{}}
	now := time.Now()
	if got, err := s.Peek(now); err != nil || got != nil || s.HasRequests() {
		t.Fatalf("no directory: %v %v", got, err)
	}
	if err := os.MkdirAll(s.dir(), 0o700); err != nil {
		t.Fatal(err)
	}
	put := func(name string, r Request[string]) string {
		t.Helper()
		p := filepath.Join(s.dir(), name+".request.json")
		if err := writeJSONFile(p, r); err != nil {
			t.Fatal(err)
		}
		return p
	}
	at := now.Format(time.RFC3339Nano)
	put("a", Request[string]{ID: "a", Key: "a", FirstAt: at, LastAt: at, Snapshot: "s"})
	settled := put("b", Request[string]{ID: "b", Key: "b", FirstAt: at, LastAt: at, Snapshot: "old"})
	expired := put("c", Request[string]{ID: "c", Key: "c", FirstAt: at, LastAt: now.Add(-2 * RequestTTL).Format(time.RFC3339Nano), Snapshot: "s"})
	if got, err := s.Peek(now); err != nil || len(got) != 1 || got[0].ID != "a" || !s.HasRequests() {
		t.Fatalf("%+v %v", got, err)
	}
	// A state that could not be read is not a login that landed.
	unread := &Store[string]{Dir: "peek-test", Backend: checkedPeekBackend{}}
	if got, err := unread.Peek(now); err == nil {
		t.Fatalf("a state that cannot be read: %+v", got)
	}
	undated := put("e", Request[string]{ID: "e", Key: "e", FirstAt: at, LastAt: "?", Snapshot: "s"})
	if got, err := s.Peek(now); err == nil {
		t.Fatalf("a damaged request: %+v", got)
	}
	if err := os.Remove(undated); err != nil {
		t.Fatal(err)
	}
	broken := filepath.Join(s.dir(), "d.request.json")
	if err := os.WriteFile(broken, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Peek(now); err == nil {
		t.Fatalf("a request that cannot be read: %+v", got)
	}
	for _, p := range []string{settled, expired, broken} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("Peek removed a request: %v", err)
		}
	}
}
