package grok

import (
	"context"
	"os/exec"
	"strings"
	"time"
	"unicode"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
)

var modelCatalog = &agents.SWRProbe[[]agents.ModelChoice]{
	TTL: time.Minute, ColdBudget: 5 * time.Second,
	Probe: probeModelCatalog,
}

func (agentImpl) ListModels(agents.ModelQuery) agents.ModelListing {
	if _, err := exec.LookPath(bin()); err != nil {
		return agents.ModelListing{Enumerated: -1}
	}
	return agents.ModelListing{Models: modelCatalog.Get(), Enumerated: -1}
}

func probeModelCatalog() ([]agents.ModelChoice, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin(), disableAutoUpdate, "models")
	cmd.Env = cliEnv(Home())
	output, err := cmd.Output()
	if err != nil {
		return nil, false
	}
	return parseModelCatalog(string(output))
}

// The pinned CLI lists model IDs under this heading, with a star and a suffix on the
// current route's default. That route's list can omit IDs the CLI still accepts (docs/log/141).
func parseModelCatalog(output string) ([]agents.ModelChoice, bool) {
	var list []agents.ModelChoice
	inList := false
	seen := make(map[string]bool)
	for line := range strings.SplitSeq(output, "\n") {
		line = strings.TrimSpace(line)
		if !inList {
			inList = line == "Available models:"
			continue
		}
		if line == "" {
			continue
		}
		end := strings.IndexFunc(line, unicode.IsSpace)
		if end < 0 {
			return list, true
		}
		id := strings.TrimSpace(line[end:])
		switch line[:end] {
		case "*":
			id = strings.TrimSuffix(id, " (default)")
		case "-":
		default:
			return list, true
		}
		// Quoted custom model IDs can contain spaces.
		if id == "" || strings.ContainsFunc(id, unicode.IsControl) || seen[id] {
			continue
		}
		seen[id] = true
		list = append(list, agents.ModelChoice{ID: id, Label: id})
	}
	return list, inList
}
