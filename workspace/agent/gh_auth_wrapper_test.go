package main

import (
	"os/exec"
	"testing"
)

// The wrapper is a shell script with a shell test of its own; this runs it in CI.
func TestGhAuthWrapper(t *testing.T) {
	out, err := exec.Command("bash", "../gh-auth-wrapper-test.sh").CombinedOutput()
	if err != nil {
		t.Fatalf("gh-auth-wrapper-test.sh: %v\n%s", err, out)
	}
}
