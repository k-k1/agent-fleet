package watch

import "time"

// Find returns owner's live watch id.
func (e *Engine) Find(owner, id string) (Subscription, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.load()
	if i := e.liveLocked(owner, id); i >= 0 {
		return answerOf(cloneSub(e.state.Subs[i])), true
	}
	return Subscription{}, false
}

// SetReplies records until when the member allowed replies to the watch's notices, zero for not at
// all. It reports false when the watch is over or the state could not be saved.
func (e *Engine) SetReplies(owner, id string, until time.Time) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.load()
	i := e.liveLocked(owner, id)
	if i < 0 {
		return false
	}
	prev := e.state.Subs[i].RepliesUntil
	e.state.Subs[i].RepliesUntil = until
	if !e.save() {
		e.state.Subs[i].RepliesUntil = prev
		return false
	}
	return true
}

// Replying are the live watches whose replies the member allowed.
func (e *Engine) Replying() []Subscription {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.load()
	var out []Subscription
	for _, s := range e.state.Subs {
		if !s.RepliesUntil.IsZero() && isListed(s) && !endedPending(s) {
			out = append(out, answerOf(cloneSub(s)))
		}
	}
	return out
}

func (e *Engine) liveLocked(owner, id string) int {
	for i, s := range e.state.Subs {
		if s.ID == id && s.Owner == owner && isListed(s) && !endedPending(s) {
			return i
		}
	}
	return -1
}
