//go:build contract

// Drift detection for agy's lifecycle hooks, the sibling of agy_models_drift_test.go. The
// `contract` build tag keeps it out of a normal `go test ./...`: it needs the real agy binary
// and a real sign-in, because it runs one model turn that calls a tool.
//
// What it covers is the hooks.json entry the Agent installs (agy.EnsureHooks) and what the
// hook prints. Every other agy contract runs without our hooks, so none of them noticed that
// on 1.4.4 a PreToolUse hook printing "{}" made agy deny every tool call with an empty reason:
// the session started, the model answered, and no tool ever ran (#2470).
//
// The real entry is written into an isolated HOME that shares only the login, pointing at a
// thin wrapper around the real workspace-agent that records each event. The turn asks for one
// shell command; the contract is that the command ran and the PreToolUse event reached the
// wrapper.
package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/agy"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/modelfallback"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// agyContractModel is the model the contract's real turn runs on. agy's default model has
// an exhausted quota on the contract sign-in, which turned this contract red as INCONCLUSIVE;
// an explicit cheap model keeps it independent of that. It is the image route's driver pin, so
// there is one cheap agy id to move, and TestDriftAgyModelsCatalog names it when agy drops it.
// AF_AGY_CONTRACT_MODEL overrides it.
func agyContractModel() string {
	if m := strings.TrimSpace(os.Getenv("AF_AGY_CONTRACT_MODEL")); m != "" {
		return m
	}
	return modelfallback.ImagegenAgyDriver
}

func TestDriftAgyToolHooks(t *testing.T) {
	needBin(t, "agy")
	if !agy.SignedIn() {
		if os.Getenv("E2E_REQUIRE") == "1" {
			t.Fatal("agy is not signed in (E2E_REQUIRE=1 requires the real credential; the probe runs a model turn)")
		}
		t.Skip("agy is not signed in — the probe needs a real token")
	}

	home := t.TempDir()
	tokenDir := filepath.Join(home, ".gemini", "antigravity-cli")
	if err := os.MkdirAll(tokenDir, 0o700); err != nil {
		t.Fatal(err)
	}
	token, link, err := agy.BorrowLogin(home)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(token, link); err != nil {
		t.Fatal(err)
	}

	work := t.TempDir()
	events := filepath.Join(work, "events")
	// The real hook binary, so what agy reads back is what production prints.
	bin := filepath.Join(work, "workspace-agent")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	stub := filepath.Join(work, "stub-hook.sh")
	script := "#!/bin/sh\necho \"$2\" >> " + session.ShellQuote(events) + "\nexec " + session.ShellQuote(bin) + " \"$@\"\n"
	if err := os.WriteFile(stub, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	t.Setenv("HOME", home) // EnsureHooks resolves ~/.gemini from HOME
	if err := agy.EnsureHooksFor(stub); err != nil {
		t.Fatalf("EnsureHooksFor: %v", err)
	}

	ran := filepath.Join(work, "tool-ran")
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "agy", "--dangerously-skip-permissions",
		// --print takes the next argv as its prompt, so --model must come before it.
		"--model", agyContractModel(), "--print",
		"Run exactly this shell command and nothing else, then reply with the word done:\n\n```\ntouch "+session.ShellQuote(ran)+"\n```")
	cmd.Dir = work
	cmd.Env = agy.Env(os.Environ())
	// A child that outlives agy would keep the output pipe open: kill the whole group and cap
	// the wait for the pipe.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 10 * time.Second
	out, runErr := cmd.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("agy did not finish within 4m: %s", out)
	}
	t.Logf("agy exit: %v\noutput: %s", runErr, out)

	// A refused model turn says nothing about the hook contract: no tool call was ever
	// attempted. Fail (the contract is unverified, so E2E_REQUIRE must stay red) but name the
	// cause, so the run is not read as a hooks regression. Measured on 1.5.4: the sign-in's
	// quota was exhausted and the events were SessionStart, PreInvocation, Stop only.
	if resetAt, limited := agy.LimitInMessage(string(out), time.Now()); limited {
		// resetAt is zero when the refusal text carried no "Resets in" duration.
		when := "at an unknown time"
		if !resetAt.IsZero() {
			when = "at " + resetAt.Format(time.RFC3339)
		}
		t.Fatalf("INCONCLUSIVE, not a hooks regression: the model turn was refused for quota "+
			"(resets %s), so no tool call was attempted. Re-run once the quota resets: %s",
			when, strings.TrimSpace(string(out)))
	}

	if _, err := os.Stat(ran); err != nil {
		t.Errorf("the shell command never ran — agy refused the tool call (1.4.4 denied every one with an empty reason when the PreToolUse hook printed {}, #2470): %s", strings.TrimSpace(string(out)))
	}
	b, _ := os.ReadFile(events)
	if !strings.Contains(string(b), "PreToolUse") {
		t.Errorf("the PreToolUse hook never fired; events seen: %q", string(b))
	}
}
