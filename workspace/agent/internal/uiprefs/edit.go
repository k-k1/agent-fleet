package uiprefs

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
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
// member's settings. A file that is not a JSON object cannot be saved over in any other way, so it is put
// aside and counts as empty.
func ReadForWrite() (map[string]any, error) {
	b, err := os.ReadFile(Path())
	if errors.Is(err, os.ErrNotExist) || (err == nil && len(bytes.TrimSpace(b)) == 0) {
		return map[string]any{}, nil
	}
	if err != nil {
		return nil, err
	}
	var obj map[string]any
	if json.Unmarshal(b, &obj) == nil && obj != nil {
		return obj, nil
	}
	if err := os.WriteFile(Path()+".broken", b, 0o600); err != nil {
		return nil, err
	}
	return map[string]any{}, nil
}
