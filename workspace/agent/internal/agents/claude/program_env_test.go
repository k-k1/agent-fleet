package claude

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// imageClaudeEnv is the claude-related part of the image's ENV block (workspace/Dockerfile).
var imageClaudeEnv = []string{
	"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1",
	"DISABLE_TELEMETRY=1",
	"DISABLE_ERROR_REPORTING=1",
	"DISABLE_AUTOUPDATER=1",
}

// setRemoteControl writes the toggle the Console writes (PUT /claude/settings), or leaves the
// settings file absent for on == nil.
func setRemoteControl(t *testing.T, on *bool) {
	t.Helper()
	if on == nil {
		return
	}
	if err := writeSettings(map[string]any{"remoteControlAtStartup": *on}); err != nil {
		t.Fatal(err)
	}
}

// claudeEnvOf runs program the way tmux does (`sh -c`) from the image environment, with a
// stand-in `claude` that records the environment it was started with, and returns that
// environment as a set of KEY=VALUE lines.
func claudeEnvOf(t *testing.T, program string) map[string]bool {
	t.Helper()
	return claudeEnvFrom(t, program, imageClaudeEnv)
}

// claudeEnvFrom is claudeEnvOf with the environment the pane program inherits given explicitly.
func claudeEnvFrom(t *testing.T, program string, base []string) map[string]bool {
	t.Helper()
	bin, out := t.TempDir(), filepath.Join(t.TempDir(), "env.txt")
	script := "#!/bin/sh\nenv > '" + out + "'\n"
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", "-c", program)
	cmd.Env = append([]string{"PATH=" + bin + ":/usr/bin:/bin"}, base...)
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("running %q: %v\n%s", program, err, b)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("the stand-in claude did not run for %q: %v", program, err)
	}
	got := map[string]bool{}
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		got[l] = true
	}
	return got
}

func hasVar(env map[string]bool, name string) bool {
	for l := range env {
		if strings.HasPrefix(l, name+"=") {
			return true
		}
	}
	return false
}

// The image sets the two gate variables for every agent kind; claude's launch removes them
// (they switch off feature-flag evaluation: MCP skills, and Remote Control refuses to start), and
// only the deployment opt-out keeps them. DISABLE_ERROR_REPORTING and DISABLE_AUTOUPDATER stay in
// every case. The Remote Control toggle no longer matters to the environment.
func TestLaunchEnvUnsetsTelemetryGates(t *testing.T) {
	yes, no := true, false
	for _, tc := range []struct {
		name      string
		keep      string
		toggle    *bool
		wantGates bool
	}{
		{"default, never written", "", nil, false},
		{"default, toggle on", "", &yes, false},
		{"default, toggle off", "", &no, false},
		{"opt-out, toggle on", "1", &yes, true},
		{"opt-out, never written", "1", nil, true},
		{"opt-out spelled true is not the opt-out", "true", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := isolateSlot(t)
			t.Setenv(KeepTelemetryGatesEnv, tc.keep)
			setRemoteControl(t, tc.toggle)
			// Three routes through buildProgram: a new session, a resume (a jsonl exists for
			// the slot), and the first launch of a fork.
			resumed := "88888888-8888-4888-8888-888888888res"
			writeSlotJSONL(t, cfg, "p", resumed)
			for route, program := range map[string]string{
				"new":    buildProgram("99999999-9999-4999-8999-999999999new", "", "", "", "", "", true),
				"resume": buildProgram(resumed, "", "", "", "", "", true),
				"fork":   buildProgram("aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaafrk", "", "", "", "", "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbsrc", true),
			} {
				env := claudeEnvOf(t, program)
				for _, gate := range []string{"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC", "DISABLE_TELEMETRY"} {
					if got := hasVar(env, gate); got != tc.wantGates {
						t.Errorf("%s: %s present = %v, want %v (program %q)", route, gate, got, tc.wantGates, program)
					}
				}
				for _, keep := range imageClaudeEnv[2:] {
					if !env[keep] {
						t.Errorf("%s: %s missing from the claude process", route, keep)
					}
				}
			}
		})
	}
}

