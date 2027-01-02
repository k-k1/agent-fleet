package notice

import (
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

func TestOriginWalk(t *testing.T) {
	metas := map[string]session.Meta{
		"own":        {Origin: session.OriginUser},
		"own-kid":    {Origin: session.OriginSession, OriginSession: "own"},
		"own-grand":  {Origin: session.OriginSession, OriginSession: "own-kid"},
		"run":        {Origin: session.OriginQueue},
		"run-kid":    {Origin: session.OriginSession, OriginSession: "run"},
		"sched":      {Origin: session.OriginSchedule},
		"sched-kid":  {Origin: session.OriginSession, OriginSession: "sched"},
		"handoff":    {Origin: session.OriginUser, OriginSession: "run"},
		"handoffkid": {Origin: session.OriginSession, OriginSession: "handoff"},
		"orphan":     {Origin: session.OriginSession, OriginSession: "gone"},
		"loopA":      {Origin: session.OriginSession, OriginSession: "loopB"},
		"loopB":      {Origin: session.OriginSession, OriginSession: "loopA"},
	}
	read := func(n string) (session.Meta, bool) { m, ok := metas[n]; return m, ok }
	for name, want := range map[string][2]any{
		"own": {"own", false}, "own-kid": {"own", true}, "own-grand": {"own", true},
		"run": {"autorun", false}, "run-kid": {"autorun", true},
		"sched": {"schedule", false}, "sched-kid": {"schedule", true},
		"handoff": {"own", false}, "handoffkid": {"own", true},
		"orphan": {"own", true}, "loopA": {"own", true}, "nometa": {"own", false},
	} {
		o := originWalk(name, read, nil)
		if o.Root != want[0] || o.Child != want[1] {
			t.Errorf("%s: got %+v want %v", name, o, want)
		}
	}
}

func TestPutStampsOriginFromSessionMeta(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	session.WriteMeta(session.Meta{Name: "run", Origin: session.OriginQueue})
	session.WriteMeta(session.Meta{Name: "helper", Origin: session.OriginSession, OriginSession: "run"})
	e := New("question", "helper", "claude", "x")
	if err := Put(e); err != nil {
		t.Fatal(err)
	}
	got := List()
	if len(got) != 1 || got[0].OriginRoot != "autorun" || !got[0].OriginChild {
		t.Fatalf("events=%+v", got)
	}
	// A workspace-level event has no session to walk from.
	ws := New("usage", "", "", "")
	ws.TargetType = "workspace"
	if err := Put(ws); err != nil {
		t.Fatal(err)
	}
	for _, g := range List() {
		if g.ID == ws.ID && g.OriginRoot != "" {
			t.Fatalf("workspace event stamped: %+v", g)
		}
	}
}

func TestOriginWalkProject(t *testing.T) {
	metas := map[string]session.Meta{
		"coord":     {Origin: session.OriginUser, ProjectID: "p1", CoordinatorKey: "k"},
		"repo":      {Origin: session.OriginSession, OriginSession: "coord", ProjectID: "p1", RepositorySessionOf: "p1"},
		"worker":    {Origin: session.OriginSession, OriginSession: "repo", ProjectID: "p1"},
		"direct":    {Origin: session.OriginSession, OriginSession: "coord"},
		"member":    {Origin: session.OriginUser, ProjectID: "p1"},
		"memberkid": {Origin: session.OriginSession, OriginSession: "member", ProjectID: "p1"},
		"handoff":   {Origin: session.OriginUser, OriginSession: "coord", ProjectID: "p1"},
		// The coordinator was archived, which drops its key.
		"oldcoord": {Origin: session.OriginUser, ProjectID: "p1", Archived: true},
		"kept":     {Origin: session.OriginSession, OriginSession: "oldcoord", ProjectID: "p1", RepositorySessionOf: "p1"},
		// A repository session replaced by a recreate, and its worker.
		"replaced":       {Origin: session.OriginSession, ProjectID: "p1", NoticeProject: "p1", Archived: true},
		"replacedworker": {Origin: session.OriginSession, OriginSession: "replaced", ProjectID: "p1"},
		"dead":           {Origin: session.OriginUser, ProjectID: "gone", CoordinatorKey: "k"},
		"deadkid":        {Origin: session.OriginSession, OriginSession: "dead", ProjectID: "gone"},
	}
	read := func(n string) (session.Meta, bool) { m, ok := metas[n]; return m, ok }
	project := func(id string) (string, bool) { return "Fleet", id == "p1" }
	below := Origin{Root: "project", Child: true, Project: "Fleet"}
	for name, want := range map[string]Origin{
		"coord": {Root: "project", Project: "Fleet"},
		"repo":  below, "worker": below, "direct": below, "kept": below,
		"replacedworker": below, "replaced": {Root: "own", Child: true},
		"member": {Root: "own"}, "memberkid": {Root: "own", Child: true}, "handoff": {Root: "own"},
		"dead": {Root: "own"}, "deadkid": {Root: "own", Child: true},
	} {
		if got := originWalk(name, read, project); got != want {
			t.Errorf("%s: got %+v want %+v", name, got, want)
		}
	}
}

func TestPutStampsProjectAndAssistant(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	old := ProjectName
	t.Cleanup(func() { ProjectName = old })
	ProjectName = func(string) (string, bool) { return "Fleet", true }
	session.WriteMeta(session.Meta{Name: "coord", Origin: session.OriginUser, ProjectID: "p1", CoordinatorKey: "k"})
	p := New("question", "coord", "claude", "x")
	a := New("assistant-message", "", "", "")
	a.TargetType = "assistant"
	for _, e := range []Event{p, a} {
		if err := Put(e); err != nil {
			t.Fatal(err)
		}
	}
	got := map[string]Event{}
	for _, e := range List() {
		got[e.ID] = e
	}
	if e := got[p.ID]; e.OriginRoot != "project" || e.OriginChild || e.OriginProject != "Fleet" {
		t.Errorf("coordinator: %+v", e)
	}
	if e := got[a.ID]; e.OriginRoot != "assistant" || e.OriginChild {
		t.Errorf("assistant: %+v", e)
	}
}
