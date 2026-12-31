package agents

import (
	"maps"
	"sync"
	"time"
)

// lastRuns has the sessions whose last prompt came from a scheduled run, with the beginning of that
// run. An Agent that restarts forgets it. Nothing else is locked under its lock.
var lastRuns = struct {
	sync.Mutex
	at     map[string]time.Time
	person map[string]time.Time // the last Enter of a person in the terminal
}{at: map[string]time.Time{}, person: map[string]time.Time{}}

// PersonEnterWindow is how long an Enter that a person pressed in the terminal may still be on its way:
// tmux reads it from a pty or a pipe later, and only a control client is told when. A run whose prompt goes in meanwhile is not taken
// for the last one. Longer than a send waits for its own Enter; a variable for tests.
var PersonEnterWindow = 10 * time.Second

// NotePersonEnter is NotePrompt for an Enter that a person has just pressed in the terminal.
func NotePersonEnter(session string) {
	lastRuns.Lock()
	defer lastRuns.Unlock()
	delete(lastRuns.at, session)
	maps.DeleteFunc(lastRuns.person, func(_ string, at time.Time) bool { return time.Since(at) >= PersonEnterWindow })
	lastRuns.person[session] = time.Now()
}

// NotePrompt records that the session was given a prompt, with TurnInput.RunAt. A queue calls it as it
// accepts one, so the order is that of the turns, not of the requests. Zero also forgets the run,
// for a session whose process has ended.
func NotePrompt(session string, runAt time.Time) {
	lastRuns.Lock()
	defer lastRuns.Unlock()
	pressed, ok := lastRuns.person[session]
	recent := ok && time.Since(pressed) < PersonEnterWindow
	if !recent {
		delete(lastRuns.person, session)
	}
	if runAt.IsZero() || recent {
		delete(lastRuns.at, session)
	} else {
		lastRuns.at[session] = runAt
	}
}

// forgetRun is for a prompt that is given up before its turn: the run then has no turn to stop.
func forgetRun(session string, runAt time.Time) {
	lastRuns.Lock()
	defer lastRuns.Unlock()
	if at, ok := lastRuns.at[session]; ok && at.Equal(runAt) {
		delete(lastRuns.at, session)
	}
}

// LastPromptOfRun says whether the session's last prompt came from the run that began then.
func LastPromptOfRun(session string, runAt time.Time) bool {
	lastRuns.Lock()
	defer lastRuns.Unlock()
	at, ok := lastRuns.at[session]
	return ok && at.Equal(runAt)
}
