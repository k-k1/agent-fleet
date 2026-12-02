package claude

// A turn that claude itself wraps up at the usage limit (#5691).
//
// Besides cutting a turn off with an API error, claude (measured 2.1.334) can end it on its own
// once the account has reached its limit: it injects a meta user record carrying
// usageLimitNote "wrap_up" ("[Usage limit reached; a short grace allowance remains …]"), a grace
// allowance pays for the rest of the turn, and the model finishes the piece in hand and stops.
// The turn then ends like any other (stop_reason end_turn), with no isApiErrorMessage record and
// no menu, so the abort reading cannot see it and nothing is booked.
//
// "near_limit" ("[Usage limit approaching. Checkpoint now: …]") is deliberately not a limit:
// it fires with headroom left (95% to 99.75% of the 5-hour window), and a turn that finished its
// work after it reads exactly like one that stopped early, so treating it as one would hold
// finished queue runs and send needless resumes.

import (
	"encoding/json"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/limitepoch"
)

const (
	wrapUpNoteGrace = "wrap_up"
	wrapUpNoteLift  = "release" // rides the next prompt once usage is available again
)

// WrapUp is a turn claude wrapped up at the usage limit.
type WrapUp struct {
	At time.Time // when the turn ended (the end_turn record); zero when it carried no timestamp
}

// limitTail is the claude limit verdict over ONE read of the transcript tail: the sweep asks it
// every minute for every live claude session, so the abort and the wrap-up are decided from the
// same lines rather than reading the tail once for each.
type limitTail struct {
	abort   Abort // the tail's API-error abort, limit or not (zero when the tail is no abort)
	kind    LimitKind
	atLimit bool // the abort is a usage limit
	wrap    WrapUp
	wrapped bool // the last turn was wrapped up at the limit
}

func readLimitTail(sid string) limitTail {
	for _, p := range jsonlByMtime(sid) {
		lines, truncated := tailLines(p)
		if lt, found := limitTailFrom(lines); found {
			return lt
		}
		if !truncated {
			continue
		}
		// No real record in the window: the abort reading widens to the whole file as it always
		// did. A wrap-up never does, its note would be far outside a turn's reach.
		if line, ok := lastLineWhere(p, func(l []byte) bool { _, ok := terminalRecord(l); return ok }); ok {
			r, _ := terminalRecord(line)
			return limitTailOfAbort(abortFrom(line, r))
		}
	}
	return limitTail{}
}

// limitTailFrom decides from one window of lines; found=false when it holds no real record.
func limitTailFrom(lines [][]byte) (limitTail, bool) {
	for i := len(lines) - 1; i >= 0; i-- {
		r, ok := terminalRecord(lines[i])
		if !ok {
			continue
		}
		if a, aborted := abortFrom(lines[i], r); aborted {
			return limitTailOfAbort(a, true), true
		}
		w, wrapped, _ := wrapUpFrom(lines)
		return limitTail{wrap: w, wrapped: wrapped}, true
	}
	return limitTail{}, false
}

func limitTailOfAbort(a Abort, aborted bool) limitTail {
	if !aborted {
		return limitTail{}
	}
	lt := limitTail{abort: a}
	if !a.Retryable {
		if _, kind, ok := limitKindOf(a.Msg, a); ok {
			lt.kind, lt.atLimit = kind, true
		}
	}
	return lt
}

// wrapUpRecord is the part of a transcript line the wrap-up verdict reads.
type wrapUpRecord struct {
	stopRecord
	IsAPIError     bool       `json:"isApiErrorMessage"`
	UsageLimitNote string     `json:"usageLimitNote"`
	Origin         lineOrigin `json:"origin"`
	Attachment     struct {
		Type string `json:"type"`
	} `json:"attachment"`
	StopReason string `json:"-"` // message.stop_reason
}

// wrapUpFrom is the pure verdict over one transcript's lines. found says the lines held a real
// record to decide on.
//
// True only when the newest real record ends a turn cleanly (an assistant end_turn that is not an
// API error) and, walking back through THAT turn, a wrap_up note comes before anything that marks
// another turn or someone's input: an earlier turn's end (end_turn, or the Stop's summary), a
// prompt (text or not), a message from another session (origin peer, meta or not), a queued
// prompt claude consumed (attachment queued_command), or a release note. A false true parks a
// session as limited, holds its queue run and books a resume onto finished work; a false false
// only leaves it as before this change.
func wrapUpFrom(lines [][]byte) (w WrapUp, ok, found bool) {
	ended := false
	for i := len(lines) - 1; i >= 0; i-- {
		var r wrapUpRecord
		if json.Unmarshal(lines[i], &r) != nil || r.IsSidechain {
			continue
		}
		if !ended {
			if r.Type != "user" && r.Type != "assistant" {
				continue
			}
			found = true
			r.StopReason = stopReasonOf(r.Message)
			if r.Type != "assistant" || r.IsAPIError || r.StopReason != "end_turn" {
				return WrapUp{}, false, true
			}
			ended = true
			if at, err := time.Parse(time.RFC3339Nano, r.Timestamp); err == nil {
				w.At = at
			}
			continue
		}
		switch {
		case r.summary():
			return WrapUp{}, false, true
		case r.Type == "attachment":
			if r.Attachment.Type == "queued_command" {
				return WrapUp{}, false, true
			}
		case r.Type == "assistant":
			if stopReasonOf(r.Message) == "end_turn" {
				return WrapUp{}, false, true
			}
		case r.Type == "user":
			switch {
			case r.UsageLimitNote == wrapUpNoteGrace:
				return w, true, true
			case r.UsageLimitNote == wrapUpNoteLift, r.Origin.peer(), userInput(r):
				return WrapUp{}, false, true
			}
		}
	}
	return WrapUp{}, false, found
}

