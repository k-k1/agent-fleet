package projectx

import (
	"strings"
	"testing"
)

func TestWithRole(t *testing.T) {
	block := Block(Project{ID: "prj_1", Name: "x", Instructions: "Keep both."}, nil)
	with := WithRole(block)
	if !strings.HasPrefix(with, strings.TrimSuffix(block, blockClose)) || !strings.HasSuffix(with, coordinatorRole+blockClose) {
		t.Errorf("the block is %q", with)
	}
	if again := WithRole(with); again != with {
		t.Errorf("the role is there twice: %q", again)
	}
	if got := WithRole("no block"); got != "no block" {
		t.Errorf("text that is no block became %q", got)
	}
	if got := WithoutBlock(with + "\n\nFix it."); got != "Fix it." {
		t.Errorf("the task is %q", got)
	}
}

// A block that carries an earlier wording of the role gets the current one in its place.
func TestWithRoleReplacesAnEarlierWording(t *testing.T) {
	block := Block(Project{ID: "prj_1", Name: "x", Instructions: "Keep both."}, nil)
	old := strings.TrimSuffix(block, blockClose) + roleStart + ", and you do not implement.\n- An older line.\n" + blockClose
	if got := WithRole(old); got != WithRole(block) {
		t.Errorf("the block is %q", got)
	}
}
