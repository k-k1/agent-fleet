package claude

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/projectx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

func TestOnlyACoordinatorHasTheProjectHooks(t *testing.T) {
	t.Setenv("AGENT_SESSION_CMD", "")
	for _, coordinator := range []bool{false, true} {
		program := buildProgramPinned([]string{"TEST_ROUTE=kept"}, "sid", "", "", "", "", "", true, false, map[bool]string{true: "coord"}[coordinator], false, "af")
		settings := launchSettingsOf(t, strings.ReplaceAll(program, `'\''`, `\u0027`)) // the helper reads up to the next quote
		b, _ := json.Marshal(settings["hooks"])
		if got := strings.Count(string(b), ProjectHookSubcommand); got != map[bool]int{true: ProjectParts}[coordinator] {
			t.Errorf("coordinator %v: %d hooks in %s", coordinator, got, b)
		}
		if want := session.ShellQuote(paths.ConfigExePath()) + " " + ProjectHookSubcommand + " 0"; coordinator && !strings.Contains(string(b), want) {
			t.Errorf("the hooks do not run %s: %s", want, b)
		}
		guard := session.ShellQuote(paths.ConfigExePath()) + " " + ProjectGuardSubcommand + " " + session.ShellQuote("coord") + " || true"
		if got := strings.Contains(string(b), guard); got != coordinator {
			t.Errorf("coordinator %v: the edit guard %q in %s", coordinator, guard, b)
		}
		if coordinator && !strings.Contains(string(b), `"matcher":"`+projectGuardTools+`"`) {
			t.Errorf("the guard is not limited to the file tools: %s", b)
		}
		if coordinator && !strings.Contains(string(b), `"matcher":"compact|clear"`) {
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
	if n := len(projectx.Again(projectx.WithRole(projectx.Block(p, repos)), ProjectPartSize)); n > ProjectParts {
		t.Errorf("%d parts for %d hooks", n, ProjectParts)
	}
}
