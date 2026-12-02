package usagestore

import (
	"github.com/k-k1/agent-fleet/workspace/agent/internal/limitepoch"
	"os"
	"strings"
	"testing"
	"time"
)

type reading struct {
	Pct int `json:"pct"`
}

// restart drops the in-memory copy, as a new Agent process would start without it.
func restart() {
	mu.Lock()
	loadedAt = ""
	mu.Unlock()
}

func TestRecordSurvivesRestart(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	at := time.Now().Add(-time.Hour).Truncate(time.Second)
	Record("muse", "a@example.com", at, reading{Pct: 7})
	restart()
	var r reading
	got, ok := Load("muse", "a@example.com", &r)
	if !ok || r.Pct != 7 || !got.Equal(at) {
		t.Fatalf("after restart: ok=%v pct=%d at=%v, want 7 observed at %v", ok, r.Pct, got, at)
	}
	b, err := os.ReadFile(storePath())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "a@example.com") {
		t.Error("the store holds the account identity in the clear")
	}
}

func TestOlderObservationNeverOverwrites(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	now := time.Now().Truncate(time.Second)
	Record("copilot", "tok", now.Add(-time.Minute), reading{Pct: 30})
	Record("copilot", "tok", now.Add(-time.Hour), reading{Pct: 10})
	var r reading
	if _, ok := Load("copilot", "tok", &r); !ok || r.Pct != 30 {
		t.Fatalf("pct = %d ok=%v, want the newer 30", r.Pct, ok)
	}
	Record("copilot", "tok", now, reading{Pct: 40})
	if _, ok := Load("copilot", "tok", &r); !ok || r.Pct != 40 {
		t.Fatalf("pct = %d ok=%v, want the newest 40", r.Pct, ok)
	}
}

func TestSameObservationIsNotRewritten(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	at := time.Now().Add(-time.Minute).Truncate(time.Second)
	Record("claude", "acct", at, reading{Pct: 5})
	if err := os.Remove(storePath()); err != nil {
		t.Fatal(err)
	}
	Record("claude", "acct", at, reading{Pct: 5})
	if _, err := os.Stat(storePath()); err == nil {
		t.Error("re-recording an unchanged observation wrote the file again")
	}
}

func TestAnotherAccountIsNotServed(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	Record("agy", "a@example.com", time.Now().Add(-time.Hour), reading{Pct: 50})
	var r reading
	if _, ok := Load("agy", "b@example.com", &r); ok {
		t.Fatal("a reading stored under account a was served to account b")
	}
	// Asking about b did not make b the current account: a late reader cannot sign anyone in.
	if _, ok := Load("agy", "a@example.com", &r); !ok {
		t.Fatal("a lookup for another account moved the ledger")
	}
	// The Agent recognising b (a real sign-in) and then a again: a's old reading does not come
	// back, because it predates a's new sighting, which is the same rule the limit board applies.
	limitepoch.Current("agy", "b@example.com", time.Now())
	limitepoch.Current("agy", "a@example.com", time.Now())
	if _, ok := Load("agy", "a@example.com", &r); ok {
		t.Fatal("a reading from before the re-login was served")
	}
}

// Recording under an account the ledger no longer holds is refused, and issues no login: the
// ledger still says b afterwards.
func TestRecordNeverSignsAnAccountIn(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	bStamp, _ := limitepoch.Current("agy", "b@example.com", time.Now().Add(-time.Hour))
	limitepoch.Current("agy", "a@example.com", time.Now().Add(-time.Hour)) // a first, then b below
	limitepoch.Current("agy", "b@example.com", time.Now().Add(-time.Minute))
	before, _ := limitepoch.Lookup("agy", "b@example.com", time.Now())
	Record("agy", "a@example.com", time.Now(), reading{Pct: 1}) // a late reader of the old account
	after, ok := limitepoch.Lookup("agy", "b@example.com", time.Now())
	if !ok || after.Seen != before.Seen || bStamp.Epoch != after.Epoch {
		t.Fatalf("a late Record changed the ledger: before=%+v after=%+v ok=%v", before, after, ok)
	}
}

func TestNoObservationTimeIsNotRecorded(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	Record("muse", "a", time.Time{}, reading{Pct: 1})
	var r reading
	if _, ok := Load("muse", "a", &r); ok {
		t.Fatal("a reading without an observation time was stored")
	}
}

func TestKindsAreIndependent(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	at := time.Now().Add(-time.Minute)
	Record("muse", "a", at, reading{Pct: 1})
	Record("copilot", "b", at, reading{Pct: 2})
	restart()
	var m, c reading
	if _, ok := Load("muse", "a", &m); !ok || m.Pct != 1 {
		t.Errorf("muse: %+v ok=%v", m, ok)
	}
	if _, ok := Load("copilot", "b", &c); !ok || c.Pct != 2 {
		t.Errorf("copilot: %+v ok=%v", c, ok)
	}
}

// A kind that cannot name its account must not share one entry between every such account.
func TestEmptyIdentityUsesNoStore(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	Record("agy", "", time.Now().Add(-time.Minute), reading{Pct: 3})
	var r reading
	if _, ok := Load("agy", "", &r); ok {
		t.Fatal("a reading was stored and served under an empty identity")
	}
	if _, err := os.Stat(storePath()); err == nil {
		t.Error("an empty identity wrote the store")
	}
}

// parked is a value whose encoding waits for the test: the window between Record's admission by
// the ledger and its write.
type parked struct {
	started chan struct{}
	release chan struct{}
}

func (p parked) MarshalJSON() ([]byte, error) {
	close(p.started)
	<-p.release
	return []byte(`{"pct":99}`), nil
}

// A Record that passed the ledger's check for account A and then stalled must not overwrite the
// entry of account B that was recognised and stored meanwhile.
func TestStalledRecordOfThePreviousAccountIsDiscarded(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	limitepoch.Current("k", "a", time.Now().Add(-time.Hour))
	p := parked{started: make(chan struct{}), release: make(chan struct{})}
	done := make(chan struct{})
	go func() { Record("k", "a", time.Now(), p); close(done) }()
	<-p.started
	limitepoch.Current("k", "b", time.Now().Add(-time.Minute)) // b is recognised
	Record("k", "b", time.Now(), reading{Pct: 5})
	close(p.release)
	<-done
	var r reading
	if _, ok := Load("k", "b", &r); !ok || r.Pct != 5 {
		t.Fatalf("b's entry = ok:%v %+v, want b's own 5 (a's stalled record overwrote it)", ok, r)
	}
}

// A push that arrives under a newly signed-in account, with nothing else having noticed the
// switch, is kept under that account; a late reading of the previous account is still refused.
func TestRecordRecognisingKeepsTheFirstPushOfANewAccount(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	who := "a"
	id := func() string { return who }
	limitepoch.Current("k", "a", time.Now().Add(-time.Hour))
	RecordRecognising("k", id, time.Now(), reading{Pct: 1})
	who = "b"
	time.Sleep(5 * time.Millisecond)
	RecordRecognising("k", id, time.Now(), reading{Pct: 2}) // the ledger still says a
	RecordRecognising("k", id, time.Now().Add(time.Second), reading{Pct: 3})
	var r reading
	if _, ok := Load("k", "b", &r); !ok || r.Pct != 3 {
		t.Fatalf("b's pushes = ok:%v %+v, want the later one kept after restart", ok, r)
	}
	if _, ok := Load("k", "a", &r); ok {
		t.Fatal("a is still served after b was recognised")
	}
}
