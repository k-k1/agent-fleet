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

// The output is read mid-draw: half an error line must not be taken for the whole reason.
func TestDriveOnboardingWaitsForWholeErrorLine(t *testing.T) {
	f := scriptedFlow(t, `printf ' Signing in...\n Got an error: token exch'; sleep 1; printf 'ange failed: oauth2: "invalid_grant"\n'; exec sleep 60`)
	err := driveOnboarding(f, 20*time.Second, func() bool { return false })
	if err == nil || !strings.Contains(err.Error(), "invalid_grant") {
		t.Fatalf("err = %v, want the whole line", err)
	}
}

// Text echoed while the code is typed is not agy's answer.
func TestDriveOnboardingIgnoresEchoedError(t *testing.T) {
	f := scriptedFlow(t, `printf 'Got an error: SECRETCODE\n'; exec sleep 60`)
	err := driveOnboarding(f, time.Second, func() bool { return false })
	if err == nil || !strings.Contains(err.Error(), "never started signing in") || strings.Contains(err.Error(), "SECRETCODE") {
		t.Fatalf("err = %v, want a timeout without the echo", err)
	}
}

func TestDriveOnboardingExit(t *testing.T) {
	const ready = `printf ' Signing in...\n ? for shortcuts'`
	if err := driveOnboarding(scriptedFlow(t, ready), 10*time.Second, func() bool { return true }); err != nil {
		t.Fatalf("signed in, then exited: %v", err)
	}
	start := time.Now()
	err := driveOnboarding(scriptedFlow(t, ready), 20*time.Second, func() bool { return false })
	if err == nil || !strings.Contains(err.Error(), "exited") {
		t.Fatalf("err = %v, want the early exit", err)
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Fatalf("took %s after agy exited", d)
	}
}

// A sign-in that finished during the last sleep still counts.
func TestDriveOnboardingChecksOnceMoreAtTheDeadline(t *testing.T) {
	f := scriptedFlow(t, `printf ' Signing in...\n ? for shortcuts'; exec sleep 60`)
	if f.WaitFor(readyRe, 10*time.Second) == "" {
		t.Fatal("no output")
	}
	if err := driveOnboarding(f, 0, func() bool { return true }); err != nil {
		t.Fatal(err)
	}
}

func TestWithoutCode(t *testing.T) {
	const code = "4/0AbCd"
	for _, msg := range []string{"bad code 4/0AbCd here", "screen: 4 / 0 A b C d"} {
		if got := withoutCode(msg, code); strings.Contains(strings.ReplaceAll(got, " ", ""), code) {
			t.Errorf("withoutCode(%q) = %q", msg, got)
		}
	}
	if got := withoutCode("invalid_grant", code); got != "invalid_grant" {
		t.Errorf("an unrelated message changed: %q", got)
	}
}
