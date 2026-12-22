package pi

import (
	"path/filepath"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/fleetskills"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
)

func fleetSkillsDir() string { return filepath.Join(instructionsDir(), "skills") }

func (agentImpl) SkillsLayout() agents.SkillsLayout {
	return agents.SkillsLayout{
		Native: agents.SkillsScan,
		Invoke: "/skill:",
		User: []agents.UserSkillRoot{
			{Dir: fleetSkillsDir, Source: "cli", Form: "skills"},
			{Dir: func() string { return filepath.Join(paths.HomeDir(), ".agents", "skills") }, Source: "user", Form: "skills"},
		},
		// Native commands expand inside Pi even with file tools disabled.
		NativeOnly: true,
	}
}

func installManagedResources(dir string, memoryTools bool) error {
	if err := installInstructions(dir, memoryTools); err != nil {
		return err
	}
	return fleetskills.Apply(filepath.Join(dir, "skills"), fleetskills.Load(paths.FleetNotesDir()))
}
