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
