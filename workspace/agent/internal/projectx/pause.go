package projectx

import (
	"context"
	"errors"
	"slices"
	"time"
)

// Pause is what is recorded about a project being paused (ADR 0158 decision 15). It is not what the
// member wrote, so it leaves Revision alone: an edit made from before a pause is still good.
// Deleting the project takes it along.
type Pause struct {
	// ID tells one pause from the next, so that what a stop found is not noted on a later pause.
	ID string `json:"id"`
	At string `json:"at"`
	// Lifted is when the pause ended, "" while it is in force. The record stays after that, for
	// what the pause stopped.
	Lifted string `json:"lifted,omitempty"`
	// Stopping is set until every session of the project was found stopped.
	Stopping bool `json:"stopping,omitempty"`
	// Stopped names the sessions the pause stopped, or is about to stop.
	Stopped []string `json:"stopped,omitempty"`
	// Resumed names the sessions the member has resumed by hand since. They are left running; it is
	// no leave to start one again.
	Resumed []string `json:"resumed,omitempty"`
}

// InForce says whether the project is paused.
func (p *Pause) InForce() bool { return p != nil && p.Lifted == "" }

// Holds says whether the session must not run on: the pause is in force, and the member has not
// resumed the session.
func (p *Pause) Holds(session string) bool {
	return p.InForce() && !slices.Contains(p.Resumed, session)
}

// SetPaused records that the project is paused. One that is paused already stays as it is, so a
// repeated request does not stop what the member has resumed.
func SetPaused(ctx context.Context, id string) (Project, error) {
	pause, err := randomID("pau_")
	if err != nil {
		return Project{}, err
	}
	return changePause(ctx, id, func(p *Project) {
		if !p.Pause.InForce() {
			p.Pause = &Pause{ID: pause, At: now().UTC().Format(time.RFC3339), Stopping: true}
		}
	})
}

// LiftPause ends the pause. It starts nothing.
func LiftPause(ctx context.Context, id string) (Project, error) {
	return changePause(ctx, id, func(p *Project) {
		if p.Pause.InForce() {
			p.Pause.Lifted, p.Pause.Stopping = now().UTC().Format(time.RFC3339), false
		}
	})
}

// NoteStopping adds the sessions the pause is about to stop, and that some still run. It is recorded before they are, so
// that an Agent that ends in between leaves none out.
func NoteStopping(ctx context.Context, id, pause string, sessions ...string) error {
	_, err := changePause(ctx, id, func(p *Project) {
		if !p.Pause.InForce() || p.Pause.ID != pause {
			return
		}
		p.Pause.Stopping = true
		for _, s := range sessions {
			if !slices.Contains(p.Pause.Stopped, s) {
				p.Pause.Stopped = append(p.Pause.Stopped, s)
			}
		}
	})
	return err
}

// NoteStopped records that every session of the paused project was found stopped.
func NoteStopped(ctx context.Context, id, pause string) error {
	_, err := changePause(ctx, id, func(p *Project) {
		if p.Pause.InForce() && p.Pause.ID == pause {
			p.Pause.Stopping = false
		}
	})
	return err
}

// NoteResumed records that the member resumes the session although the project is paused.
func NoteResumed(ctx context.Context, id, session string) error {
	_, err := changePause(ctx, id, func(p *Project) {
		if p.Pause.Holds(session) {
			p.Pause.Resumed = append(p.Pause.Resumed, session)
		}
	})
	return err
}

// NoteNotResumed takes back what NoteResumed noted on that very pause, for a session that did not
// start.
func NoteNotResumed(ctx context.Context, id, pause, session string) error {
	_, err := changePause(ctx, id, func(p *Project) {
		if p.Pause.InForce() && p.Pause.ID == pause {
			p.Pause.Resumed = slices.DeleteFunc(p.Pause.Resumed, func(s string) bool { return s == session })
		}
	})
	return err
}

func changePause(ctx context.Context, id string, fn func(*Project)) (Project, error) {
	var p Project
	err := change(ctx, func(f *file) error {
		i := f.index(id)
		if i < 0 {
			return ErrNotFound
		}
		fn(&f.Projects[i])
		p = f.Projects[i]
		return nil
	})
	return p, err
}

// PauseOf returns the project's pause, nil for none. A project that is gone holds nothing. A store
// that cannot be read is an error, which the caller must not take for "not paused".
func PauseOf(id string) (*Pause, error) {
	p, err := Get(id)
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	return p.Pause, err
}
