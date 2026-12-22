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
		Native:             agents.SkillsScan,
		Invoke:             "/skill:",
		LoadedSkills:       loadedSkills,
		RequireDescription: true,
		User: []agents.UserSkillRoot{
			{Dir: fleetSkillsDir, Source: "cli", Form: "skills"},
			{Dir: func() string { return filepath.Join(paths.HomeDir(), ".agents", "skills") }, Source: "user", Form: "skills"},
		},
		// Native commands expand inside Pi even with file tools disabled.
		NativeOnly: true,
	}
}

func installManagedResources(dir, memoryTool string) (string, error) {
	path, err := installInstructions(dir, memoryTool)
	if err != nil {
		return "", err
	}
	return path, fleetskills.Apply(filepath.Join(dir, "skills"), fleetskills.Load(paths.FleetNotesDir()))
}

func loadedSkills(name string) ([]agents.AdvertisedCommand, bool) {
	h, ok := lifecycle.Get(name)
	if !ok {
		return nil, false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.availableLocked() {
		return nil, false
	}
	return h.child.skills, true
}
