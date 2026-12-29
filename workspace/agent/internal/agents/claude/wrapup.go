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
	"bytes"
	"encoding/json"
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
// every minute for every live claude session, so the abort, the wrap-up and the clean end are
// decided from the same lines rather than reading the tail once for each, which also keeps the
// three from disagreeing about a record appended between two reads.
type limitTail struct {
	abort    Abort // the tail's API-error abort, limit or not (zero when the tail is no abort)
	kind     LimitKind
	atLimit  bool // the abort is a usage limit
	wrap     WrapUp
	wrapped  bool      // the last turn was wrapped up at the limit
	cleanEnd time.Time // the newest real record is a clean end_turn written then (RanTurnSince); zero otherwise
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
		// No real record in the window: the abort and clean-end readings widen to the whole file
		// as they always did. A wrap-up never does, its note would be far outside a turn's reach.
		if line, ok := lastLineWhere(p, func(l []byte) bool { _, ok := terminalRecord(l); return ok }); ok {
			lt, _ := limitTailFrom([][]byte{line}) // one record carries no note: never a wrap-up
			// The window after that record may still hold the session going on (a consumed input,
			// a blocked Stop): the end is then no finished turn.
			if turnGoesOnAfter(lines, -1) {
				lt.cleanEnd = time.Time{}
			}
			return lt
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
			lt := limitTail{abort: a}
			if !a.Retryable {
				if _, kind, ok := limitKindOf(a.Msg, a); ok {
					lt.kind, lt.atLimit = kind, true
				}
			}
			return lt, true
		}
		var lt limitTail
		if r.Type == "assistant" && r.Message.StopReason == "end_turn" && !turnGoesOnAfter(lines, i) {
			if ts, err := time.Parse(time.RFC3339, r.Timestamp); err == nil {
				lt.cleanEnd = ts
			}
		}
		lt.wrap, lt.wrapped, _ = wrapUpFrom(lines)
		return lt, true
	}
	return limitTail{}, false
}

// turnGoesOnAfter reports that a record after the end_turn at i says the session did not stop
// there: an input claude consumed (queued_command) whose reply is not written yet, or a Stop a
// hook blocked (its error attachment or its "Stop hook feedback:" line, either alone).
func turnGoesOnAfter(lines [][]byte, i int) bool {
	for _, l := range lines[i+1:] {
		var r stopRecord
		if json.Unmarshal(l, &r) != nil || r.IsSidechain {
			continue
		}
		if (r.Type == "attachment" && r.Attachment.Type == "queued_command") || r.blocking() {
			return true
		}
	}
	return false
}

// wrapUpRecord is the part of a transcript line the wrap-up verdict reads. The attachment is
// stopRecord's (type and hookEvent), which blocking() reads.
type wrapUpRecord struct {
	stopRecord
	IsAPIError     bool       `json:"isApiErrorMessage"`
	UsageLimitNote string     `json:"usageLimitNote"`
	Origin         lineOrigin `json:"origin"`
	// IsCompactSummary marks the user record a compaction leaves: nobody's input, and one that
	// claude makes on its own stands inside a turn.
	IsCompactSummary bool `json:"isCompactSummary"`
}

// wrapUpFrom is the pure verdict over one transcript's lines. found says the lines held a real
// record to decide on.
//
// True only when the newest real record ends a turn cleanly (an assistant end_turn that is not an
// API error), no input was consumed after it, and, walking back through THAT turn, a wrap_up note
// comes before anything that marks another turn or someone's input: an earlier turn's end
// (end_turn, or the Stop's summary) unless a Stop hook blocked that end and the turn went on, a
// prompt (text or not), a message from another session (origin peer, meta or not), a queued
// prompt claude consumed (attachment queued_command), or a release note. A false true parks a
// session as limited, holds its queue run and books a resume onto finished work; a false false
// only leaves it as before this change.
func wrapUpFrom(lines [][]byte) (w WrapUp, ok, found bool) {
	w, ok, found, _ = wrapUpWalk(lines)
	return w, ok, found
}

