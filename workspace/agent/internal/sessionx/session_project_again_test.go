package sessionx

import (
	"encoding/json"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/projectx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// runHook runs part n of the hook as claude does and returns what it prints.
func runHook(t *testing.T, sid, source, part string) string {
	t.Helper()
	in, err := os.CreateTemp(t.TempDir(), "in")
	if err != nil {
		t.Fatal(err)
	}
	_ = json.NewEncoder(in).Encode(map[string]string{"session_id": sid, "source": source})
	_, _ = in.Seek(0, io.SeekStart)
	out, err := os.CreateTemp(t.TempDir(), "out")
	if err != nil {
		t.Fatal(err)
	}
	stdin, stdout := os.Stdin, os.Stdout
	os.Stdin, os.Stdout = in, out
	RunProjectBlockHook([]string{part})
	os.Stdin, os.Stdout = stdin, stdout
	b, err := os.ReadFile(out.Name())
	if err != nil {
		t.Fatal(err)
	}
	_, _ = in.Close(), out.Close()
	return string(b)
}

func TestTheCoordinatorGetsItsBlockAgain(t *testing.T) {
	p := newCoordinatorProbe(t)
	first := p.coordinator(nil)
	stored, _ := projectPrompts.Read(first.Name)
	want := func(name string, block string) {
		t.Helper()
		if got, err := blockAfterCompaction(name); got != block || err != nil {
			t.Errorf("%s gets %q, %v", name, got, err)
		}
	}
	want(first.Name, stored.Block)

	// What the project says now is for new sessions.
	now, err := projectx.Get(p.project.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := projectx.Update(t.Context(), now.ID, now.Revision, projectx.Draft{Name: now.Name, Instructions: "Changed.",
		Repos: []projectx.RepoRef{{Folder: "app"}}}); err != nil {
		t.Fatal(err)
	}
	want(first.Name, stored.Block)

	sid := session.UUID(first.Dir, first.Name)
	var got struct {
		Out struct{ HookEventName, AdditionalContext string } `json:"hookSpecificOutput"`
	}
	if out := runHook(t, sid, "compact", "0"); json.Unmarshal([]byte(out), &got) != nil ||
		got.Out.HookEventName != "SessionStart" || !strings.HasSuffix(got.Out.AdditionalContext, stored.Block) {
		t.Errorf("the hook printed %q", out)
	}
	for _, c := range [][3]string{{sid, "startup", "0"}, {sid, "resume", "0"}, {sid, "compact", "1"}, {sid, "compact", "x"}, {"other", "compact", "0"}} {
		if out := runHook(t, c[0], c[1], c[2]); out != "" {
			t.Errorf("%v printed %q", c, out)
		}
	}

	status, member := p.signed(HandleProjectLaunch, map[string]any{"kind": "claude", "project_id": p.project.ID,
		"project_repo": "app", "initial_prompt": "Look."})
	if status/100 != 2 || member["name"] == first.Name {
		t.Fatalf("launch: %d %v", status, member)
	}
	want(member["name"].(string), "")
	child := p.child(first.Name, nil)
	// The coordinator's child is a repository session: it gets its own text, not the coordinator's.
	if b, err := blockAfterCompaction(child.Name); !strings.Contains(b, "you look after this project's work") || strings.Contains(b, "you do not implement") || err != nil {
		t.Errorf("the repository session gets %q, %v", b, err)
	}
	second := p.coordinator(map[string]any{"coordinator_replaces": first.Name})
	want(first.Name, "")
	if b, err := blockAfterCompaction(second.Name); !strings.Contains(b, "Changed.") || err != nil {
		t.Errorf("the new coordinator gets %q, %v", b, err)
	}
	if out := runHook(t, sid, "compact", "0"); out != "" {
		t.Errorf("a former coordinator's hook printed %q", out)
	}
}
