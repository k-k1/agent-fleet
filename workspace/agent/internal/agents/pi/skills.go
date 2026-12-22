package pi

import (
	"path/filepath"
	"strings"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/fleetskills"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"gopkg.in/yaml.v3"
)

func (agentImpl) SkillsLayout() agents.SkillsLayout {
	return agents.SkillsLayout{
		Native:        agents.SkillsScan,
		Invoke:        "/skill:",
		SkillCommands: skillCommands,
		// Native commands expand inside Pi even with file tools disabled.
		NativeOnly: true,
	}
}

func skillCommands(name string) []agents.AdvertisedCommand {
	if name != "" {
		if loaded, ok := loadedSkills(name); ok {
			return loaded
		}
	}
	// These topics go into a fresh private skills directory at launch. The
	// member's native discovery depends on Pi's ignore files and exclusions.
	var commands []agents.AdvertisedCommand
	for stem, text := range fleetskills.Load(paths.FleetNotesDir()) {
		if command, ok := fleetSkillCommand(stem, text); ok {
			commands = append(commands, command)
		}
	}
	return commands
}

func fleetSkillCommand(stem, text string) (agents.AdvertisedCommand, bool) {
	text = strings.TrimPrefix(text, "\ufeff")
	text = strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
	body, ok := strings.CutPrefix(text, "---\n")
	if !ok {
		return agents.AdvertisedCommand{}, false
	}
	header, _, ok := strings.Cut(body, "\n---")
	if !ok {
		return agents.AdvertisedCommand{}, false
	}
	var fields map[string]any
	if err := yaml.Unmarshal([]byte(header), &fields); err != nil {
		return agents.AdvertisedCommand{}, false
	}
	description, _ := fields["description"].(string)
	if strings.TrimSpace(description) == "" {
		return agents.AdvertisedCommand{}, false
	}
	name, _ := fields["name"].(string)
	if name == "" {
		name = fleetskills.Prefix + stem
	}
	return agents.AdvertisedCommand{Name: name, Description: description}, true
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