// wrapUpWalk is wrapUpFrom that also says whether it saw the turn whole: it met what bounds the
// turn, and no line on the way was broken. ok=false proves only then that the turn has no note.
func wrapUpWalk(lines [][]byte) (w WrapUp, ok, found, whole bool) {
	torn := false
	ended := false
	// continued is set by a Stop summary that a Stop hook blocked: the end_turn just before it
	// is not a turn boundary, the turn went on after the hook's feedback.
	continued := false
	for i := len(lines) - 1; i >= 0; i-- {
		var r wrapUpRecord
		if json.Unmarshal(lines[i], &r) != nil {
			torn = torn || len(bytes.TrimSpace(lines[i])) > 0
			continue
		}
		if r.IsSidechain {
			continue
		}
		if !ended {
			if (r.Type == "attachment" && r.Attachment.Type == "queued_command") || r.blocking() {
				// A new input is being consumed after the stop, or a hook blocked the Stop and
				// the turn goes on.
				return WrapUp{}, false, true, !torn
			}
			if r.Type != "user" && r.Type != "assistant" {
				continue
			}
			found = true
			if r.Type != "assistant" || r.IsAPIError || stopReasonOf(r.Message) != "end_turn" {
				return WrapUp{}, false, true, !torn
			}
			ended = true
			if at, err := time.Parse(time.RFC3339Nano, r.Timestamp); err == nil {
				w.At = at
			}
			continue
		}
		switch {
		case r.summary():
			blocked, sure := blockedStopBefore(lines, i)
			torn = torn || !sure
			if !blocked {
				return WrapUp{}, false, true, !torn
			}
			continued = true
		case r.blocking():
			// The blocked Stop's own evidence (the hook's error, its "Stop hook feedback:" line).
		case r.Type == "attachment":
			if r.Attachment.Type == "queued_command" {
				return WrapUp{}, false, true, !torn
			}
		case r.Type == "assistant":
			if stopReasonOf(r.Message) == "end_turn" {
				if !continued {
					return WrapUp{}, false, true, !torn
				}
				continued = false
			}
		case r.Type == "user":
			switch {
			case r.UsageLimitNote == wrapUpNoteGrace:
				return w, true, true, !torn
			case r.UsageLimitNote == wrapUpNoteLift, r.Origin.peer(), userInput(r):
				return WrapUp{}, false, true, !torn
			}
		}
	}
	return WrapUp{}, false, found, false
}

// blockedStopBefore reports whether the Stop summary at i was blocked by a hook: its blocking
// evidence sits between it and the turn's end, the same reading stopContinuedFrom makes. sure is
// false when a broken line there could have been that evidence.
func blockedStopBefore(lines [][]byte, i int) (blocked, sure bool) {
	sure = true
	for j := i - 1; j >= 0; j-- {
		var b stopRecord
		if json.Unmarshal(lines[j], &b) != nil {
			sure = sure && len(bytes.TrimSpace(lines[j])) == 0
			continue
		}
		if b.IsSidechain {
			continue
		}
		if b.blocking() {
			return true, true
		}
		if b.Type == "assistant" || b.prompt() || b.summary() {
			return false, sure
		}
	}
	return false, sure
}

// userInput reports a user record someone typed or sent: not claude's own meta line, and not a
// tool's result. Any content other than tool_result blocks counts, so an image-only prompt is
// input too.
func userInput(r wrapUpRecord) bool {
	if r.IsMeta || r.IsCompactSummary {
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

// WrapUpResetAt is when the limit behind a wrap-up lifts. The note names no window, so the
// statusline capture decides: the earliest reset after the stop among the windows at or above
// captureFullPct. Earliest rather than latest because the costs are not even: too early runs into
// the limit once and the API-error path then books from the banner, too late leaves the session
// asleep for days. ok=false books nothing: no full window, or nothing that ties the capture to
// the account that stopped.
//
// A pure read. A resume that did not land is booked again once the episode is spent, the same
// as for the API-error shapes (docs/log/47 §4-13).
func WrapUpResetAt(w WrapUp, now time.Time) (time.Time, string, bool) {
	// The capture is one file for the config dir and names no account (as in LiftedEarly): it
	// speaks for this stop only while the account signed in now was signed in before the stop,
	// and only through windows observed under that account.
	id := accountID()
	if id == "" {
		return time.Time{}, "", false
	}
	st, ok := limitepoch.Lookup("claude", id, now)
	if !ok || st.Since.After(w.At) {
		return time.Time{}, "", false
	}
	c, _ := readWrapUpCapture()
	// The account may have switched while the capture was read, and the file may then hold the
	// new account's reading, observed after the old one's sign-in: use it only when the account
	// and its epoch are unchanged across the read (the same check limits.go makes).
	if id2 := accountID(); id2 != id {
		return time.Time{}, "", false
	}
	if st2, ok := limitepoch.Lookup("claude", id, now); !ok || st2.Epoch != st.Epoch || !st2.Since.Equal(st.Since) {
		return time.Time{}, "", false
	}
	at, suffix, ok := wrapUpResetFrom(c, w, st.Since, now)
	if !ok {
		return time.Time{}, "", false
	}
	return at, wrapUpSource + suffix, true
}

// readWrapUpCapture is readCapturedUsage, replaceable so a test can switch accounts mid-read.
var readWrapUpCapture = readCapturedUsage

// wrapUpResetFrom picks the window from one capture and names it from the same capture, so the
// label LiftedEarly follows is the window that was chosen. A window observed no later than since
// (the current account's sign-in) may be the previous account's and is skipped.
func wrapUpResetFrom(c *capturedUsage, w WrapUp, since, now time.Time) (time.Time, string, bool) {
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
		w        *capturedWindow
		fiveHour bool
		suffix   string
	}{{c.FiveHour, true, sourceWindow5h}, {c.SevenDay, false, sourceWindowWeekly}} {
		if win.w == nil || win.w.ResetsAt <= 0 || win.w.UsedPercent < captureFullPct {
			continue
		}
		if !limitepoch.Admit(since, c.windowObservedAt(win.fiveHour)) {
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
