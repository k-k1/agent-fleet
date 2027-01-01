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
