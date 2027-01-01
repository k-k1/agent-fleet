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

func keptPath() string {
	return filepath.Join(paths.AgentConfigDir(), "user-notes.not-applied.json")
}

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
	p := f.pending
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
	kept := keptPath()
	if _, err := os.Lstat(kept); err == nil {
		kept = strings.TrimSuffix(kept, ".json") + "-" + time.Now().UTC().Format("20060102T150405.000000000") + ".json"
	}
	now := time.Now()
	if err := os.Chtimes(pendingPath(), now, now); err != nil {
		return err
	}
	if err := os.Rename(pendingPath(), kept); err != nil {
		return err
	}
	log.Printf("user instructions: the files were written after an unfinished save; it was not applied and is kept in %s", kept)
	return syncDir(filepath.Dir(kept))
}

// KeptSave is the path of a save that was set aside and that the member has not saved over since,
// "" for none.
func KeptSave() string {
	kept, err := os.Stat(keptPath())
	if err != nil {
		return ""
	}
	for _, path := range []string{notesPath(), prefsPath()} {
		if fi, err := os.Stat(path); err == nil && fi.ModTime().After(kept.ModTime()) {
			return ""
		}
	}
	return keptPath()
}

// Edit applies c when every value it names still is what its sender saw, and writes all of it or
// none. A value that already equals the new one also passes, so that sending the same edit again
// (the answer was lost) is not a conflict. ErrConflict, ErrTooLarge and ErrBadEdit leave the
// state as it was.
func Edit(c Changes) error {
	if err := c.check(); err != nil {
		return err
	}
	mu.Lock()
	defer mu.Unlock()
	// An earlier save must be in the files before they are compared with and written over.
	if err := recoverLocked(); err != nil {
		return err
	}
	cur, err := snapshot()
	if err != nil {
		return err
	}
	var next pendingState
	if t := c.Text; t != nil {
		now := stored(*t.Now)
		// []rune turns each invalid byte into U+FFFD, which is what the sender was shown.
		if have := string([]rune(cur.Text)); have != *t.Was && have != now {
			return ErrConflict
		}
		if len(now) > MaxBytes {
			return ErrTooLarge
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
				return ErrConflict
			}
			prefs.Enabled = e.Now
		}
		for kind, t := range c.Targets {
			if have := cur.TargetOn(kind); have != *t.Was && have != *t.Now {
				return ErrConflict
			}
			prefs.Targets[kind] = t.Now
		}
		next.Prefs, next.PrefsWas = &prefs, fingerprint(cur.prefsRaw)
	}
	b, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		return err
	}
	if err := writeFile(pendingPath(), append(b, '\n'), 0o600); err != nil {
		return err
	}
	// Committed: from here the new state is what Load answers, so a failure to copy it into the
	// two files is not a failed save.
	if err := recoverLocked(); err != nil {
		log.Printf("user instructions: the save is kept in %s until the files can be written: %v", pendingPath(), err)
	}
	return nil
}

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
