package projectx

import (
	"context"
	"errors"
	"slices"
	"time"
)

// Pause is what is recorded about a project being paused (ADR 0158 decision 15). It is not what the
// member wrote, so it leaves Revision alone: an edit made from before a pause is still good.
// Deleting the project ends it, and keeps it for what it holds back (file.Ended).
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
	// TakenUp names the sessions whose held messages and watches the member has let go since the
	// pause ended.
	TakenUp []string `json:"taken_up,omitempty"`
}

// InForce says whether the project is paused.
func (p *Pause) InForce() bool { return p != nil && p.Lifted == "" }

// Holds says whether the session must not run on: the pause is in force, and the member has not
// resumed the session.
func (p *Pause) Holds(session string) bool {
	return p.InForce() && !slices.Contains(p.Resumed, session)
}

// Covers says whether the pause was in force at the time or came later.
func (p *Pause) Covers(at time.Time) bool {
	if p == nil {
		return false
	}
	lifted, err := time.Parse(time.RFC3339, p.Lifted)
	return err != nil || !at.After(lifted)
}

// HoldsBack says whether what has waited for the session since then must go on waiting: the pause is
// in force, also for a session the member has resumed, or it waited when the pause ended and the
// member has not taken it up (NoteTakenUp refuses that while it is in force).
func (p *Pause) HoldsBack(session string, since time.Time) bool {
	return p.Covers(since) && !slices.Contains(p.TakenUp, session)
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
			p.Pause.lift()
		}
	})
}

// lift notes the end to the nanosecond: what arrives next is not held back (HoldsBack).
func (p *Pause) lift() { p.Lifted, p.Stopping = now().UTC().Format(time.RFC3339Nano), false }

// Pauses has every project's last pause, those of deleted projects included.
func Pauses() (map[string]*Pause, error) {
	f, err := load()
	if err != nil {
		return nil, err
	}
	out := map[string]*Pause{}
	for id, p := range f.Ended {
		out[id] = p
	}
	for _, p := range f.Projects {
		if p.Pause != nil {
			out[p.ID] = p.Pause
		}
	}
	return out, nil
}

// ErrPaused refuses what the end of the pause has to come before.
var ErrPaused = errors.New("the project is paused")

// NoteTakenUp records that the member lets go what the ended pause holds back for the session. It
// answers the pause it noted that on, "" when there was nothing to record.
func NoteTakenUp(ctx context.Context, id, session string) (pause string, err error) {
	err = change(ctx, func(f *file) error {
		p := f.pause(id)
		if p != nil && p.InForce() {
			return ErrPaused
		}
		if p != nil && !slices.Contains(p.TakenUp, session) {
			p.TakenUp = append(p.TakenUp, session)
			pause = p.ID
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return pause, nil
}

// NoteNotTakenUp takes that note back from that pause, for a session that could not be started.
func NoteNotTakenUp(ctx context.Context, id, pause, session string) error {
	return change(ctx, func(f *file) error {
		if p := f.pause(id); p != nil && p.ID == pause {
			p.TakenUp = slices.DeleteFunc(p.TakenUp, func(s string) bool { return s == session })
		}
		return nil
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

// PauseOf returns the project's pause, nil for none. That of a deleted project has ended. A store
// that cannot be read is an error, which the caller must not take for "not paused".
func PauseOf(id string) (*Pause, error) {
	f, err := load()
	if err != nil {
		return nil, err
	}
	return f.pause(id), nil
}

// pause is the project's pause in f, nil for none.
func (f *file) pause(id string) *Pause {
	if i := f.index(id); i >= 0 {
		return f.Projects[i].Pause
	}
	return f.Ended[id]
}
