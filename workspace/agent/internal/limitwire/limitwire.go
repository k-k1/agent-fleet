// Package limitwire is the versioned `limits` envelope of ADR 0148 decision 1: one agent kind's
// quota as the Control Plane reads it, per window, each admitted to the login epoch on its own
// observation time.
//
// Two paths carry it and both build it here, so the CP parses the same bytes either way: the
// reaper's GET /sessions?limits=1 snapshot (package limitsnap, every kind at once) and the usage
// chips' own responses (a `limits` member holding the chip's one kind, which the Console forwards
// verbatim in its browser post).
//
// It is a leaf over limitobs and limitepoch so the kind packages can build their chip's member
// without importing limitsnap, which imports them.
package limitwire

import (
	"sort"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/limitepoch"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/limitobs"
)

// Version is the envelope's wire version. The CP treats any other value as "every kind unknown"
// and still reads the rest of the surrounding response.
const Version = 1

// Snapshot is the envelope: the "limits" member of GET /sessions and of a chip response.
type Snapshot struct {
	V     int             `json:"v"`
	Kinds map[string]Kind `json:"kinds"`
}

// Kind is one agent kind's quota. Epoch is the opaque login epoch (limitepoch); the CP drops
// what it holds for the kind when the epoch changes. EpochSince orders epochs (a later value is
// a later login), so the CP can refuse a late report from before a re-login.
//
// Units may be empty: a kind whose account is known but has nothing admitted yet still reports
// its epoch, which is how a re-login clears the previous account's values on the CP before the
// new account has been observed at all.
type Kind struct {
	Epoch      string `json:"epoch"`
	EpochSince string `json:"epochSince"`
	Units      []Unit `json:"units"`
}

// Unit is one quota unit as last observed.
type Unit struct {
	Unit       string  `json:"unit"`
	UsedPct    float64 `json:"usedPct"`
	ResetsAt   string  `json:"resetsAt,omitempty"`
	WindowMins int     `json:"windowMins,omitempty"`
	ObservedAt string  `json:"observedAt"`
	// ResetApprox says ResetsAt came from a minutes-resolution source (agy's TUI), so the CP
	// matches this window to its history with a wider tolerance.
	ResetApprox bool `json:"resetApprox,omitempty"`
	// Derived marks a value worked out rather than observed (a past window rolled to 0%).
	// This Agent never sends one; the field is part of the contract the browser post shares,
	// and the CP ignores a derived unit from either source.
	Derived bool `json:"derived,omitempty"`
}

// Captured is one kind's reading together with the login it was recognised under. Everything a
// response says about the account (the envelope, the legacy epoch stamp, the label) comes from
// this one recognition, never from a second read of the credentials.
type Captured struct {
	Reading limitobs.Reading
	Stamp   limitepoch.Stamp
	Kind    Kind
}

// Capture reads kind once and records the account it names, both under the kind's lock
// (limitepoch.Serialize). ok is false when the kind cannot be reported at all: its account cannot
// be named (NoIdentity), or no ledger key could be made. Such a kind is left out and its epoch
// ledger is not touched.
//
// Every kind whose account can be named is reported, with or without units: an epoch-only entry
// is what tells the CP the account changed (or signed out) before anything of the new one was
// observed. Each window is admitted to the epoch on its own observation time, so one window
// captured before the login is dropped while its sibling captured after it stays.
//
// clock is read inside the kind's lock, at the moment the login is recorded, never before the
// wait for it: the time a new account is first seen is the admission bound for every window, and
// a bound taken earlier than the recognition would let a window captured under the previous
// account in between count as the new account's.
func Capture(kind string, read func() limitobs.Reading, clock func() time.Time) (Captured, bool) {
	var (
		r  limitobs.Reading
		st limitepoch.Stamp
		ok bool
	)
	limitepoch.Serialize(kind, func() {
		r = read()
		if r.NoIdentity {
			return
		}
		st, ok = limitepoch.Current(kind, r.Identity, clock())
		if ok {
			limitepoch.RememberLabel(kind, st.Epoch, r.Label)
		}
	})
	if !ok {
		return Captured{}, false
	}
	units := []Unit{}
	for _, w := range r.Windows {
		if !limitepoch.Admit(st.Since, w.ObservedAt) {
			continue
		}
		u := Unit{Unit: w.Unit, UsedPct: w.UsedPct, WindowMins: w.WindowMins,
			ObservedAt: w.ObservedAt.UTC().Format(time.RFC3339)}
		if !w.ResetsAt.IsZero() {
			u.ResetsAt = w.ResetsAt.UTC().Format(time.RFC3339)
			u.ResetApprox = w.ResetApprox
		}
		units = append(units, u)
	}
	sort.Slice(units, func(i, j int) bool { return units[i].Unit < units[j].Unit })
	return Captured{Reading: r, Stamp: st, Kind: Kind{Epoch: st.Epoch, EpochSince: st.SeenText(), Units: units}}, true
}

// Snapshot is the envelope holding the one kind, for a usage chip's response.
func (c Captured) Snapshot(kind string) *Snapshot {
	return &Snapshot{V: Version, Kinds: map[string]Kind{kind: c.Kind}}
}

// KindOf is Capture for a reading already in hand.
func KindOf(kind string, r limitobs.Reading, now time.Time) (Kind, bool) {
	c, ok := Capture(kind, func() limitobs.Reading { return r }, func() time.Time { return now })
	return c.Kind, ok
}

// Of is the envelope holding the one kind, or nil when the kind cannot be reported.
func Of(kind string, r limitobs.Reading, now time.Time) *Snapshot {
	k, ok := KindOf(kind, r, now)
	if !ok {
		return nil
	}
	return &Snapshot{V: Version, Kinds: map[string]Kind{kind: k}}
}
