package agents

import (
	"sync"
	"time"
)

// lastRuns has the sessions whose last prompt came from a scheduled run, with the beginning of that
// run. An Agent that restarts forgets it. Nothing else is locked under its lock.
var lastRuns = struct {
	sync.Mutex
	at map[string]time.Time
}{at: map[string]time.Time{}}

// NotePrompt records that the session was given a prompt, with TurnInput.RunAt. A queue calls it as it
// accepts one, so the order is that of the turns, not of the requests. Zero also forgets the run,
// for a session whose process has ended.
func NotePrompt(session string, runAt time.Time) {
	lastRuns.Lock()
	defer lastRuns.Unlock()
	if runAt.IsZero() {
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
