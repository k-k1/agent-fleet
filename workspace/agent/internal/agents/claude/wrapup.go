package claude

// A turn that claude itself wraps up at the usage limit (#5691).
//
// Besides cutting a turn off with an API error, claude (measured 2.1.334) can end it on its own
// as the account runs out: it injects a meta user record carrying usageLimitNote and the model
// finishes the step in hand and stops. The turn then ends like any other (stop_reason end_turn),
// with no isApiErrorMessage record and no menu, so UsageLimitAbort cannot see it and nothing is
// booked: the session sits idle until someone prompts it by hand.
//
//	wrap_up    "[Usage limit reached; a short grace allowance remains …]" — the limit is reached
//	           and a grace allowance is paying for the rest of the turn.
//	near_limit "[Usage limit approaching. Checkpoint now: …]" — the 5-hour window passed claude's
//	           own threshold (95% / 99% / 99.75% by plan).
//	release    "[Earlier usage-limit notes no longer apply …]" — usage is available again; it rides
//	           the next prompt.

import (
	"encoding/json"
	"time"
)

// Wrap-up note values of usageLimitNote that end a turn at the limit.
const (
	wrapUpNoteGrace = "wrap_up"
	wrapUpNoteNear  = "near_limit"
	wrapUpNoteLift  = "release"
)

// WrapUp is a turn claude wrapped up at the usage limit.
type WrapUp struct {
	Note string    // the usageLimitNote that asked for it (wrap_up / near_limit)
	At   time.Time // when the turn ended; zero when the record carried no timestamp
}

// wrapUpRecord is the part of a transcript line the wrap-up verdict reads.
type wrapUpRecord struct {
	stopRecord
	IsAPIError     bool   `json:"isApiErrorMessage"`
	UsageLimitNote string `json:"usageLimitNote"`
	StopReason     string `json:"-"` // message.stop_reason
}

// WrapUpStop reports whether the session's last turn ended because claude wrapped it up at the
// usage limit. Only the tail window is read (tailLines): the sweep asks this every minute for
// every live claude session, and a wrap-up turn is short by design (finish the step in hand).
// When the note is not inside the window the answer is false, which books nothing.
func WrapUpStop(sid string) (WrapUp, bool) {
	for _, p := range jsonlByMtime(sid) {
		lines, _ := tailLines(p)
		if w, ok, found := wrapUpFrom(lines); found {
			return w, ok
		}
	}
	return WrapUp{}, false
}

// wrapUpFrom is the pure verdict over one transcript's lines. found says the lines held a real
// record to decide on; when not, the caller tries a sibling log.
//
// It answers true only when the newest real record ends a turn cleanly (an assistant end_turn
// that is not an API error) and, walking back through that turn, a wrap_up / near_limit note
// comes before any prompt or release note. A running turn, an API-error end (UsageLimitAbort's
// shape) or a later prompt answer false: a false true parks a working session as limited.
func wrapUpFrom(lines [][]byte) (w WrapUp, ok, found bool) {
	end := -1
	for i := len(lines) - 1; i >= 0; i-- {
		r, real := parseWrapUpRecord(lines[i])
		if !real {
			continue
		}
		if end < 0 {
			found = true
			if r.Type != "assistant" || r.IsAPIError || r.StopReason != "end_turn" {
				return WrapUp{}, false, true
			}
			end = i
			if at, err := time.Parse(time.RFC3339, r.Timestamp); err == nil {
				w.At = at
			}
			continue
		}
		if r.Type != "user" {
			continue
		}
		switch r.UsageLimitNote {
		case wrapUpNoteGrace, wrapUpNoteNear:
			w.Note = r.UsageLimitNote
			return w, true, true
		case wrapUpNoteLift:
			return WrapUp{}, false, true
		}
		if r.prompt() {
			return WrapUp{}, false, true
		}
	}
	return WrapUp{}, false, found
}

// parseWrapUpRecord parses a line and reports whether it is a real main-thread record
// (user/assistant), the same allow-list terminalRecord uses.
func parseWrapUpRecord(line []byte) (wrapUpRecord, bool) {
	var r wrapUpRecord
	if json.Unmarshal(line, &r) != nil || r.IsSidechain || (r.Type != "user" && r.Type != "assistant") {
		return r, false
	}
	var m struct {
		StopReason string `json:"stop_reason"`
	}
	if json.Unmarshal(r.Message, &m) == nil {
		r.StopReason = m.StopReason
	}
	return r, true
}

// wrapUpSource labels a booking decided for a wrap-up; labelCaptureSource adds the window.
const wrapUpSource = "wrapup+capture"

// WrapUpResetAt is when the limit behind a wrap-up lifts. The note names no window, so the
// statusline capture decides: the earliest future reset among the windows at or above
// captureFullPct. Earliest rather than latest because the costs are not even: too early runs
// into the limit once and the API-error path then books from the banner, too late leaves the
// session asleep for days. ok=false (no full window) books nothing.
func WrapUpResetAt(w WrapUp, now time.Time) (time.Time, string, bool) {
	c, _ := readCapturedUsage()
	at, ok := wrapUpResetFrom(c, w, now)
	if !ok {
		return time.Time{}, "", false
	}
	return at, labelCaptureSource(wrapUpSource, at), true
}

func wrapUpResetFrom(c *capturedUsage, w WrapUp, now time.Time) (time.Time, bool) {
	if c == nil {
		return time.Time{}, false
	}
	base := w.At
	if base.IsZero() || base.After(now) {
		base = now
	}
	var best time.Time
	for _, win := range []*capturedWindow{c.FiveHour, c.SevenDay} {
		if win == nil || win.ResetsAt <= 0 || win.UsedPercent < captureFullPct {
			continue
		}
		at := time.Unix(win.ResetsAt, 0)
		if !at.After(base) {
			continue
		}
		if best.IsZero() || at.Before(best) {
			best = at
		}
	}
	return best, !best.IsZero()
}
