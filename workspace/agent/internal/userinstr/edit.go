package userinstr

// The conditional write (ADR 0160 decision 3): a request names what it changes, each with the value
// its sender saw and the new one, and nothing is written when one of them holds another value now.
//
// The text and the switches live in two files, so what a save changes is first written to
// pendingPath. That one rename is the commit: Load answers it from then on, and the files are
// brought up to it afterwards (here, or by the next Recover after a failure).
//
// The journal also records what each file it changes held before. A file holding neither that nor
// the new content was written since (by an older Agent, which does not read the journal, or by a
// session), and the journal is then set aside instead of written over it.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
)

// MaxEditTargets bounds the kinds one edit may name.
const MaxEditTargets = 64

// TextChange is the text as the sender saw it and as it should be.
type TextChange struct {
	Was *string `json:"was"`
	Now *string `json:"now"`
}

// SwitchChange is a switch as the sender saw it (unset reads as on) and as it should be.
type SwitchChange struct {
	Was *bool `json:"was"`
	Now *bool `json:"now"`
}

// Changes is one edit: only what it names is compared and written.
type Changes struct {
	Text    *TextChange             `json:"text,omitempty"`
	Enabled *SwitchChange           `json:"enabled,omitempty"`
	Targets map[string]SwitchChange `json:"targets,omitempty"`
}

// ErrBadEdit is an edit that names nothing, or names something without both values.
var ErrBadEdit = errors.New("bad edit")

// ErrConflict is an edit whose sender saw another value than the one stored now.
var ErrConflict = errors.New("instructions changed since they were read")

func pendingPath() string { return filepath.Join(paths.AgentConfigDir(), "user-notes.pending.json") }

// A set-aside journal is named by the time it was set aside, so the names sort by age.
const keptPrefix, keptTime = "user-notes.not-applied-", "20060102T150405.000000000"

// pendingState holds only the halves a save changes: a file it does not change is left as whoever
// wrote it last has it, and is not held to the size limit again.
type pendingState struct {
	Text     *string `json:"text,omitempty"`
	TextWas  string  `json:"text_was,omitempty"`
	Prefs    *Prefs  `json:"prefs,omitempty"`
	PrefsWas string  `json:"prefs_was,omitempty"`
}

