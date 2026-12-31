package uiprefs

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
)

// The conditional write (ADR 0160 decision 3): a request names the places it changes, each with the
// value its sender saw and the new one, and nothing is written when one of them holds another value
// now. A tab with an old copy can therefore not undo what another tab saved.

// writeMu makes "read, compare, write" one step. Every writer of the file in this process holds it.
var writeMu sync.Mutex

// Lock takes the write lock and returns its release. Readers need none: WriteAtomic replaces the
// file in one rename.
func Lock() (unlock func()) {
	writeMu.Lock()
	return writeMu.Unlock
}

// Limits of one edit. A place is a key and the names below it, never an index into a list.
const (
	maxEditChanges = 512
	maxEditDepth   = 8
	// MaxEditBytes bounds a request: every changed value travels twice, before and after.
	MaxEditBytes = 4 * MaxBytes
)

// Change is one place in the preferences. An absent Was says that the sender saw nothing there; an
// absent Now removes it.
type Change struct {
	Path []string        `json:"path"`
	Was  json.RawMessage `json:"was,omitempty"`
	Now  json.RawMessage `json:"now,omitempty"`
}

// ErrBadEdit is a request that names no place, or two that overlap.
var ErrBadEdit = errors.New("bad edit")

// ConflictError names the places that hold another value than the sender saw.
type ConflictError struct{ Paths [][]string }

func (e *ConflictError) Error() string {
	names := make([]string, len(e.Paths))
	for i, p := range e.Paths {
		names[i] = strings.Join(p, ".")
	}
	return "changed since it was read: " + strings.Join(names, ", ")
}

type edit struct {
	path     []string
	was, now any
}

// Apply returns prefs with every change made, or an error and no change at all. prefs itself is
// left as it is.
func Apply(prefs map[string]any, changes []Change) (map[string]any, error) {
	edits, err := parseChanges(changes)
	if err != nil {
		return nil, err
	}
	var conflict ConflictError
	for _, e := range edits {
		if !reflect.DeepEqual(valueAt(prefs, e.path), e.was) {
			conflict.Paths = append(conflict.Paths, e.path)
		}
	}
	if len(conflict.Paths) > 0 {
		return nil, &conflict
	}
	out := prefs
	for _, e := range edits {
		out = with(out, e.path, e.now)
	}
	return out, nil
}

func parseChanges(changes []Change) ([]edit, error) {
	if len(changes) == 0 || len(changes) > maxEditChanges {
		return nil, fmt.Errorf("%w: between 1 and %d changes", ErrBadEdit, maxEditChanges)
	}
	edits := make([]edit, 0, len(changes))
	for _, c := range changes {
		if len(c.Path) == 0 || len(c.Path) > maxEditDepth || c.Path[0] == "" {
			return nil, fmt.Errorf("%w: a path has 1 to %d names", ErrBadEdit, maxEditDepth)
		}
		for _, e := range edits {
			if n := min(len(e.path), len(c.Path)); reflect.DeepEqual(e.path[:n], c.Path[:n]) {
				return nil, fmt.Errorf("%w: %s is named twice", ErrBadEdit, strings.Join(c.Path[:n], "."))
			}
		}
		e := edit{path: c.Path}
		for _, v := range []struct {
			raw json.RawMessage
			to  *any
		}{{c.Was, &e.was}, {c.Now, &e.now}} {
			if len(v.raw) == 0 {
				continue
			}
			if err := json.Unmarshal(v.raw, v.to); err != nil {
				return nil, fmt.Errorf("%w: %s", ErrBadEdit, err)
			}
		}
		edits = append(edits, e)
	}
	return edits, nil
}

// blocked stands for a place below something that is not an object. It equals no value a sender can
// name, so a change there is a conflict instead of replacing what is in the way.
type blocked struct{}

// valueAt reads a place. nil is "nothing there": a stored null is read as absent everywhere else
// (the accessors here, the Console's hydrate), so the two compare as equal.
func valueAt(prefs map[string]any, path []string) any {
	var v any = prefs
	for _, name := range path {
		if v == nil {
			return nil
		}
		m, ok := v.(map[string]any)
		if !ok {
			return blocked{}
		}
		v = m[name]
	}
	return v
}

