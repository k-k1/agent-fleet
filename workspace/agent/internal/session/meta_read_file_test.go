package session

import (
	"errors"
	"io/fs"
	"testing"
)

// The lifecycle gate admits input to a session without a meta and refuses it when the meta cannot
// be read, so a missing file has to be told apart on every platform.
func TestReadMetaFileOfAMissingMetaIsNotExist(t *testing.T) {
	t.Setenv("AF_SESSIONS_DIR", t.TempDir())
	if _, err := ReadMetaFile("missing"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("err = %v", err)
	}
}
