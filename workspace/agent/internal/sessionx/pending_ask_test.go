package sessionx

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
)

func TestPendingAskOf(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	m := session.Meta{Name: "ask1", Dir: "/w", Kind: session.KindClaude}
	sid := session.UUID(m.Dir, m.Name)
	if a, ok := PendingAskOf(m); ok {
		t.Fatalf("nothing pending, got %+v", a)
	}
	q := json.RawMessage(`[{"question":"Which?","options":[{"label":"A"}]}]`)
	status.WritePendingQuestion(sid, q)
	one, ok := PendingAskOf(m)
	if !ok || one.Kind != "question" || one.ID == "" || len(one.Questions) != 1 || one.Questions[0].Options[0].Label != "A" {
		t.Fatalf("question: %+v %v", one, ok)
	}
	if again, _ := PendingAskOf(m); again.ID != one.ID {
		t.Fatal("reading twice changed the id")
	}
	// The same words asked again are another asking: an answer to the first must not fit it.
	status.RemovePendingQuestion(sid)
	time.Sleep(20 * time.Millisecond)
	status.WritePendingQuestion(sid, q)
	two, _ := PendingAskOf(m)
	if two.ID == one.ID {
		t.Fatal("the question put again kept its id")
	}
	if !status.PromoteCarried(sid, "halt") {
		t.Fatal("not carried")
	}
	status.RemovePendingQuestion(sid)
	if c, ok := PendingAskOf(m); !ok || c.Kind != "question" || c.ID == "" || len(c.Questions) != 1 {
		t.Fatalf("carried: %+v %v", c, ok)
	}
	status.RemoveCarried(sid)
	status.WritePendingPlanCall(sid, "do it", "call1")
	if p, ok := PendingAskOf(m); !ok || p.Kind != "plan" || p.Plan != "do it" || p.ID == "" {
		t.Fatalf("plan: %+v %v", p, ok)
	}
}
