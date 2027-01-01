package sessionx

import (
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/projectx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// setMayMerge saves the switch as the member's form does.
func (p *projectProbe) setMayMerge(on bool) {
	p.t.Helper()
	cur, err := projectx.Get(p.project.ID)
	if err != nil {
		p.t.Fatal(err)
	}
	if _, err := projectx.Update(p.t.Context(), cur.ID, cur.Revision, projectx.Draft{Name: cur.Name, Instructions: cur.Instructions,
		Repos: []projectx.RepoRef{{Folder: "app"}}, SessionsMayMerge: &on}); err != nil {
		p.t.Fatal(err)
	}
}

func TestOnlyARepositorySessionIsGivenTheMerge(t *testing.T) {
	p := newCoordinatorProbe(t)
	p.setMayMerge(true)
	boss := p.starting(nil)
	typed := make(chan string, 4)
	deliverInitialPromptFn = func(_, text string, _ initialRaise) { typed <- text }
	repo := p.child(boss.Name, nil)
	if text := <-typed; !strings.Contains(text, "\nMerging:") || strings.Contains(text, "approves nothing.\n") {
		t.Errorf("the repository session's prompt is %q", text)
	}
	worker := p.child(repo.Name, map[string]any{"title": "worker"})
	if text := <-typed; strings.Contains(text, "\nMerging:") || !strings.Contains(text, "approves nothing.\n") {
		t.Errorf("the worker's prompt is %q", text)
	}
	may := func(name string) bool {
		m, ok := session.ReadMeta(name)
		if !ok {
			t.Fatal("no record of " + name)
		}
		return mayMergeNow(m)
	}
	for name, want := range map[string]bool{repo.Name: true, worker.Name: false, boss.Name: false} {
		if may(name) != want {
			t.Errorf("%s may merge: %v", name, !want)
		}
	}
	// Turned off, it reaches the running session: the answer and the text after a compaction.
	again := func() string {
		block, err := blockAfterCompaction(repo.Name)
		if err != nil {
			t.Fatal(err)
		}
		return block
	}
	if b := again(); strings.Count(b, "\nMerging:") != 1 {
		t.Errorf("after a compaction: %q", b)
	}
	p.setMayMerge(false)
	if b := again(); may(repo.Name) || strings.Contains(b, "\nMerging:") || !strings.Contains(b, "approves nothing.\n") {
		t.Errorf("turned off: %q", b)
	}
	p.setMayMerge(true)
	if _, err := projectx.SetPaused(t.Context(), p.project.ID); err != nil {
		t.Fatal(err)
	}
	if may(repo.Name) {
		t.Error("a paused project lets a session merge")
	}
}

// The switch is off by default, and the text then says nothing about merging.
func TestWithoutTheSwitchNothingIsSaidAboutMerging(t *testing.T) {
	p := newCoordinatorProbe(t)
	boss := p.starting(nil)
	typed := make(chan string, 2)
	deliverInitialPromptFn = func(_, text string, _ initialRaise) { typed <- text }
	repo := p.child(boss.Name, nil)
	if text := <-typed; strings.Contains(text, "\nMerging:") || !strings.Contains(text, "approves nothing.\n") {
		t.Errorf("the repository session's prompt is %q", text)
	}
	if m, _ := session.ReadMeta(repo.Name); mayMergeNow(m) {
		t.Error("it may merge without the switch")
	}
}
