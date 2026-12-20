package grok

import (
	"log"
	"path/filepath"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/grokconfig"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/mdblock"
)

func instructionsPath(home string) string { return filepath.Join(home, "AGENTS.md") }

func applyInstructionBlock(name, body string) error {
	home := Home()
	return grokconfig.WithLock(home, func() error {
		return mdblock.EditFile(instructionsPath(home), 0o600, 0o700, false, func(text string) (string, error) {
			return mdblock.SetSafe(text, name, body)
		})
	})
}

func skillsDir() string { return filepath.Join(Home(), "skills") }

var _ agents.Instructions = agentImpl{}

func (agentImpl) Instructions() agents.InstructionsOps {
	return agents.InstructionsOps{
		Shape: func() agents.InstructionsShape {
			return agents.InstructionsShape{
				Delivery: agents.DeliveryCompose, Measure: agents.MeasureBlock,
				Path: instructionsPath(Home()), PreviewBlock: "user-notes",
			}
		},
		Fleet: func(body string) error {
			if body == "" {
				return nil
			}
			return applyInstructionBlock("fleet", body)
		},
		SkillsDir: skillsDir,
		User:      func(body string) error { return applyInstructionBlock("user-notes", body) },
		Memory:    func(body string) error { return applyInstructionBlock("memory-guide", body) },
	}
}

func (agentImpl) SkillsLayout() agents.SkillsLayout {
	return agents.SkillsLayout{
		Native:      agents.SkillsScan,
		Invoke:      "/",
		Project:     []agents.SkillRoot{{Rel: ".grok/skills", Form: "skills"}},
		ProjectDirs: agents.SkillDirsCWDToGitRoot,
		User:        []agents.UserSkillRoot{{Dir: skillsDir, Source: "user", Form: "skills"}},
		NativeConvs: []string{".grok/skills"},
		Shared:      &agents.SharedSkillRoot{Origin: ".grok", Dir: skillsDir},
	}
}

// ApplyRTK toggles the instruction read by Grok on its next launch.
func ApplyRTK(on bool) {
	body := ""
	if on {
		body = "## rtk (token saver)\n\nUse `rtk` for shell commands that produce long output, for example " +
			"`rtk git status` and `rtk cargo test`. Use the original command when you need the full output.\n"
	}
	if err := applyInstructionBlock("rtk", body); err != nil {
		log.Printf("grok: cannot update RTK instructions: %v", err)
	}
}
