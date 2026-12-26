package fstore

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStoreRoundTrip(t *testing.T) {
	root := t.TempDir()
	base := func() string { return root }

	ss := Strings(base, "test-str", ".txt")
	if _, ok := ss.Read("a"); ok {
		t.Fatal("missing key must be !ok")
	}
	if err := ss.Write("a", "hello"); err != nil {
		t.Fatalf("write: %v", err)
	}
	if v, ok := ss.Read("a"); !ok || v != "hello" {
		t.Fatalf("read: %q ok=%v", v, ok)
	}
	if !strings.HasSuffix(ss.Path("a"), filepath.Join("test-str", "a.txt")) {
		t.Fatalf("path layout: %s", ss.Path("a"))
	}
	ss.Remove("a")
	if _, ok := ss.Read("a"); ok {
		t.Fatal("removed key must be !ok")
	}

	type payload struct {
		N int `json:"n"`
	}
	js := JSON[payload](base, "test-json", ".json")
	if err := js.Write("k", payload{N: 42}); err != nil {
		t.Fatalf("json write: %v", err)
	}
	if v, ok := js.Read("k"); !ok || v.N != 42 {
		t.Fatalf("json read: %+v ok=%v", v, ok)
	}

	ts := TrimmedStrings(base, "test-sid")
	if err := ts.Write("s", "abc\n"); err != nil {
		t.Fatalf("sid write: %v", err)
	}
	if v, ok := ts.Read("s"); !ok || v != "abc" {
		t.Fatalf("trimmed read: %q ok=%v", v, ok)
	}

	// Empty file reads as absent — the shared "no value" convention.
	rs := Raw(base, "test-raw", ".bin")
	if err := rs.Write("e", nil); err != nil {
		t.Fatalf("raw write: %v", err)
	}
	if _, ok := rs.Read("e"); ok {
		t.Fatal("empty file must read as !ok")
	}
}

// A reader racing a writer sees the old record or the new one, never a missing or empty one.
// The session-status hook writes from another process while the delivery loop and the list
// read; a torn read there answers "idle" for a session that is blocked or working.
func TestWriteIsNeverSeenTorn(t *testing.T) {
	root := t.TempDir()
	type rec struct {
		State string `json:"state"`
		Pad   string `json:"pad"`
	}
	s := JSON[rec](func() string { return root }, "test-torn", ".json")
	pad := strings.Repeat("x", 16<<10) // a write large enough to be observed half-done
	if err := s.Write("k", rec{State: "permission", Pad: pad}); err != nil {
		t.Fatal(err)
	}
	const writes = 500
	done := make(chan struct{})
	var failed int
	go func() {
		defer close(done)
		for i := 0; i < writes; i++ {
			st := "working"
			if i%2 == 0 {
				st = "permission"
			}
			if s.Write("k", rec{State: st, Pad: pad}) != nil {
				failed++
			}
		}
	}()
	torn := 0
	for reading := true; reading; {
		select {
		case <-done:
			reading = false
		default:
		}
		if _, ok := s.Read("k"); !ok {
			torn++
		}
	}
	if failed > 0 {
		t.Fatalf("%d of %d rewrites failed", failed, writes)
	}
	if got, ok := s.Read("k"); !ok || got.State != "working" {
		t.Fatalf("after the rewrites: %+v ok=%v, want the last one (working)", got.State, ok)
	}
	if torn > 0 {
		t.Fatalf("%d reads saw no record while it was being rewritten", torn)
	}
	if staged, _ := os.ReadDir(filepath.Join(s.Dir(), StagingSubdir)); len(staged) != 0 {
		t.Fatalf("staging holds %d files after successful writes, want none", len(staged))
	}
}

// A writer killed between staging and the rename leaves its file in StagingSubdir; the
// store's own directory still lists the keys alone, so a walker that counts its files
// (agy's pendingBrainSnapshots) is not thrown off.
func TestOrphanedStagingIsNotAStoreEntry(t *testing.T) {
	root := t.TempDir()
	s := TrimmedStrings(func() string { return root }, "test-orphan")
	if err := s.Write("sid1", "x"); err != nil {
		t.Fatal(err)
	}
	orphan, err := os.CreateTemp(filepath.Join(s.Dir(), StagingSubdir), "sid2.*")
	if err != nil {
		t.Fatal(err)
	}
	orphan.Close()
	ents, _ := os.ReadDir(s.Dir())
	var files []string
	for _, e := range ents {
		if !e.IsDir() {
			files = append(files, e.Name())
		}
	}
	if len(files) != 1 || files[0] != "sid1" {
		t.Fatalf("store dir files = %v, want [sid1]", files)
	}
}

func TestLoadTellsMissingFromUnreadable(t *testing.T) {
	root := t.TempDir()
	js := JSON[struct{ N int }](func() string { return root }, "j", ".json")
	if _, found, err := js.Load("nope"); found || err != nil {
		t.Errorf("missing: found=%v err=%v, want neither", found, err)
	}
	if err := js.Write("k", struct{ N int }{42}); err != nil {
		t.Fatal(err)
	}
	if v, found, err := js.Load("k"); !found || err != nil || v.N != 42 {
		t.Errorf("stored: %+v found=%v err=%v", v, found, err)
	}
	for name, content := range map[string]string{"empty": "", "garbage": "{nope"} {
		if err := os.WriteFile(js.Path("k"), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, found, err := js.Load("k"); found || !errors.Is(err, ErrDamaged) {
			t.Errorf("%s: found=%v err=%v, want ErrDamaged", name, found, err)
		}
	}
	// A file that cannot be read is not damage: the read may pass, and the file be good.
	if err := os.Remove(js.Path("k")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(js.Path("k"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, found, err := js.Load("k"); found || err == nil || errors.Is(err, ErrDamaged) {
		t.Errorf("unreadable: found=%v err=%v, want an error that is not ErrDamaged", found, err)
	}
}

// Delete tells a failed unlink from a key that was never there.
func TestDeleteReportsAFailedUnlink(t *testing.T) {
	dir := t.TempDir()
	ss := Strings(func() string { return dir }, "del", ".txt")
	if err := ss.Delete("missing"); err != nil {
		t.Fatalf("deleting a missing key = %v, want nil", err)
	}
	if err := ss.Write("a", "x"); err != nil {
		t.Fatal(err)
	}
	if err := ss.Delete("a"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	// A non-empty directory in the key's place cannot be unlinked.
	if err := os.MkdirAll(filepath.Join(ss.Path("b"), "child"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := ss.Delete("b"); err == nil {
		t.Fatal("deleting an unremovable path = nil, want its error")
	}
}

func TestReadAt(t *testing.T) {
	dir := t.TempDir()
	s := Strings(func() string { return dir }, "x", ".txt")
	if _, _, ok := s.ReadAt("k"); ok {
		t.Fatal("read a value nobody wrote")
	}
	if err := s.Write("k", "v"); err != nil {
		t.Fatal(err)
	}
	want, _ := s.ModTime("k")
	if v, at, ok := s.ReadAt("k"); !ok || v != "v" || !at.Equal(want) || at.IsZero() {
		t.Fatalf("%q %v %v, want %v", v, at, ok, want)
	}
}
