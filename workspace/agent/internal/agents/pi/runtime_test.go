package pi

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func runtimeTestConfig(t *testing.T, script string) runtimeConfig {
	t.Helper()
	root := t.TempDir()
	bin := filepath.Join(root, "pi-fixture")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"+script), 0700); err != nil {
		t.Fatal(err)
	}
	return runtimeConfig{
		Name: "pi-runtime-fixture", Bin: bin, Dir: root, AgentDir: root, SessionDir: root,
		Model: "test/model", Env: []string{"PATH=/usr/bin:/bin"},
	}
}

func TestPiRejectedStartupReapsUnresponsiveChild(t *testing.T) {
	config := runtimeTestConfig(t, `
trap '' TERM
printf '%d\n' "$$" > child.pid
printf '%s\n' 'invalid RPC line'
read ignored < blocked
`)
	if err := unix.Mkfifo(filepath.Join(config.Dir, "blocked"), 0600); err != nil {
		t.Fatal(err)
	}
	child, err := startRuntime(t.Context(), config, nil)
	if child != nil || err == nil || !strings.Contains(err.Error(), "invalid pi RPC frame") {
		t.Fatalf("startup = %v, %v", child, err)
	}
	raw, err := os.ReadFile(filepath.Join(config.Dir, "child.pid"))
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	if err := unix.Kill(pid, 0); !errors.Is(err, unix.ESRCH) {
		t.Fatalf("rejected child %d still exists: %v", pid, err)
	}
}

func TestPiRuntimeRejectsMissingOrForeignResumeFile(t *testing.T) {
	config := runtimeTestConfig(t, "echo started > unexpected-start\n")
	outside := filepath.Join(t.TempDir(), "outside.jsonl")
	if err := os.WriteFile(outside, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(config.SessionDir, "linked.jsonl")); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"missing.jsonl", "linked.jsonl", "../outside.jsonl", outside} {
		config.Resume = &conversation{ID: "previous", File: file}
		child, err := startRuntime(t.Context(), config, nil)
		if child != nil || err == nil {
			t.Errorf("Resume(%q) = %v, %v", file, child, err)
		}
	}
	if _, err := os.Stat(filepath.Join(config.Dir, "unexpected-start")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("pi was started with an invalid resume path: %v", err)
	}
}

func TestPiRuntimeRejectsCancelledLaunch(t *testing.T) {
	config := runtimeTestConfig(t, "echo started > unexpected-start\n")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	child, err := startRuntime(ctx, config, nil)
	if child != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("start with cancelled context = %v, %v", child, err)
	}
	if _, err := os.Stat(filepath.Join(config.Dir, "unexpected-start")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("pi was started after cancellation: %v", err)
	}
}

func TestPiRuntimeRejectsFallbackModel(t *testing.T) {
	config := runtimeTestConfig(t, `
read -r request
printf '{"type":"response","id":"1","command":"get_state","success":true,"data":{"sessionId":"new","sessionFile":"%s/new.jsonl","model":{"provider":"test","id":"fallback"}}}\n' "$PWD"
`)
	child, err := startRuntime(t.Context(), config, nil)
	if child != nil || err == nil || !strings.Contains(err.Error(), "did not select the requested model") {
		t.Fatalf("startup with a fallback model = %v, %v", child, err)
	}
}
