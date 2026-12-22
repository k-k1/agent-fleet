package pi

import (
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

func installInstructions(dir string, memoryTools bool) error {
	b, err := os.ReadFile(instructionsPath())
	if errors.Is(err, os.ErrNotExist) {
		b = []byte(instructionDocument(userinstr.Load().Body(session.KindPi)))
	} else if err != nil {
		return err
	}
	if memoryTools {
		// Use the MCP run arguments chosen for this child, at launch time.
		b = append(b, '\n')
		b = append(b, mdblock.Set("", "memory-guide", userinstr.MemoryGuide)...)
	}
	if len(b) == 0 {
		return nil
	}
	return os.WriteFile(filepath.Join(dir, "AGENTS.md"), b, 0600)
}
