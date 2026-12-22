package pi

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpreg"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

const mcpPreviewEnv = "AF_PI_MCP_PREVIEW"

func mcpPreviewEnabled() bool { return approvalPreviewEnabled() && os.Getenv(mcpPreviewEnv) == "1" }

// prepareFleetMCP writes only AF's builtin to the private runtime directory.
// Any token the stdio process needs arrives through the launch environment.
func prepareFleetMCP(dir, name string, source, env []string) ([]string, bool, error) {
	if !session.ValidName(name) {
		return nil, false, errors.New("Pi's Agent Fleet MCP requires a session name")
	}
	args, ok := mcpreg.BuiltinRunArgs(mcpreg.BuiltinAF)
	if !ok {
		return nil, false, errors.New("Pi could not resolve Agent Fleet's MCP command")
	}
	type server struct {
		Command  string   `json:"command"`
		Args     []string `json:"args"`
		Exposure string   `json:"exposure"`
	}
	config := struct {
		Servers map[string]server `json:"mcpServers"`
	}{Servers: map[string]server{
		mcpreg.AFServerName(): {Command: paths.ConfigExePath(), Args: args, Exposure: "direct"},
	}}
	b, err := json.Marshal(config)
	if err != nil {
		return nil, false, err
	}
	if err := os.WriteFile(filepath.Join(dir, "mcp.json"), b, 0600); err != nil {
		return nil, false, err
	}
	for _, entry := range source {
		key, _, ok := strings.Cut(entry, "=")
		if ok && (key == "AGENT_ADDR" || key == "AGENT_TOKEN") {
			env = append(env, entry)
		}
	}
	return agents.WithSessionEnv(env, name), slices.Contains(args, "--agent-memory"), nil
}