// fingerprint tells one file content from another; "" is no file.
func fingerprint(b []byte) string {
	if b == nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

type files struct {
	State
	textRaw, prefsRaw []byte
	// pending is the journal, and stale says its files were written since.
	pending *pendingState
	stale   bool
}

// betweenReads is a test hook, called between the reads of one snapshot.
var betweenReads func()

// snapshot reads the two files and the journal. The caller holds mu.
func snapshot() (files, error) {
	var f files
	var errs []error
	var err error
	if f.textRaw, err = readIfThere(notesPath()); err != nil {
		errs = append(errs, err)
	}
	f.Text = string(f.textRaw)
	if betweenReads != nil {
		betweenReads()
	}
	if f.prefsRaw, err = readIfThere(prefsPath()); err != nil {
		errs = append(errs, err)
	} else if f.prefsRaw != nil {
		if err = decodeObject(prefsPath(), f.prefsRaw, &f.Prefs); err != nil {
			errs = append(errs, err)
		}
	}
	raw, err := readIfThere(pendingPath())
	if err == nil && raw != nil {
		var p pendingState
		if err = decodeObject(pendingPath(), raw, &p); err == nil && p.Text == nil && p.Prefs == nil {
			err = fmt.Errorf("%w: %s holds no save", ErrUnreadable, pendingPath())
		}
		if err == nil {
			f.pending = &p
		}
	}
	if err != nil {
		errs = append(errs, err)
	}
	if p := f.pending; p != nil && len(errs) == 0 {
		var after []byte
		if p.Text != nil {
			if h := fingerprint(f.textRaw); h != p.TextWas && h != fingerprint(textBytes(*p.Text)) {
				f.stale = true
			}
		}
		if p.Prefs != nil {
			if after, err = prefsBytes(*p.Prefs); err != nil {
				return f, err
			}
			if h := fingerprint(f.prefsRaw); h != p.PrefsWas && h != fingerprint(after) {
				f.stale = true
			}
		}
		if !f.stale {
			if p.Text != nil {
				f.Text = string(textBytes(*p.Text))
			}
			if p.Prefs != nil {
				f.Prefs = *p.Prefs
			}
		}
	}
	return f, errors.Join(errs...)
}

// Recover finishes a save that stopped after its commit. Nothing to do is not an error. Files that
// cannot be read are left as they are, the journal with them.
func Recover() error {
	mu.Lock()
	defer mu.Unlock()
	return recoverLocked()
}

func recoverLocked() error {
	f, err := snapshot()
	if err != nil || f.pending == nil {
		return err
	}
	if f.stale {
		return setAside()
	}
	return apply(*f.pending)
}

// apply copies a journal into its files and removes it.
func apply(p pendingState) error {
	if p.Text != nil {
		if err := writeOrRemove(notesPath(), textBytes(*p.Text)); err != nil {
			return err
		}
	}
	if p.Prefs != nil {
		b, err := prefsBytes(*p.Prefs)
		if err != nil {
			return err
		}
		if err := writeFile(prefsPath(), b, 0o600); err != nil {
			return err
		}
	}
	return writeOrRemove(pendingPath(), nil)
}

// setAside keeps a journal that no longer applies under its own name, dated now (see KeptSave).
func setAside() error {
	now := time.Now()
	kept := filepath.Join(paths.AgentConfigDir(), keptPrefix+now.UTC().Format(keptTime)+".json")
	if err := os.Chtimes(pendingPath(), now, now); err != nil {
		return err
	}
	if err := os.Rename(pendingPath(), kept); err != nil {
		return err
	}
	log.Printf("user instructions: the files were written after an unfinished save; it was not applied and is kept in %s", kept)
	return syncDir(filepath.Dir(kept))
}

// KeptSave is the path of the newest save that was set aside, while the member has not saved over
// it since; "" for none.
func KeptSave() string {
	entries, err := os.ReadDir(paths.AgentConfigDir()) // sorted by name
	if err != nil {
		return ""
	}
	newest := ""
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), keptPrefix) {
			newest = filepath.Join(paths.AgentConfigDir(), e.Name())
		}
	}
	kept, err := os.Stat(newest)
	if err != nil {
		return ""
	}
	for _, path := range []string{notesPath(), prefsPath()} {
		if fi, err := os.Stat(path); err == nil && fi.ModTime().After(kept.ModTime()) {
			return ""
		}
	}
	return newest
}

// Edit applies c when every value it names still is what its sender saw, and writes all of it or
// none. A value that already equals the new one also passes, so that sending the same edit again
// (the answer was lost) is not a conflict. ErrConflict, ErrTooLarge, ErrUnreadable and ErrBadEdit
// leave the state as it was.
//
// before is called under the lock once the edit is accepted and before anything is written, with the
// state as it is and as it will be; what it returns is called when the save is done. It must not
// call into this package.
func Edit(c Changes, before ...func(old, next State) (done func())) error {
	if err := c.check(); err != nil {
		return err
	}
	mu.Lock()
	defer mu.Unlock()
	// An earlier save must be in the files before they are compared with and written over.
	if err := recoverLocked(); err != nil {
		return err
	}
	cur, next, err := compareLocked(c)
	if err != nil {
		return err
	}
	b, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		return err
	}
	var done []func()
	for _, f := range before {
		done = append(done, f(cur.State, will(cur.State, next)))
	}
	if err := writeFile(pendingPath(), append(b, '\n'), 0o600); err != nil {
		return err
	}
	if afterCommit != nil {
		afterCommit()
	}
	// The files are looked at once more before they are written: one written since they were
	// compared (by a session, which takes no lock) makes this a conflict, and this save, which
	// its sender still holds, is withdrawn rather than set aside.
	f, err := snapshot()
	if err == nil && f.stale {
		err = ErrConflict
	}
	if err != nil {
		if rerr := writeOrRemove(pendingPath(), nil); rerr != nil {
			return errors.Join(err, rerr)
		}
		return err
	}
	// From here the new state is what Load answers, so a failure to copy it into the two files is
	// not a failed save.
	if err := apply(next); err != nil {
		log.Printf("user instructions: the save is kept in %s until the files can be written: %v", pendingPath(), err)
	}
	for _, d := range done {
		d()
	}
	return nil
}

