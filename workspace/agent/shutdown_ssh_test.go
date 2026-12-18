package main

import (
	"os"
	"strings"
	"testing"
)

// The Agent ends SSH admission by its own hand when it is told to stop, ahead of the sessions'
// grace: the signal handler cannot be run in a test (it exits the process), so this reads it. A
// stop of any kind sends SIGTERM first, which is why admission does not depend on which
// Control Plane path stopped the Workspace.
func TestShutdownDrainsSSHBeforeAnythingElse(t *testing.T) {
	src, err := os.ReadFile("shutdown.go")
	if err != nil {
		t.Fatal(err)
	}
	text := string(src)
	handler := text[strings.Index(text, "func watchShutdownSignals()"):]
	drain, graceful := strings.Index(handler, "sshx.Drain()"), strings.Index(handler, "gracefulShutdown(budget)")
	if drain < 0 || graceful < 0 || drain > graceful {
		t.Fatalf("watchShutdownSignals must call sshx.Drain() before gracefulShutdown (drain at %d, graceful at %d)", drain, graceful)
	}
}