// userInput reports a user record someone typed or sent: not claude's own meta line, and not a
// tool's result. Any content other than tool_result blocks counts, so an image-only prompt is
// input too.
func userInput(r wrapUpRecord) bool {
	if r.IsMeta {
		return false
	}
	var m struct {
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(r.Message, &m) != nil || len(m.Content) == 0 {
		return false
	}
	var s string
	if json.Unmarshal(m.Content, &s) == nil {
		return s != ""
	}
	var blocks []struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(m.Content, &blocks) != nil {
		return false
	}
	for _, b := range blocks {
		if b.Type != "tool_result" {
			return true
		}
	}
	return false
}

func stopReasonOf(raw json.RawMessage) string {
	var m struct {
		StopReason string `json:"stop_reason"`
	}
	_ = json.Unmarshal(raw, &m)
	return m.StopReason
}

// wrapUpSource labels a booking decided for a wrap-up; the window suffix follows.
const wrapUpSource = "wrapup+capture"

// wrapUpServed remembers, per session, the stop and reset WrapUpResetAt last answered. A stop
// whose reset has passed is answered once: after that booking fired, the same stop with the same
// past reset means the resume did not land, and answering again would book a fresh one every
// few minutes for as long as the transcript and the capture stay put. A new stop, or a capture
// that moved to a later reset, is answered again. In memory only: a restart costs at most one
// more resume.
var wrapUpServed sync.Map // sid -> wrapUpServedKey

type wrapUpServedKey struct {
	stop  int64 // WrapUp.At, UnixNano
	reset int64 // unix seconds
}

// WrapUpResetAt is when the limit behind a wrap-up lifts. The note names no window, so the
// statusline capture decides: the earliest reset after the stop among the windows at or above
// captureFullPct. Earliest rather than latest because the costs are not even: too early runs into
// the limit once and the API-error path then books from the banner, too late leaves the session
// asleep for days. ok=false books nothing: no full window, no known account or one signed in
// after the stop, or a past reset already answered for this stop.
func WrapUpResetAt(sid string, w WrapUp, now time.Time) (time.Time, string, bool) {
	// The capture is one file for the config dir and names no account (as in LiftedEarly): it
	// speaks for this stop only while the account signed in now was signed in before the stop.
	id := accountID()
	if id == "" {
		return time.Time{}, "", false
	}
	if st, ok := limitepoch.Lookup("claude", id, now); !ok || st.Since.After(w.At) {
		return time.Time{}, "", false
	}
	c, _ := readCapturedUsage()
	at, suffix, ok := wrapUpResetFrom(c, w, now)
	if !ok {
		return time.Time{}, "", false
	}
	key := wrapUpServedKey{stop: w.At.UnixNano(), reset: at.Unix()}
	if prev, seen := wrapUpServed.Load(sid); seen && prev.(wrapUpServedKey) == key && !at.After(now) {
		return time.Time{}, "", false
	}
	wrapUpServed.Store(sid, key)
	return at, wrapUpSource + suffix, true
}

// wrapUpResetFrom picks the window from one capture and names it from the same capture, so the
// label LiftedEarly follows is the window that was chosen.
func wrapUpResetFrom(c *capturedUsage, w WrapUp, now time.Time) (time.Time, string, bool) {
	if c == nil {
		return time.Time{}, "", false
	}
	base := w.At
	if base.IsZero() || base.After(now) {
		base = now
	}
	var best time.Time
	var suffix string
	for _, win := range []struct {
		w      *capturedWindow
		suffix string
	}{{c.FiveHour, sourceWindow5h}, {c.SevenDay, sourceWindowWeekly}} {
		if win.w == nil || win.w.ResetsAt <= 0 || win.w.UsedPercent < captureFullPct {
			continue
		}
		at := time.Unix(win.w.ResetsAt, 0)
		if !at.After(base) {
			continue
		}
		if best.IsZero() || at.Before(best) {
			best, suffix = at, win.suffix
		}
	}
	return best, suffix, !best.IsZero()
}
