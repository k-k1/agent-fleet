package claude

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/projectx"
)

func TestOnlyACoordinatorHasTheProjectHooks(t *testing.T) {
	t.Setenv("AGENT_SESSION_CMD", "")
	for _, coordinator := range []bool{false, true} {
		settings := launchSettingsOf(t, buildProgramPinned([]string{"TEST_ROUTE=kept"}, "sid", "", "", "", "", "", true, false, coordinator, "af"))
		b, _ := json.Marshal(settings["hooks"])
		if got := strings.Count(string(b), ProjectHookSubcommand); got != map[bool]int{true: ProjectParts}[coordinator] {
			t.Errorf("coordinator %v: %d hooks in %s", coordinator, got, b)
		}
		if coordinator && !strings.Contains(string(b), `"matcher":"compact"`) {
			t.Errorf("the hooks run at every start: %s", b)
		}
		if settings["crossSessionInbound"] != "refuse" || settings["permissions"] == nil || settings["env"] == nil {
			t.Errorf("coordinator %v lost settings: %v", coordinator, settings)
		}
	}
}

func TestTheLargestBlockFitsTheHooks(t *testing.T) {
	p := projectx.Project{ID: "prj_0123456789abcdef", Name: strings.Repeat("n", projectx.MaxName),
		Instructions: strings.Repeat("x", projectx.MaxInstructions)}
	var repos []projectx.BlockRepo
	for range projectx.MaxRepos {
		repos = append(repos, projectx.BlockRepo{Path: "/home/member/repos/" + strings.Repeat("r", 255), State: projectx.RepoMissing})
	}
	if n := len(projectx.Again(projectx.Block(p, repos), ProjectPartSize)); n > ProjectParts {
		t.Errorf("%d parts for %d hooks", n, ProjectParts)
	}
}
