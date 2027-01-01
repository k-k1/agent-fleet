// Package settingsbackup keeps the Agent's own copies of the settings it holds, the preferences and
// the agent instructions, in ~/.config/agent-fleet/settings-backup (ADR 0160 decision 7).
//
// A copy is a file of its own that is never written again. Only what the Console's settings list
// allows in a file is in it (items.json), and a field the secret scan flags is left out.
package settingsbackup

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/fstore"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/memoryx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/userinstr"
)

// Why a copy was made. ReasonChange is the copy the Agent makes by itself; the others come before
// a write that replaces much at once, and that write is refused when its copy fails.
const (
	ReasonChange   = "change"
	ReasonImport   = "import"
	ReasonRestore  = "restore"
	ReasonProposal = "proposal"
)

const (
	// Version of the file.
	Version = 1
	// A sitting at the settings ends after this long without a change.
	quiet = time.Hour
	// How many copies stay, of the two sorts counted apart.
	keepChange, keepBefore = 50, 20

	prefix, suffix = "settings-", ".json"
	timeFormat     = "20060102T150405.000000000Z"
)

// LeftOut names, by fixed names, the kinds of things no copy holds.
var LeftOut = []string{
	"connections", "tokens", "keys", "mcp_servers", "cli_settings", "control_plane_settings",
	"browser_settings", "projects", "assistant_sources", "learned_replies", "prompt_history",
}

// items.json is made from the Console's list (items/agentBackup.test.ts); a test there and one here
// hold it to the shape.
//
//go:embed items.json
var itemsJSON []byte

type itemList struct {
	Prefs        []listed `json:"prefs"`
	Instructions []listed `json:"instructions"`
}

type listed struct {
	// Key is the preference, or the field of the instructions.
	Key string `json:"key"`
	// Items are the entries of the settings list that write it, each with its class.
	Items []struct {
		ID    string `json:"id"`
		Class string `json:"class"`
	} `json:"items"`
}

// classed reports that every item of l has one of the three classes: what has none is not written.
func classed(l listed) bool {
	for _, i := range l.Items {
		if i.Class != "ordinary" && i.Class != "careful" && i.Class != "member" {
			return false
		}
	}
	return len(l.Items) > 0
}

func allowedKeys(ls []listed) map[string]bool {
	out := map[string]bool{}
	for _, l := range ls {
		if classed(l) {
			out[l.Key] = true
		}
	}
	return out
}

var allowed = sync.OnceValues(func() (prefs, instructions map[string]bool) {
	var l itemList
	if err := json.Unmarshal(itemsJSON, &l); err != nil {
		panic("settingsbackup: items.json: " + err.Error())
	}
	return allowedKeys(l.Prefs), allowedKeys(l.Instructions)
})

// State is what the Agent holds, as read for a copy or about to be written.
type State struct {
	Prefs        map[string]any
	Instructions userinstr.State
	// Err says a part could not be read. Such a state is never copied: it would pass for an empty
	// one.
	Err error
}

// Instructions is the instructions of a copy.
type Instructions struct {
	Text    *string          `json:"text,omitempty"`
	Enabled *bool            `json:"enabled,omitempty"`
	Targets map[string]*bool `json:"targets,omitempty"`
}

// File is one copy.
type File struct {
	Version      int            `json:"version"`
	At           string         `json:"at"`
	Reason       string         `json:"reason"`
	Prefs        map[string]any `json:"prefs"`
	Instructions Instructions   `json:"instructions"`
	LeftOut      []string       `json:"left_out"`
}

// held is the part of s a copy is made of.
func held(s State) (map[string]any, Instructions) {
	keys, fields := allowed()
	prefs := map[string]any{}
	for k, v := range s.Prefs {
		if keys[k] {
			prefs[k] = v
		}
	}
	var in Instructions
	if fields["text"] {
		text := s.Instructions.Text
		in.Text = &text
	}
	if fields["enabled"] {
		on := s.Instructions.Enabled()
		in.Enabled = &on
	}
	if fields["targets"] && len(s.Instructions.Prefs.Targets) > 0 {
		in.Targets = s.Instructions.Prefs.Targets
	}
	return prefs, in
}

