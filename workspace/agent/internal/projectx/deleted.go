package projectx

import (
	"context"
	"slices"
)

// DeletedSession is what stays of a deleted session that counted under projects. A schedule that
// reuses it must not replace it with a session outside of them (ADR 0158 decision 15), and the
// session's own record is gone.
type DeletedSession struct {
	Session  string   `json:"session"`
	Projects []string `json:"projects"`
	// Unsettled until the deletion has gone through (SettleDeleted).
	Unsettled bool `json:"unsettled,omitempty"`
}

// deletedKept bounds the list, unsettled ones aside. The oldest go first.
const deletedKept = 2000

// NoteDeleted records that a session that counted under the projects is being deleted. SettleDeleted
// says how that ended: until then the note pushes no other one out.
func NoteDeleted(ctx context.Context, session string, projects []string) error {
	return change(ctx, func(f *file) error {
		f.Deleted = append(slices.DeleteFunc(f.Deleted, func(d DeletedSession) bool { return d.Session == session }),
			DeletedSession{Session: session, Projects: projects, Unsettled: true})
		return nil
	})
}

// SettleDeleted takes the note back for a session that was not deleted after all.
func SettleDeleted(ctx context.Context, session string, deleted bool) error {
	return change(ctx, func(f *file) error {
		if !deleted {
			f.Deleted = slices.DeleteFunc(f.Deleted, func(d DeletedSession) bool { return d.Session == session })
			return nil
		}
		over := -deletedKept
		for i := range f.Deleted {
			if f.Deleted[i].Session == session {
				f.Deleted[i].Unsettled = false
			}
			if !f.Deleted[i].Unsettled {
				over++
			}
		}
		f.Deleted = slices.DeleteFunc(f.Deleted, func(d DeletedSession) bool {
			if d.Unsettled || over <= 0 {
				return false
			}
			over--
			return true
		})
		return nil
	})
}

// ProjectsOfDeleted lists the projects a deleted session counted under, none when it is not known.
func ProjectsOfDeleted(session string) ([]string, error) {
	f, err := load()
	if err != nil {
		return nil, err
	}
	for _, d := range f.Deleted {
		if d.Session == session {
			return d.Projects, nil
		}
	}
	return nil, nil
}
