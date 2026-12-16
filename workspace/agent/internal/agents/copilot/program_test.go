package copilot

import (
	"strings"
	"testing"
)

// The launch line is visible in ps, tmux and the pane, so no sign-in token may reach it: a
// Terminal session signs in through gh (workspace/gh-auth-wrapper.sh), not through argv.
func TestBuildProgramCarriesNoToken(t *testing.T) {
	const secret = "fake-token-value"
	for _, v := range []string{"COPILOT_GITHUB_TOKEN", "GH_TOKEN", "GITHUB_TOKEN"} {
		t.Setenv(v, secret)
	}
	t.Setenv("AGENT_COPILOT_CMD", "")
	t.Setenv("AGENT_COPILOT_FLAGS", "")
	for _, mode := range []string{"", "plan"} {
		line := buildProgram("some-model", "high", mode, "3f0c1a52-8f4e-4b7e-9a55-1c2d3e4f5a6b", mode == "")
		if strings.Contains(line, secret) || strings.Contains(line, "TOKEN") {
			t.Fatalf("launch line carries a token: %q", line)
		}
	}
}
