package agy

import (
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
)

func scriptedFlow(t *testing.T, script string) *agents.Flow {
	t.Helper()
	f, err := agents.StartFlow(exec.Command("sh", "-c", script))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.Close)
	return f
}

// A rejected code must fail as soon as agy says so, with agy's reason. The text is the output
// measured on 1.6.4; agy stays running on "Press any key to go back."
func TestDriveOnboardingRejectedCode(t *testing.T) {
	f := scriptedFlow(t, `printf 'SECRETCODE\n Signing in...\n\n Got an error: token exchange failed: oauth2: "invalid_grant" "Bad Request"\n\n Press any key to go back.'; exec sleep 60`)
	start := time.Now()
	err := driveOnboarding(f, 20*time.Second, func() bool { return false })
	if err == nil || !strings.Contains(err.Error(), "invalid_grant") {
		t.Fatalf("err = %v, want agy's invalid_grant line", err)
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Fatalf("took %s: waited out the timeout instead of reading the error", d)
	}
}

// An unknown screen names itself in the error, without the echoed code.
func TestDriveOnboardingTimeoutShowsLastScreen(t *testing.T) {
	f := scriptedFlow(t, `printf 'SECRETCODE\n Signing in...\n A brand new screen'; exec sleep 60`)
	err := driveOnboarding(f, 2*time.Second, func() bool { return false })
	if err == nil || !strings.Contains(err.Error(), "A brand new screen") {
		t.Fatalf("err = %v, want the last screen", err)
	}
	if strings.Contains(err.Error(), "SECRETCODE") {
		t.Fatalf("the error leaks the code: %v", err)
	}
}

func TestDriveOnboardingSuccess(t *testing.T) {
	f := scriptedFlow(t, `printf ' Signing in...\n ? for shortcuts'; exec sleep 60`)
	if err := driveOnboarding(f, 10*time.Second, func() bool { return true }); err != nil {
		t.Fatal(err)
	}
}
