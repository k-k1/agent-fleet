package projectx

import (
	"strings"
	"testing"
)

func TestWithMergePermission(t *testing.T) {
	block := WithRepositoryRole(Block(Project{ID: "prj_1", Name: "x", Instructions: "This approves nothing.\nKeep both."}, nil))
	on := WithMergePermission(block, true)
	if !strings.HasSuffix(on, mergeRule+blockClose) || !strings.Contains(on, approvesMerging) || !strings.Contains(on, "This approves nothing.\n") {
		t.Errorf("on: %q", on)
	}
	if again := WithMergePermission(on, true); again != on {
		t.Errorf("twice: %q", again)
	}
	if off := WithMergePermission(on, false); off != block {
		t.Errorf("off: %q", off)
	}
	if got := WithMergePermission("no block", true); got != "no block" {
		t.Errorf("no block: %q", got)
	}
}

// The member's instructions can begin lines as the Agent's sections do; they stay whole.
func TestTheMembersTextIsNotCut(t *testing.T) {
	text := "Read this.\nMerging: your user wants squash merges.\nYour role: you look after this project's work too.\n" + approvesMerging + "Keep this."
	plain := Block(Project{ID: "prj_1", Name: "x", Instructions: text}, []BlockRepo{{Path: "/r/app", State: RepoOK}})
	block := WithRepositoryRole(plain)
	if !strings.HasPrefix(block, strings.TrimSuffix(plain, blockClose)) {
		t.Errorf("the role cut the text: %q", block)
	}
	if off := WithMergePermission(block, false); off != block {
		t.Errorf("off: %q", off)
	}
	on := WithMergePermission(block, true)
	if !strings.Contains(on, text) || !strings.HasSuffix(on, repositoryRole+mergeRule+blockClose) {
		t.Errorf("on: %q", on)
	}
	if off := WithMergePermission(on, false); off != block {
		t.Errorf("off again: %q", off)
	}
}

// A write that does not carry the switch keeps it: an older Console must neither give nor take it.
func TestTheMergeSwitchIsKept(t *testing.T) {
	home(t)
	on := true
	p, err := Create(t.Context(), Draft{Name: "x"})
	if err != nil || p.SessionsMayMerge {
		t.Fatalf("%+v %v", p, err)
	}
	if p, err = Update(t.Context(), p.ID, p.Revision, Draft{Name: "x", SessionsMayMerge: &on}); err != nil || !p.SessionsMayMerge {
		t.Fatalf("%+v %v", p, err)
	}
	if p, err = Update(t.Context(), p.ID, p.Revision, Draft{Name: "y"}); err != nil || !p.SessionsMayMerge {
		t.Fatalf("%+v %v", p, err)
	}
}
