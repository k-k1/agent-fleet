package sessionx

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
)

func TestPendingAskOf(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	m := session.Meta{Name: "ask1", Dir: "/w", Kind: session.KindClaude}
	sid := session.UUID(m.Dir, m.Name)
	if a, ok := PendingAskOf(m, true); ok {
		t.Fatalf("nothing pending, got %+v", a)
	}
	q := json.RawMessage(`[{"question":"Which?","options":[{"label":"A"}]}]`)
	status.WritePendingQuestion(sid, q)
	one, ok := PendingAskOf(m, true)
	if !ok || one.Kind != "question" || one.ID == "" || len(one.Questions) != 1 || one.Questions[0].Options[0].Label != "A" {
		t.Fatalf("question: %+v %v", one, ok)
	}
	if again, _ := PendingAskOf(m, true); again.ID != one.ID {
		t.Fatal("reading twice changed the id")
	}
	// The same words asked again are another asking: an answer to the first must not fit it.
	status.RemovePendingQuestion(sid)
	time.Sleep(20 * time.Millisecond)
	status.WritePendingQuestion(sid, q)
	two, _ := PendingAskOf(m, true)
	if two.ID == one.ID {
		t.Fatal("the question put again kept its id")
	}
	if !status.PromoteCarried(sid, "halt") {
		t.Fatal("not carried")
	}
	if c, ok := PendingAskOf(m, false); !ok || c.Kind != "question" || c.ID != two.ID || len(c.Questions) != 1 {
		t.Fatalf("carried: %+v %v, want the asking %s", c, ok, two.ID)
	}
	// What is up now and what was carried are two things: a stopped row shows the carried one.
	status.RemovePendingQuestion(sid)
	status.WritePendingPlanCall(sid, "do it", "call1")
	if c, _ := PendingAskOf(m, false); c.Kind != "question" {
		t.Fatalf("a stopped session answered the live file: %+v", c)
	}
	if p, ok := PendingAskOf(m, true); !ok || p.Kind != "plan" || p.Plan != "do it" || p.ID == "" {
		t.Fatalf("plan: %+v %v", p, ok)
	}
	status.RemovePendingPlan(sid)

	// claude can notify twice for one prompt, which rewrites the file.
	status.WritePendingPermissionCall(sid, "Bash", "npm ci", "tool1")
	first, ok := PendingAskOf(m, true)
	time.Sleep(20 * time.Millisecond)
	status.WritePendingPermissionCall(sid, "Bash", "npm ci", "tool1")
	if again, _ := PendingAskOf(m, true); !ok || first.Kind != "permission" || again.ID != first.ID {
		t.Fatalf("permission notified twice: %+v then %+v", first, again)
	}
	status.WritePendingPermissionCall(sid, "Bash", "npm ci", "tool2")
	if next, _ := PendingAskOf(m, true); next.ID == first.ID {
		t.Fatal("the next call's prompt has the same id")
	}
}

// Nothing may be stamped, archived or told as stopped because tmux could not be asked.
func TestSessionRowsCheckedStopsOnAFailedProbe(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AF_SESSIONS_DIR", t.TempDir())
	session.WriteMeta(session.Meta{Name: "run1", Dir: "/w", Kind: session.KindShell})
	old := liveNamesChecked
	t.Cleanup(func() { liveNamesChecked = old })
	liveNamesChecked = func() (map[string]bool, error) { return nil, errors.New("no answer") }
	if l, err := SessionRowsChecked(context.Background()); err == nil {
		t.Fatalf("answered %+v", l)
	}
	if m, ok := session.ReadMeta("run1"); !ok || m.StoppedAt != "" {
		t.Fatalf("the failed probe stamped the session: %+v %v", m, ok)
	}
	if err := os.WriteFile(session.MetaPath("bad1"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	liveNamesChecked = func() (map[string]bool, error) { return map[string]bool{"bad1": true}, nil }
	l, err := SessionRowsChecked(context.Background())
	if err != nil || len(l.Rows) != 1 || l.Rows[0].Name != "run1" || len(l.Unreadable) != 1 || l.Unreadable[0] != "bad1" {
		t.Fatalf("rows %+v unreadable %v err %v", l.Rows, l.Unreadable, err)
	}
}
