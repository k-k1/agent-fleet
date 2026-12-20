package sessionx

// A create's initial prompt on a kind with no conversation log to diff settles delivered when the
// kind's own source shows it, and unknown (never failed) when nothing does (#6620).

import (
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

func TestOpencodeInitialPromptSettlesFromItsStore(t *testing.T) {
	for _, tc := range []struct {
		name   string
		accept bool
		want   string
	}{
		{name: "accepted", accept: true, want: session.InitialPromptDelivered},
		{name: "nothing in the store", want: session.InitialPromptUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, m, _, db := ocSession(t, "oc_initial_state_"+tc.name[:3])
			prev, prevWindow := initialNudgePause, initialSourceWindow
			t.Cleanup(func() { initialNudgePause, initialSourceWindow = prev, prevWindow })
			initialSourceWindow = 3 * time.Second
			initialNudgePause = func() {
				if tc.accept {
					ocAccept(t, db, m.CWD(), "reply OK")
				}
			}
			if tc.want == session.InitialPromptUnknown {
				initialSourceWindow = 100 * time.Millisecond
			}
			if got := typeInitialPrompt(m.Name, "reply OK"); got != tc.want {
				t.Fatalf("typeInitialPrompt = %q, want %q", got, tc.want)
			}
		})
	}
}

// Every kind this fix names has a source read that reaches typeInitialPrompt, so none of them can
// go back to settling unknown without a test saying so.
func TestInitialPromptKindsHaveASourceRead(t *testing.T) {
	for _, kind := range []string{session.KindCodex, session.KindOpencode, session.KindCopilot} {
		tr := liveStateTraits(kind)
		if tr.InitialTurnSeen == nil && tr.PromptSeen == nil && tr.InputSeen == nil {
			t.Errorf("%s: no way to see the initial prompt in the kind's source", kind)
		}
	}
}
