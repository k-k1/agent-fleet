//go:build contract

// The launch dialog names a project's model pin from the files (launch_project.go) rather than
// from a running Codex. These pin what that reading assumes.
package codex

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestDriftCodexProjectModelLayers: the nearest .codex/config.toml up to the .git root wins per
// key over the user config.
func TestDriftCodexProjectModelLayers(t *testing.T) {
	proj := driftProjectDir(t)
	sub := filepath.Join(proj, "sub")
	for file, body := range map[string]string{
		filepath.Join(proj, ".codex", "config.toml"): "model = \"af-drift-root\"\nmodel_reasoning_effort = \"low\"\n",
		filepath.Join(sub, ".codex", "config.toml"):  "model = \"af-drift-sub\"\n",
		filepath.Join(proj, ".git", "HEAD"):          "ref: refs/heads/main\n",
		filepath.Join(proj, ".git", "objects", "x"):  "",
		filepath.Join(proj, ".git", "refs", "x"):     "",
	} {
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cl := startDriftAppServerSeeded(t, func(home string) {
		seedUserConfig(t, home, "model = \"af-drift-user\"\n[projects."+tomlString(proj)+"]\ntrust_level = \"trusted\"\n")
	})
	res, err := cl.call("thread/start", map[string]any{"cwd": sub, "ephemeral": true}, 15*time.Second)
	if err != nil {
		t.Fatalf("thread/start: %v", err)
	}
	for _, want := range []string{`"model":"af-drift-sub"`, `"reasoningEffort":"low"`} {
		if !strings.Contains(string(res), want) {
			t.Fatalf("thread/start lacks %s: %s", want, res)
		}
	}
}

// TestDriftCodexRefusesLegacyProfileKey: a `profile` key stops the config from loading, so the
// dialog names no model from such a file. If this fails, profiles apply again and have to be read.
func TestDriftCodexRefusesLegacyProfileKey(t *testing.T) {
	cl := startDriftAppServerSeeded(t, func(home string) {
		seedUserConfig(t, home, "model = \"af-drift-user\"\nprofile = \"p\"\n[profiles.p]\nmodel = \"af-drift-profile\"\n")
	})
	res, err := cl.call("thread/start", map[string]any{"ephemeral": true}, 15*time.Second)
	if err == nil || !strings.Contains(err.Error(), "profile") {
		t.Fatalf("thread/start with a legacy profile = %s, %v; want a refusal naming it", res, err)
	}
}

func seedUserConfig(t *testing.T, home, body string) {
	t.Helper()
	dir := filepath.Join(home, ".codex")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}