// with returns m with the place set, or removed when v is nil. Only the maps on the way are copied.
func with(m map[string]any, path []string, v any) map[string]any {
	out := make(map[string]any, len(m)+1)
	for k, x := range m {
		out[k] = x
	}
	name := path[0]
	if len(path) == 1 {
		if v == nil {
			delete(out, name)
		} else {
			out[name] = v
		}
		return out
	}
	child, _ := out[name].(map[string]any)
	if child == nil && v == nil {
		return out // nothing to remove: do not leave an empty object behind
	}
	out[name] = with(child, path[1:], v)
	return out
}

// ReadForWrite is Read for a caller that is about to write the whole file back from what it read.
// Read answers an empty object for a file it could not read, and writing that back would erase the
// member's settings: here it is an error. A file that is not a JSON object cannot be saved over in
// any other way, so it counts as empty, and broken holds its bytes for the caller to put aside
// (Keep) when it does write.
func ReadForWrite() (prefs map[string]any, broken []byte, err error) {
	// The file WriteAtomic will replace, found the same way.
	path, err := resolveLink(Path())
	var fi os.FileInfo
	if err == nil {
		fi, err = os.Stat(path)
	}
	if errors.Is(err, os.ErrNotExist) { // the file, or its directory: nothing was ever saved
		return map[string]any{}, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("%s is not a regular file", path)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	if len(bytes.TrimSpace(b)) == 0 {
		return map[string]any{}, nil, nil
	}
	if json.Unmarshal(b, &prefs) == nil && prefs != nil {
		return prefs, nil, nil
	}
	return map[string]any{}, b, nil
}

// Encode is the JSON to store. Without the HTML escapes of json.Marshal, which would push a file
// of many "<" and "&" over MaxBytes although the member added nothing. It fails on what Read could
// not read back (nesting past the decoder's limit).
func Encode(prefs map[string]any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(prefs); err != nil {
		return nil, err
	}
	out := bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
	if !json.Valid(out) {
		return nil, fmt.Errorf("%w: nested too deep", ErrBadEdit)
	}
	return out, nil
}

// BrokenPath is where the last preferences file that was not JSON is kept (Keep).
func BrokenPath() string { return Path() + ".broken" }

// Kept is a copy of the preferences from before a save. It is on disk before the save starts and gets
// its name only once the save is done: a save that fails leaves the copy from the accident before,
// and one that succeeds always leaves what it replaced.
type Kept struct{ tmp, name string }

// Keep writes b beside the preferences under a name of its own, to become name.
func Keep(name string, b []byte) (*Kept, error) {
	if len(b) == 0 {
		return nil, errors.New("nothing could be read")
	}
	tmp, err := writeTemp(filepath.Dir(name), b)
	if err != nil {
		return nil, err
	}
	return &Kept{tmp, name}, nil
}

// Commit gives the copy its name and answers where it is, which is the first name when the second
// cannot be taken. A link at name is replaced, not followed: it may lead to the preferences.
func (k *Kept) Commit() string {
	if leadsToPrefs(k.name) || os.Rename(k.tmp, k.name) != nil {
		return k.tmp
	}
	return k.name
}

// leadsToPrefs reports whether the preferences are reached through name, so that a copy put there
// would become the preferences. When in doubt, true.
func leadsToPrefs(name string) bool {
	// A directory, or a link to one, may be on the way to any name of the chain.
	if fi, err := os.Stat(name); err == nil && fi.IsDir() {
		return true
	}
	dir, err := filepath.EvalSymlinks(filepath.Dir(name))
	if err != nil {
		return true
	}
	chain, err := linkChain(Path())
	if err != nil || slices.Contains(chain, filepath.Join(dir, filepath.Base(name))) {
		return true
	}
	// One entry can have two spellings: a bind mount, or a volume that ignores case.
	at, err := os.Lstat(name)
	if err != nil {
		return !errors.Is(err, os.ErrNotExist)
	}
	return slices.ContainsFunc(chain, func(p string) bool {
		fi, err := os.Lstat(p)
		return err != nil || os.SameFile(at, fi)
	})
}

// Drop removes the copy again, after a save that failed.
func (k *Kept) Drop() { _ = os.Remove(k.tmp) }