// The same through the launch plan startSessionTmux consumes, so a future caller of
// BuildLaunch cannot bypass the unset by building its own program.
func TestBuildLaunchEnvUnsetsTelemetryGates(t *testing.T) {
	for _, keep := range []string{"", "1"} {
		isolateSlot(t)
		t.Setenv(KeepTelemetryGatesEnv, keep)
		plan, err := agentImpl{}.BuildLaunch(session.Meta{Kind: session.KindClaude, Name: "rc-env", Dir: t.TempDir()}, agents.LaunchOpts{})
		if err != nil {
			t.Fatal(err)
		}
		env := claudeEnvOf(t, plan.Program)
		for _, gate := range []string{"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC", "DISABLE_TELEMETRY"} {
			if got := hasVar(env, gate); got != (keep == "1") {
				t.Errorf("keep=%q: %s present = %v", keep, gate, got)
			}
		}
	}
}

// With the gate variables gone, the cross-session channel is closed by the launch settings and
// nothing else (docs/log/58 §58.16-17): the deny list and the inbound refusal must be on the
// command line of every route, in the default case and with the opt-out alike.
func TestLaunchKeepsPeerChannelClosedWithoutGateVariables(t *testing.T) {
	for _, keep := range []string{"", "1"} {
		cfg := isolateSlot(t)
		t.Setenv(KeepTelemetryGatesEnv, keep)
		resumed := "88888888-8888-4888-8888-888888888res"
		writeSlotJSONL(t, cfg, "p", resumed)
		for route, program := range map[string]string{
			"new":    buildProgram("99999999-9999-4999-8999-999999999new", "", "", "", "", "", true),
			"resume": buildProgram(resumed, "", "", "", "", "", true),
			"fork":   buildProgram("aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaafrk", "", "", "", "", "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbsrc", true),
		} {
			// The fixture must reach the branch it names: resume carries --resume, fork --fork-session.
			if (route == "resume" && !strings.Contains(program, "claude --resume '"+resumed+"'")) ||
				(route == "fork" && !strings.Contains(program, "--fork-session")) {
				t.Errorf("%s: fixture took another branch: %q", route, program)
			}
			if keep == "" && !strings.Contains(program, "env -u CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC -u DISABLE_TELEMETRY ") {
				t.Errorf("%s: gate variables are not unset in %q", route, program)
			}
			settings := launchSettingsOf(t, program)
			deny, _ := settings["permissions"].(map[string]any)["deny"].([]any)
			if len(deny) != 2 || deny[0] != "ListAgents" || deny[1] != "SendMessage" {
				t.Errorf("keep=%q %s: permissions.deny = %v", keep, route, deny)
			}
			if settings["crossSessionInbound"] != "refuse" {
				t.Errorf("keep=%q %s: crossSessionInbound = %v", keep, route, settings["crossSessionInbound"])
			}
		}
	}
}

// The Console reads the opt-out from the settings body to explain why Remote Control cannot start.
func TestSettingsBodyReportsKeptGates(t *testing.T) {
	isolateSlot(t)
	for _, tc := range []struct {
		keep string
		want bool
	}{{"", false}, {"1", true}} {
		t.Setenv(KeepTelemetryGatesEnv, tc.keep)
		if got := settingsBody(readSettings())["telemetryGatesKept"]; got != tc.want {
			t.Errorf("keep=%q: telemetryGatesKept = %v, want %v", tc.keep, got, tc.want)
		}
	}
}

// The opt-out has to put the variables into the claude process itself: a native workspace without
// a rootfs starts the pane with an environment that never had the image's ENV, so keeping them
// cannot mean "do not touch the environment". Without the opt-out they stay absent from such an
// environment too.
func TestOptOutSetsGateVariablesFromAnEmptyEnvironment(t *testing.T) {
	for _, keep := range []string{"", "1"} {
		isolateSlot(t)
		t.Setenv(KeepTelemetryGatesEnv, keep)
		env := claudeEnvFrom(t, buildProgram("99999999-9999-4999-8999-999999999new", "", "", "", "", "", true), nil)
		for _, gate := range []string{"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC", "DISABLE_TELEMETRY"} {
			if got := hasVar(env, gate); got != (keep == "1") {
				t.Errorf("keep=%q: %s present = %v from an empty environment", keep, gate, got)
			}
		}
	}
}
