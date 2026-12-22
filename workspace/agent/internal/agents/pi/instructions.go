package pi

import (
	_ "embed"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/mdblock"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/userinstr"
)

func instructionsDir() string {
	return filepath.Join(paths.AgentStateDir(), "pi-instructions")
}

func instructionsPath() string {
	return filepath.Join(instructionsDir(), "AGENTS.md")
}

func instructionDocument(body string) string {
	return mdblock.Set(mdblock.Set("", "fleet", userinstr.FleetNotes()), "user-notes", body)
}

func (agentImpl) Instructions() agents.InstructionsOps {
	return agents.InstructionsOps{
		Shape: func() agents.InstructionsShape {
			return agents.InstructionsShape{
				Delivery: agents.DeliveryCompose, Measure: agents.MeasureBlock,
				Path: instructionsPath(), PreviewBlock: "user-notes",
			}
		},
		SkillsDir: fleetSkillsDir,
		// The generated file is AF-owned. Publish both blocks together so a
		// child starting during a Settings save reads a complete document.
		User: func(body string) error {
			return agents.WriteFileAtomic(instructionsPath(), []byte(instructionDocument(body)), 0600)
		},
	}
}

//go:embed instructions.ts
var instructionsExtension []byte

const instructionsReadyCommand = "af-instructions-ready"

type launchInstructions struct {
	Document   string `json:"document"`
	Memory     string `json:"memory,omitempty"`
	MemoryTool string `json:"memoryTool,omitempty"`
}

func installInstructions(dir, memoryTool string) (string, error) {
	b, err := os.ReadFile(instructionsPath())
	if errors.Is(err, os.ErrNotExist) {
		b = []byte(instructionDocument(userinstr.Load().Body(session.KindPi)))
	} else if err != nil {
		return "", err
	}
	snapshot := launchInstructions{Document: string(b), MemoryTool: memoryTool}
	if memoryTool != "" {
		snapshot.Memory = mdblock.Set("", "memory-guide", userinstr.MemoryGuide)
	}
	data, err := json.Marshal(snapshot)
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(dir, "af-instructions.json"), data, 0600); err != nil {
		return "", err
	}
	path := filepath.Join(dir, "af-instructions.ts")
	return path, os.WriteFile(path, instructionsExtension, 0600)
}