// Differs reports that a write turning a into b changes something a copy holds. Learned data is in
// no copy, so a save of it alone does not.
func Differs(a, b State) bool {
	ap, ai := held(a)
	bp, bi := held(b)
	return !reflect.DeepEqual(ap, bp) || !reflect.DeepEqual(ai, bi)
}

// strs collects every string of a decoded JSON value, names included: that is what is scanned, as
// an escape in the stored file can hide a value from a scan of its bytes.
func strs(v any, into []string) []string {
	switch t := v.(type) {
	case string:
		return append(into, t)
	case []any:
		for _, e := range t {
			into = strs(e, into)
		}
	case map[string]any:
		for k, e := range t {
			into = strs(e, append(into, k))
		}
	}
	return into
}

func build(before State, reason string, at time.Time) File {
	prefs, in := held(before)
	leftOut := slices.Clone(LeftOut)
	for k, v := range prefs {
		if memoryx.LooksSecret(strings.Join(strs(v, nil), "\n")) {
			delete(prefs, k)
			leftOut = append(leftOut, "secret_scan:prefs."+k)
		}
	}
	if in.Text != nil && memoryx.LooksSecret(*in.Text) {
		in.Text = nil
		leftOut = append(leftOut, "secret_scan:instructions.text")
	}
	// A preference no item of the list allows is named too, so that the file does not pass for all
	// of them.
	keys, _ := allowed()
	for k := range before.Prefs {
		if !keys[k] && !memoryx.LooksSecret(k) {
			leftOut = append(leftOut, "not_listed:prefs."+k)
		}
	}
	sort.Strings(leftOut[len(LeftOut):])
	return File{Version: Version, At: at.Format(time.RFC3339), Reason: reason, Prefs: prefs, Instructions: in, LeftOut: leftOut}
}

// Dir is where the copies are.
func Dir() string { return filepath.Join(paths.AgentConfigDir(), "settings-backup") }

// The marker's modification time is when the settings last changed.
func markerPath() string { return filepath.Join(Dir(), "last-change") }

var (
	// mu serializes the decision, the writing and the pruning of copies.
	mu     sync.Mutex
	failed *Failure

	now      = time.Now
	syncFile = (*os.File).Sync
)

// Failure is the last copy that could not be made, until one is.
type Failure struct {
	At     string `json:"at"`
	Reason string `json:"reason"`
}

// Change is called by every write of the preferences or the instructions, under that write's lock
// and before it. It copies before when this is the first change after an hour without one. The
// write goes on whatever happens here; done is called once it has succeeded.
func Change(before, after State) (done func()) {
	if !Differs(before, after) {
		return func() {}
	}
	mu.Lock()
	defer mu.Unlock()
	if fi, err := os.Stat(markerPath()); err != nil || now().Sub(fi.ModTime()) >= quiet {
		if err := write(before, ReasonChange); err != nil {
			// The hour is not restarted, so the next change tries again.
			return func() {}
		}
	}
	return touch
}

func touch() {
	mu.Lock()
	defer mu.Unlock()
	t := now()
	err := os.Chtimes(markerPath(), t, t)
	if errors.Is(err, os.ErrNotExist) {
		if err = os.MkdirAll(Dir(), 0o700); err == nil {
			if err = fstore.WriteFileAtomic(markerPath(), nil, 0o600); err == nil {
				err = os.Chtimes(markerPath(), t, t)
			}
		}
	}
	if err != nil {
		log.Printf("settings backup: the time of the last change was not recorded: %v", err)
	}
}

