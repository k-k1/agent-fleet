package userinstr

// The conditional write (ADR 0160 decision 3): a request names what it changes, each with the value
// its sender saw and the new one, and nothing is written when one of them holds another value now.
//
// The text and the switches live in two files, so what a save changes is first written to
// pendingPath. That one rename is the commit: Load answers it from then on, and the files are
// brought up to it afterwards (here, or by the next Recover after a failure).
//
// Every writer (Edit, Recover, SaveText, SavePrefs) must be serialised by the caller.

import (
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"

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

// pendingState holds only the halves a save changes: a file it does not change is left as whoever
// wrote it last has it, and is not held to the size limit again.
type pendingState struct {
	Text  *string `json:"text,omitempty"`
	Prefs *Prefs  `json:"prefs,omitempty"`
}

func (p pendingState) over(s *State) {
	if p.Text != nil {
		s.Text = *p.Text
	}
	if p.Prefs != nil {
		s.Prefs = *p.Prefs
	}
}

func pending() (pendingState, bool) {
	var p pendingState
	b, err := os.ReadFile(pendingPath())
	if err != nil || json.Unmarshal(b, &p) != nil {
		return pendingState{}, false
	}
	return p, true
}

// Recover finishes a save that stopped after its commit. Nothing to do is not an error.
func Recover() error {
	p, ok := pending()
	if !ok {
		return nil
	}
	if p.Text != nil {
		if err := SaveText(*p.Text); err != nil {
			return err
		}
	}
	if p.Prefs != nil {
		if err := SavePrefs(*p.Prefs); err != nil {
			return err
		}
	}
	if err := os.Remove(pendingPath()); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// Edit applies c when every value it names still is what its sender saw, and writes all of it or
// none. A value that already equals the new one also passes, so that sending the same edit again
// (the answer was lost) is not a conflict. ErrConflict, ErrTooLarge and ErrBadEdit leave the
// state as it was.
func Edit(c Changes) error {
	if err := c.check(); err != nil {
		return err
	}
	// An earlier save must be in the files before they are compared with and written over.
	if err := Recover(); err != nil {
		return err
	}
	// Load answers empty for a file it cannot read, and a save compared with that would erase it.
	for _, path := range []string{notesPath(), prefsPath()} {
		if _, err := os.ReadFile(path); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	cur := Load()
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
		next.Text = &now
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
		next.Prefs = &prefs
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
	if err := Recover(); err != nil {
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
