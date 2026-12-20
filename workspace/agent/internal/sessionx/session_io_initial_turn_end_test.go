package sessionx

// A launch prompt's turn can end, or stop at a dialog, before typeInitialPrompt's nudge and its
// optimistic "working" (#6431): what the CLI's hooks recorded meanwhile has to stand.

import (
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/tmuxx"
)

func TestInitialPromptKeepsWhatTheHooksReported(t *testing.T) {
	ended := func(sid string) {
		status.PersistOpen(sid, "working", "")
		status.PersistTurnEnd(sid, "idle")
	}
	// endedAs is a turn's prompt hook and Stop, under the turn's id.
	endedAs := func(sid, turn string) {
		status.PersistOpen(sid, "working", turn)
		status.PersistTurnEndFor(sid, "idle", "", turn)
	}
	for _, tc := range []struct {
		name   string
		before func(sid string)
		report func(sid string)
		want   string
		// kept: the record left is the very one the report wrote.
		kept, marked, noNudge bool
	}{
		{name: "turn ended", want: "idle", kept: true, report: ended},
		{name: "turn ended after a boot reset", want: "idle", kept: true, report: func(sid string) {
			status.Persist(sid, "idle")
			ended(sid)
		}},
		{name: "permission prompt", want: "permission", kept: true, noNudge: true, report: func(sid string) {
			status.Persist(sid, "permission")
		}},
		// The hook's working stands, and takes the turn mark the delivery check reads.
		{name: "turn running", want: "working", kept: true, marked: true, report: func(sid string) {
			status.PersistOpen(sid, "working", "hook-prompt")
		}},
		// Controls: a boot reset reports on no turn, an end or a dialog from before the send is
		// not this turn's, and neither is the end of a turn that was running at the send, or that
		// end saved a second time.
		{name: "boot reset", want: "working", marked: true, report: func(sid string) {
			status.Persist(sid, "idle")
		}},
		{name: "earlier turn end", want: "working", marked: true,
			before: func(sid string) { status.PersistTurnEnd(sid, "idle") },
			report: func(string) {}},
		{name: "earlier turn end saved again", want: "working", marked: true,
			before: func(sid string) { ended(sid) },
			report: func(sid string) { status.PersistTurnEnd(sid, "idle") }},
		{name: "new turn ended after an earlier one", want: "idle", kept: true,
			before: func(sid string) { ended(sid) },
			report: ended},
		{name: "earlier dialog", want: "working", marked: true,
			before: func(sid string) { status.Persist(sid, "permission") },
			report: func(string) {}},
		{name: "running turn ended", want: "working", marked: true,
			before: func(sid string) { status.PersistOpen(sid, "working", "") },
			report: func(sid string) { status.PersistTurnEnd(sid, "idle") }},
		// Its end, then the new turn's whole run: the last end is the new turn's own.
		{name: "running turn ended and the new one too", want: "idle", kept: true,
			before: func(sid string) { status.PersistOpen(sid, "working", "") },
			report: func(sid string) {
				status.PersistTurnEnd(sid, "idle")
				ended(sid)
			}},
		// #6452: an Esc fires no Stop, so the earlier turn's working stays. The new prompt's
		// hook names another turn, and its end is the new turn's own, also when a sender's
		// optimistic working had replaced the earlier turn's id.
		{name: "interrupted turn then a new one ended", want: "idle", kept: true,
			before: func(sid string) { status.PersistOpen(sid, "working", "t1") },
			report: func(sid string) { endedAs(sid, "t2") }},
		{name: "interrupted turn under an optimistic working then a new one ended", want: "idle", kept: true,
			before: func(sid string) {
				status.PersistOpen(sid, "working", "t1")
				status.PersistRev(sid, "working")
			},
			report: func(sid string) { endedAs(sid, "t2") }},
		// Control: claude fires the prompt hook of a queued prompt inside the running turn, under
		// that turn's id; the end that follows is the running turn's.
		{name: "queued prompt in a running turn", want: "working", marked: true,
			before: func(sid string) { status.PersistOpen(sid, "working", "p1") },
			report: func(sid string) { endedAs(sid, "p1") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, m, sid, _ := ocSession(t, "oc_initial_"+strings.ReplaceAll(tc.name, " ", "_"))
			if tc.before != nil {
				tc.before(sid)
			}
			var reported status.SessionStatus
			var reportedKey string
			prev := initialNudgePause
			t.Cleanup(func() { initialNudgePause = prev })
			initialNudgePause = func() {
				tc.report(sid)
				reported, _ = status.Read(sid)
				reportedKey, _ = status.ReadCompletionKey(sid)
			}
			typeInitialPrompt(m.Name, "reply OK")
			got, _ := status.Read(sid)
			if got.State != tc.want {
				t.Fatalf("record = %+v, want state %q", got, tc.want)
			}
			if tc.kept && got.Rev != reported.Rev {
				t.Errorf("the hook's record was rewritten: %+v, was %+v", got, reported)
			}
			if key, _ := status.ReadCompletionKey(sid); tc.kept && key != reportedKey {
				t.Errorf("completion key = %q, was %q", key, reportedKey)
			}
			if _, ok := status.TurnMarkOf(sid); ok != tc.marked {
				t.Errorf("turn mark recorded = %v, want %v", ok, tc.marked)
			}
			// The pane read the first Enter's line; a key typed now lands right under it, one
			// line further down when the nudge went in.
			if err := tmuxx.Run("send-keys", "-t", p.pane, "-l", "Z"); err != nil {
				t.Fatal(err)
			}
			want := "reply OK\n\nZ"
			if tc.noNudge {
				want = "reply OK\nZ"
			}
			var screen string
			for deadline := time.Now().Add(time.Minute); ; time.Sleep(20 * time.Millisecond) {
				if screen = tmuxx.CapturePane(p.tn); strings.Contains(screen, "Z") && strings.Contains(screen, want) {
					break
				}
				if time.Now().After(deadline) || strings.Contains(screen, "\nZ") {
					t.Fatalf("want %q on the pane (nudge sent = %v):\n%s", want, !tc.noNudge, screen)
				}
			}
		})
	}
}