// Before copies before ahead of a restore, an import or a proposed change. The caller holds the
// write's lock, calls this only when the write changes what the Agent holds (Differs), and refuses
// the write on an error.
func Before(reason string, before State) error {
	if reason != ReasonImport && reason != ReasonRestore && reason != ReasonProposal {
		return fmt.Errorf("settings backup: unknown reason %q", reason)
	}
	mu.Lock()
	defer mu.Unlock()
	return write(before, reason)
}

// write makes one copy of s, and only then removes the ones over the limit. The caller holds mu.
func write(s State, reason string) (err error) {
	at := now().UTC()
	defer func() {
		if err != nil {
			log.Printf("settings backup: no copy (%s): %v", reason, err)
			failed = &Failure{At: at.Format(time.RFC3339), Reason: reason}
		} else {
			failed = nil
		}
	}()
	if s.Err != nil {
		return s.Err
	}
	b, err := json.MarshalIndent(build(s, reason, at), "", "  ")
	if err != nil {
		return err
	}
	name, err := create(at, reason, append(b, '\n'))
	if err != nil {
		return err
	}
	prune(name, reason == ReasonChange)
	return nil
}

// create puts b under a new name. The file is whole and on disk before it has the name, and a name
// that is taken is not written over.
func create(at time.Time, reason string, b []byte) (string, error) {
	if err := os.MkdirAll(Dir(), 0o700); err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(Dir(), ".new-*") // 0600
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(b)
	if err == nil {
		err = syncFile(tmp)
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", err
	}
	for range 100 {
		name := prefix + at.Format(timeFormat) + "-" + reason + suffix
		err = os.Link(tmp.Name(), filepath.Join(Dir(), name))
		if err == nil {
			d, derr := os.Open(Dir())
			if derr != nil {
				return "", derr
			}
			defer d.Close()
			return name, syncFile(d)
		}
		if !errors.Is(err, os.ErrExist) {
			break
		}
		at = at.Add(time.Nanosecond)
	}
	return "", err
}

// Copy is one copy as Settings lists it. It comes from the name alone: a session can write the
// folder, so nothing in a file is taken as fact.
type Copy struct {
	Name   string `json:"name"`
	At     string `json:"at"`
	Reason string `json:"reason"`
}

func parseName(name string) (Copy, bool) {
	rest, ok1 := strings.CutPrefix(name, prefix)
	rest, ok2 := strings.CutSuffix(rest, suffix)
	stamp, reason, ok3 := strings.Cut(rest, "-")
	at, err := time.Parse(timeFormat, stamp)
	known := reason == ReasonChange || reason == ReasonImport || reason == ReasonRestore || reason == ReasonProposal
	if !ok1 || !ok2 || !ok3 || err != nil || !known {
		return Copy{}, false
	}
	return Copy{Name: name, At: at.Format(time.RFC3339), Reason: reason}, true
}

// list is the copies, newest first.
func list() ([]Copy, error) {
	entries, err := os.ReadDir(Dir()) // sorted by name, so by time
	if errors.Is(err, os.ErrNotExist) {
		return []Copy{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := []Copy{}
	for _, e := range slices.Backward(entries) {
		if c, ok := parseName(e.Name()); ok && e.Type().IsRegular() {
			out = append(out, c)
		}
	}
	return out, nil
}

// prune removes the oldest copies of one sort over its limit, never the one just made.
func prune(made string, ofChange bool) {
	copies, err := list()
	if err != nil {
		log.Printf("settings backup: cannot prune: %v", err)
		return
	}
	left := keepBefore
	if ofChange {
		left = keepChange
	}
	left-- // made
	for _, c := range copies {
		if c.Name == made || (c.Reason == ReasonChange) != ofChange {
			continue
		}
		if left > 0 {
			left--
			continue
		}
		if err := os.Remove(filepath.Join(Dir(), c.Name)); err != nil {
			log.Printf("settings backup: cannot prune: %v", err)
		}
	}
}

// Status is the copies and the last failure.
func Status() ([]Copy, *Failure, error) {
	mu.Lock()
	defer mu.Unlock()
	copies, err := list()
	return copies, failed, err
}
