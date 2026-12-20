package grok

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/mdblock"
)

func TestGrokInstructionsPreserveTheMembersFile(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	a := agentImpl{}
	ops := a.Instructions()
	path := filepath.Join(Home(), "AGENTS.md")
	if shape := ops.Shape(); shape.Path != path || shape.Measure != agents.MeasureBlock || shape.PreviewBlock != "user-notes" {
		t.Fatalf("instructions shape = %+v", shape)
	}
	if err := os.MkdirAll(Home(), 0o700); err != nil {
		t.Fatal(err)
	}
	const original = "# Member-owned instructions\n"
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, edit := range []struct {
		apply func(string) error
		body  string
	}{
		{ops.Fleet, "Workspace instructions"},
		{ops.User, "User instructions"},
		{ops.Memory, "Memory instructions"},
		{ops.Fleet, ""},
		{ops.User, ""},
	} {
		if err := edit.apply(edit.body); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	if !strings.HasPrefix(text, original) || !mdblock.Has(text, "fleet") ||
		mdblock.Has(text, "user-notes") || !mdblock.Has(text, "memory-guide") {
		t.Fatalf("instructions after updates = %q", text)
	}
	layout := a.SkillsLayout()
	if layout.Native != agents.SkillsScan || layout.Invoke != "/" || len(layout.User) != 1 ||
		layout.User[0].Dir() != filepath.Join(Home(), "skills") || ops.SkillsDir() != layout.User[0].Dir() {
		t.Fatalf("skills layout = %+v", layout)
	}
}
