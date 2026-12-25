package agy

import (
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
)

// What an agy sign-in writes that matters (measured on a real sign-in under a scratch HOME): the
// login's files (token_files.go), which alone run `agy models`, and on a first connection the
// onboarding state. ~/.config/antigravity/credential-user-scope is not needed.

func fileExists(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && !fi.IsDir()
}

// seedStagingSettings writes the staging home's settings.json before agy starts: loginDir is
// trusted (so no trust prompt) and telemetry is off, as the live settings are.
func seedStagingSettings(stage, loginDir string) error {
	b, err := json.MarshalIndent(map[string]any{
		"trustedWorkspaces": []string{loginDir},
		"enableTelemetry":   false,
	}, "", "  ")
	if err != nil {
		return err
	}
	return agents.WriteFileAtomic(filepath.Join(cliDirIn(stage), "settings.json"), append(b, '\n'), 0o600)
}

// onboardingState is agy's record of the finished onboarding (color scheme, terms) under home.
func onboardingState(home string) string {
	return filepath.Join(cliDirIn(home), "jetski_state.pbtxt")
}

// installLogin installs the staged sign-in into home: the token under the name the sign-in gave it,
// the choice of that name, and the onboarding state when home has none. The choice comes after the
// token, so a failure in between leaves the previous login in use. A legacy token beside a new
// unified one stays, as agy itself leaves it: agy sessions already running still refresh it.
//
// Without the onboarding state a first connection's sessions would open on the screens the staging
// run already answered; a home that has one keeps its own.
func installLogin(stage, home string) error {
	src := TokenPathIn(stage)
	name := filepath.Base(src)
	if err := agents.InstallFile(src, filepath.Join(cliDirIn(home), name), 0o600); err != nil {
		return err
	}
	if err := selectToken(home, name); err != nil {
		return err
	}
	if fileExists(onboardingState(home)) || !fileExists(onboardingState(stage)) {
		return nil
	}
	return agents.InstallFile(onboardingState(stage), onboardingState(home), 0o600)
}
