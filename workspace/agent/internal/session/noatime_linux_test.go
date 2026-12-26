package session

import (
	"errors"
	"io/fs"
	"os"
	"syscall"
	"testing"
	"time"
)

// Reading a meta leaves its atime alone: the update waits for the journal of a busy disk, and a
// typed key waits for the read (#7069).
func TestReadingAMetaDoesNotUpdateItsAtime(t *testing.T) {
	t.Setenv("AF_SESSIONS_DIR", t.TempDir())
	old := time.Unix(1000, 0)
	atimeAfter := func(read func()) time.Time {
		t.Helper()
		WriteMeta(Meta{Name: "a"})
		if err := os.Chtimes(MetaPath("a"), old, time.Now()); err != nil {
			t.Fatal(err)
		}
		read()
		fi, err := os.Stat(MetaPath("a"))
		if err != nil {
			t.Fatal(err)
		}
		st := fi.Sys().(*syscall.Stat_t)
		return time.Unix(int64(st.Atim.Sec), int64(st.Atim.Nsec))
	}
	if atimeAfter(func() { _, _ = os.ReadFile(MetaPath("a")) }).Equal(old) {
		t.Skip("control: this filesystem does not update the atime on a read")
	}
	for name, read := range map[string]func(){
		"ReadMeta": func() {
			if _, ok := ReadMeta("a"); !ok {
				t.Error("ReadMeta: not found")
			}
		},
		"ReadMetaState": func() {
			if _, st := ReadMetaState("a"); st != MetaOK {
				t.Errorf("ReadMetaState = %v", st)
			}
		},
		"ReadMetaFile": func() {
			if _, err := ReadMetaFile("a"); err != nil {
				t.Error(err)
			}
		},
	} {
		if at := atimeAfter(read); !at.Equal(old) {
			t.Errorf("%s moved the atime to %v", name, at)
		}
	}
	if _, err := ReadMetaFile("missing"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a missing meta: %v", err)
	}
}
