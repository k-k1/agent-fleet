package memoryx

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// A save into a listed repository looks at the folders first. Nothing is written when the caller
// gave up meanwhile, or when another working copy took the folder.
func TestAgentMemorySaveIntoAListedRepository(t *testing.T) {
	home, clone, _ := agentMemTestEnv(t)
	session.WriteMeta(session.Meta{Name: "of-project", Dir: home, Kind: "claude", ProjectID: "prj_1"})
	target := agentMemProjectFor(clone)
	listed, exists := ListedRepos, ProjectExists
	t.Cleanup(func() { ListedRepos, ProjectExists = listed, exists })
	ProjectExists = func(string) bool { return true }

	for _, c := range []struct {
		name          string
		gone, swapped bool
		status        int
	}{
		{"gave-up", true, false, http.StatusInternalServerError},
		{"swapped", false, true, http.StatusBadRequest},
		{"saved", false, false, http.StatusOK},
	} {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		ListedRepos = func(look context.Context, _ string) []ListedRepo {
			if _, bounded := look.Deadline(); !bounded {
				t.Error("the look at the folders has no end")
			}
			if c.gone {
				cancel()
			}
			return []ListedRepo{{Dir: clone, Still: func() bool { return !c.swapped }}}
		}
		body, _ := json.Marshal(agentMemSaveReq{Session: "of-project", Repository: target.ID, Name: c.name, Description: "d", Body: "b"})
		rec := httptest.NewRecorder()
		HandleAgentMemorySave(rec, httptest.NewRequestWithContext(ctx, http.MethodPost, "/", strings.NewReader(string(body))))
		if rec.Code != c.status {
			t.Errorf("%s: %d %s", c.name, rec.Code, rec.Body)
		}
		_, err := agentMemRead(agentMemCallerT(t, "claude-main"), agentMemScopeProject, c.name)
		if written := err == nil; written != (c.status == http.StatusOK) {
			t.Errorf("%s: written = %v", c.name, written)
		}
	}
}
