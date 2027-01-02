package projectx

import (
	"context"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/notice"
)

func TestNoticeKnowsProjectNames(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	p, err := Create(context.Background(), Draft{Name: "Fleet"})
	if err != nil {
		t.Fatal(err)
	}
	if name, ok := notice.ProjectName(p.ID); !ok || name != "Fleet" {
		t.Fatalf("got %q %v", name, ok)
	}
	if _, ok := notice.ProjectName("nope"); ok {
		t.Fatal("an unknown project has a name")
	}
}
