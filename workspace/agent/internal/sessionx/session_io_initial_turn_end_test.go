package sessionx

// A launch prompt's turn can end before typeInitialPrompt writes its optimistic "working"
// (#6431): what the CLI's hooks recorded meanwhile has to stand.

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
)

// onPromptRead runs report once the pane has read the typed prompt, which is inside the 900 ms
// between the Enter and the optimistic write. The returned channel closes when report is done.
func onPromptRead(t *testing.T, p *bootPane, report func()) <-chan struct{} {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for deadline := time.Now().Add(time.Minute); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
			if b, _ := os.ReadFile(p.got); strings.HasSuffix(string(b), "\n") {
				report()
				return
			}
		}
		t.Error("the pane never read the prompt")
	}()
	return done
}

func TestInitialPromptKeepsWhatTheHooksReported(t *testing.T) {
	for _, tc := range []struct {
		name   string
		before func(sid string)
		report func(sid string)
		want   string
		marked bool
	}{
		{name: "turn ended", want: "idle", report: func(sid string) {
			status.PersistOpen(sid, "working", "")
			status.PersistTurnEnd(sid, "idle")
		}},
		{name: "turn ended after a boot reset", want: "idle",
			before: func(sid string) { status.Persist(sid, "idle") },
			report: func(sid string) { status.PersistTurnEnd(sid, "idle") }},
		{name: "permission prompt", want: "permission", report: func(sid string) {
			status.Persist(sid, "permission")
		}},
		// The hook's working stands, and takes the turn mark the delivery check reads.
		{name: "turn running", want: "working", marked: true, report: func(sid string) {
			status.PersistOpen(sid, "working", "hook-prompt")
		}},
		// Controls: a boot reset reports on no turn, and an end from before the send is not this
		// turn's.
		{name: "boot reset", want: "working", marked: true, report: func(sid string) {
			status.Persist(sid, "idle")
		}},
		{name: "earlier turn end", want: "working", marked: true,
			before: func(sid string) { status.PersistTurnEnd(sid, "idle") },
			report: func(string) {}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, m, sid, _ := ocSession(t, "oc_initial_"+strings.ReplaceAll(tc.name, " ", "_"))
			if tc.before != nil {
				tc.before(sid)
			}
			done := onPromptRead(t, p, func() { tc.report(sid) })
			typeInitialPrompt(m.Name, "reply OK")
			<-done
			got, _ := status.Read(sid)
			if got.State != tc.want {
				t.Fatalf("record = %+v, want state %q", got, tc.want)
			}
			if tc.name == "turn running" && got.PromptID != "hook-prompt" {
				t.Errorf("the hook's record was rewritten: %+v", got)
			}
			if _, ok := status.TurnMarkOf(sid); ok != tc.marked {
				t.Errorf("turn mark recorded = %v, want %v", ok, tc.marked)
			}
		})
	}
}
