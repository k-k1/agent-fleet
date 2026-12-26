// Package fstore is the generic "one key = one small value file" store (docs/log/23
// P1-W2). Values live at <base()>/<subdir>/<key><ext>. base is injected when the store
// is built and resolved on every call — never cached, because tests swap HOME out. It
// is the shared implementation behind the seven session-status / pending-* / last-tool
// / *-sid families.
package fstore

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type Store[T any] struct {
	base   func() string // config root (e.g. ~/.config/agent-fleet), resolved per call
	subdir string
	ext    string
	enc    func(T) []byte
	dec    func([]byte) (T, bool)
}

func (s Store[T]) Dir() string { return filepath.Join(s.base(), s.subdir) }

func (s Store[T]) Path(key string) string { return filepath.Join(s.Dir(), key+s.ext) }

// StagingSubdir is the directory inside a store's Dir where Write stages a value before it
// renames it into place. It is a directory so that walkers that count or list the store's
// files (agy's pendingBrainSnapshots counts every non-directory entry) never see a staged
// value, including one orphaned by a writer killed between the create and the rename.
const StagingSubdir = ".staging"

// Write persists v under key. The error is surfaced for the one caller that logs
// it (session-status); everyone else discards it.
//
// The value is staged in StagingSubdir and renamed over the key, so a concurrent Read sees
// the old record or the new one. os.WriteFile truncates first, and a reader landing between
// the truncate and the write got "no record" — for session-status that is "idle", which let
// the pending-peer loop deliver into a turn a permission answer had just resumed (measured:
// 169042 missing reads across 6000 rewrites). Writers include the session-status hook, a
// separate process, so no in-process lock could close that gap.
func (s Store[T]) Write(key string, v T) error {
	staging := filepath.Join(s.Dir(), StagingSubdir)
	if err := os.MkdirAll(staging, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(staging, key+".*") // mode 0600
	if err != nil {
		return err
	}
	_, werr := f.Write(s.enc(v))
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Rename(f.Name(), s.Path(key))
	}
	if werr != nil {
		_ = os.Remove(f.Name())
	}
	return werr
}

// Read returns the stored value; ok=false when the file is missing, empty, or
// fails to decode.
func (s Store[T]) Read(key string) (T, bool) {
	var zero T
	b, err := os.ReadFile(s.Path(key))
	if err != nil || len(b) == 0 {
		return zero, false
	}
	return s.dec(b)
}

// ReadAt is Read with the time the value was written, both of one file: Read and ModTime apart can be
// of two values, or find the second one gone.
func (s Store[T]) ReadAt(key string) (v T, at time.Time, ok bool) {
	f, err := os.Open(s.Path(key))
	if err != nil {
		return v, at, false
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return v, at, false
	}
	b, err := io.ReadAll(f)
	if err != nil || len(b) == 0 {
		return v, at, false
	}
	v, ok = s.dec(b)
	return v, fi.ModTime(), ok
}

// ErrDamaged is wrapped by Load's error for a file that was read and holds no value: empty (values
// are renamed into place whole, so an empty one is damage) or not decodable. A file that could
// not be read at all gives the read's own error instead, which may pass and must not be taken for
// damage: a caller that overwrites a damaged file would overwrite a good one.
var ErrDamaged = errors.New("damaged")

// Load is Read for a caller that must tell "nothing stored" from "stored but unreadable":
// found=false with a nil error is a missing file, and a file that cannot be read, is empty or
// fails to decode is an error (ErrDamaged for the last two).
func (s Store[T]) Load(key string) (v T, found bool, err error) {
	b, err := os.ReadFile(s.Path(key))
	if errors.Is(err, os.ErrNotExist) {
		return v, false, nil
	}
	if err != nil {
		return v, false, err
	}
	if len(b) == 0 {
		return v, false, fmt.Errorf("%s: empty: %w", s.Path(key), ErrDamaged)
	}
	v, ok := s.dec(b)
	if !ok {
		return v, false, fmt.Errorf("%s: undecodable: %w", s.Path(key), ErrDamaged)
	}
	return v, true, nil
}

// Remove deletes key and ignores a failure. A caller that must know the file is gone uses Delete.
func (s Store[T]) Remove(key string) { _ = s.Delete(key) }

// Delete removes key and reports why it could not; a key that is not there is not an error.
func (s Store[T]) Delete(key string) error {
	if err := os.Remove(s.Path(key)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// ModTime is when key was last written. It exists for callers that judge freshness by
// when a value was captured rather than by the value itself (was this pending payload
// written before the resolution recorded in the transcript?). Missing gives ok=false.
func (s Store[T]) ModTime(key string) (time.Time, bool) {
	fi, err := os.Stat(s.Path(key))
	if err != nil {
		return time.Time{}, false
	}
	return fi.ModTime(), true
}

// Strings stores a plain string per key.
func Strings(base func() string, subdir, ext string) Store[string] {
	return Store[string]{
		base: base, subdir: subdir, ext: ext,
		enc: func(v string) []byte { return []byte(v) },
		dec: func(b []byte) (string, bool) { return string(b), true },
	}
}

// JSON stores a JSON-marshalled T per key.
func JSON[T any](base func() string, subdir, ext string) Store[T] {
	return Store[T]{
		base: base, subdir: subdir, ext: ext,
		enc: func(v T) []byte { b, _ := json.Marshal(v); return b },
		dec: func(b []byte) (T, bool) {
			var v T
			if json.Unmarshal(b, &v) != nil {
				return v, false
			}
			return v, true
		},
	}
}

// Raw stores raw bytes per key (a payload passed through verbatim).
func Raw(base func() string, subdir, ext string) Store[[]byte] {
	return Store[[]byte]{
		base: base, subdir: subdir, ext: ext,
		enc: func(v []byte) []byte { return v },
		dec: func(b []byte) ([]byte, bool) { return b, true },
	}
}

// TrimmedStrings is Strings with whitespace-trimmed reads (the *-sid stores,
// whose files may carry a trailing newline from external writers).
func TrimmedStrings(base func() string, subdir string) Store[string] {
	return Store[string]{
		base: base, subdir: subdir,
		enc: func(v string) []byte { return []byte(v) },
		dec: func(b []byte) (string, bool) { return strings.TrimSpace(string(b)), true },
	}
}