// compareLocked holds c against the files, and answers them and what c would write.
func compareLocked(c Changes) (cur files, next pendingState, err error) {
	cur, err = snapshot()
	if err != nil {
		return cur, next, err
	}
	if t := c.Text; t != nil {
		now := stored(*t.Now)
		// Measured before a body of blanks becomes no body: over the limit it must not clear one.
		size := len(normalize(*t.Now))
		// []rune turns each invalid byte into U+FFFD, which is what the sender was shown.
		if have := string([]rune(cur.Text)); have != *t.Was && have != now {
			return cur, next, ErrConflict
		}
		if size > MaxBytes {
			return cur, next, ErrTooLarge
		}
		next.Text, next.TextWas = &now, fingerprint(cur.textRaw)
	}
	if c.Enabled != nil || len(c.Targets) > 0 {
		prefs := Prefs{Enabled: cur.Prefs.Enabled, Targets: map[string]*bool{}}
		for k, v := range cur.Prefs.Targets {
			prefs.Targets[k] = v
		}
		if e := c.Enabled; e != nil {
			if have := cur.Enabled(); have != *e.Was && have != *e.Now {
				return cur, next, ErrConflict
			}
			prefs.Enabled = e.Now
		}
		for kind, t := range c.Targets {
			if have := cur.TargetOn(kind); have != *t.Was && have != *t.Now {
				return cur, next, ErrConflict
			}
			prefs.Targets[kind] = t.Now
		}
		next.Prefs, next.PrefsWas = &prefs, fingerprint(cur.prefsRaw)
	}
	return cur, next, nil
}

// will is the state once next is written over old.
func will(old State, next pendingState) State {
	if next.Text != nil {
		old.Text = *next.Text
	}
	if next.Prefs != nil {
		old.Prefs = *next.Prefs
	}
	return old
}

// Check is Edit without the write: the same conflicts and limits, and the state before and after.
// For a caller that has to decide something else before it calls Edit, under a lock that keeps
// other callers of Edit out until then.
func Check(c Changes) (old, after State, err error) {
	if err := c.check(); err != nil {
		return old, after, err
	}
	mu.Lock()
	defer mu.Unlock()
	if err := recoverLocked(); err != nil {
		return old, after, err
	}
	cur, next, err := compareLocked(c)
	if err != nil {
		return old, after, err
	}
	return cur.State, will(cur.State, next), nil
}

// afterCommit is a test hook, called between the journal's rename and the writing of the files.
var afterCommit func()

func (c Changes) check() error {
	if c.Text == nil && c.Enabled == nil && len(c.Targets) == 0 {
		return ErrBadEdit
	}
	if c.Text != nil && (c.Text.Was == nil || c.Text.Now == nil) {
		return ErrBadEdit
	}
	if c.Enabled != nil && (c.Enabled.Was == nil || c.Enabled.Now == nil) {
		return ErrBadEdit
	}
	if len(c.Targets) > MaxEditTargets {
		return ErrBadEdit
	}
	for kind, t := range c.Targets {
		if kind == "" || t.Was == nil || t.Now == nil {
			return ErrBadEdit
		}
	}
	return nil
}

// stored is the text as SaveText leaves it.
func stored(text string) string {
	text = normalize(text)
	if strings.TrimSpace(text) == "" {
		return ""
	}
	return text
}
