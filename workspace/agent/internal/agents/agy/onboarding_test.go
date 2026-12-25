package agy

import (
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
)

// testCode is the code the scripted flows pretend was pasted.
const testCode = "4/0SECRETCODE"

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
	f := scriptedFlow(t, `printf '4/0SECRETCODE\n Signing in...\n\n Got an error: token exchange failed: oauth2: "invalid_grant" "Bad Request"\n\n Press any key to go back.'; exec sleep 60`)
	start := time.Now()
	err := driveOnboarding(f, testCode, 20*time.Second, func() bool { return false })
	if err == nil || !strings.Contains(err.Error(), "invalid_grant") {
		t.Fatalf("err = %v, want agy's invalid_grant line", err)
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Fatalf("took %s: waited out the timeout instead of reading the error", d)
	}
}

// An unknown screen names itself in the error, without the echoed code.
func TestDriveOnboardingTimeoutShowsLastScreen(t *testing.T) {
	f := scriptedFlow(t, `printf '4/0SECRETCODE\n Signing in...\n A brand new screen'; exec sleep 60`)
	err := driveOnboarding(f, testCode, 2*time.Second, func() bool { return false })
	if err == nil || !strings.Contains(err.Error(), "A brand new screen") {
		t.Fatalf("err = %v, want the last screen", err)
	}
	if strings.Contains(err.Error(), testCode) {
		t.Fatalf("the error leaks the code: %v", err)
	}
}

func TestDriveOnboardingSuccess(t *testing.T) {
	f := scriptedFlow(t, `printf ' Signing in...\n ? for shortcuts'; exec sleep 60`)
	if err := driveOnboarding(f, testCode, 10*time.Second, func() bool { return true }); err != nil {
		t.Fatal(err)
	}
}

// The output is read mid-draw: half an error line must not be taken for the whole reason, whether
// the read stopped in the text or at a carriage return, which Flow.Clean turns into a newline.
func TestDriveOnboardingWaitsForWholeErrorLine(t *testing.T) {
	rest := map[string]string{"text": "", "carriage return": `\r Got an error: token exch`}
	for name, sep := range map[string]string{"text": "", "carriage return": `\r`} {
		t.Run(name, func(t *testing.T) {
			f := scriptedFlow(t, `printf ' Signing in...\n Got an error: token exch`+sep+`'; sleep 1; printf '`+rest[name]+`ange failed: oauth2: "invalid_grant"\n\n Press any key to go back.'; exec sleep 60`)
			err := driveOnboarding(f, testCode, 20*time.Second, func() bool { return false })
			if want := `agy could not sign in: token exchange failed: oauth2: "invalid_grant". Start again and paste a new code`; err == nil || err.Error() != want {
				t.Fatalf("err = %v, want %s", err, want)
			}
		})
	}
}

// The prompt may be drawn after a cursor move, and a reason may span lines.
func TestDriveOnboardingErrorLayouts(t *testing.T) {
	for name, c := range map[string]struct{ out, want string }{
		"ESC M before the prompt": {`bad\n\033M Press any key`, "agy could not sign in: bad."},
		"two lines":               {`first\n second\n\n Press any key`, "agy could not sign in: first second."},
	} {
		t.Run(name, func(t *testing.T) {
			f := scriptedFlow(t, `printf ' Signing in...\n Got an error: `+c.out+`'; exec sleep 60`)
			err := driveOnboarding(f, testCode, 5*time.Second, func() bool { return false })
			if err == nil || !strings.HasPrefix(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
		})
	}
}

// Text echoed while the code is typed is not agy's answer.
func TestDriveOnboardingIgnoresEchoedError(t *testing.T) {
	f := scriptedFlow(t, `printf 'Got an error: 4/0SECRETCODE\n'; exec sleep 60`)
	err := driveOnboarding(f, testCode, time.Second, func() bool { return false })
	if err == nil || !strings.Contains(err.Error(), "never started signing in") || strings.Contains(err.Error(), testCode) {
		t.Fatalf("err = %v, want a timeout without the echo", err)
	}
}

func TestDriveOnboardingExit(t *testing.T) {
	const ready = `printf ' Signing in...\n ? for shortcuts'`
	if err := driveOnboarding(scriptedFlow(t, ready), testCode, 10*time.Second, func() bool { return true }); err != nil {
		t.Fatalf("signed in, then exited: %v", err)
	}
	start := time.Now()
	err := driveOnboarding(scriptedFlow(t, ready), testCode, 20*time.Second, func() bool { return false })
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
	if err := driveOnboarding(f, testCode, 0, func() bool { return true }); err != nil {
		t.Fatal(err)
	}
}

// No piece of the code may reach an error, wherever agy's output repeats it.
func TestDriveOnboardingHidesTheCode(t *testing.T) {
	const pastedTrust = "copied " + trustPrompt + " DUMMYTAIL"
	const pastedNote = "memo Signing in... Got an error: DUMMYTAIL"
	for name, c := range map[string]struct{ code, out, leak string }{
		"cut by the length limit": {testCode, ` Signing in...\n 4/0SECRETCODE ` + strings.Repeat("x", 290), "CODE"},
		"spaced by a redraw":      {testCode, ` Signing in...\n 4 / 0 S E C R E T C O D E`, "C O D E"},
		"URL-encoded":             {testCode, ` Signing in...\n Got an error: bad 4%%2F0SECRETCODE\n Press any key`, "SECRET"},
		"pasted encoded":          {"4%2F0SECRETCODE", ` Signing in...\n 4/0SECRETCODE`, "SECRET"},
		"paste with trust prompt": {pastedTrust, pastedTrust, "DUMMYTAIL"},
		"trust prompt unreadable": {testCode, ` Signing in...\n ` + trustPrompt + ` 4/0SECRETCODE`, "SECRET"},
		"paste with the mark":     {pastedNote, pastedNote + `\n Press any key`, "DUMMYTAIL"},
	} {
		t.Run(name, func(t *testing.T) {
			f := scriptedFlow(t, `printf '`+c.out+`'; exec sleep 60`)
			err := driveOnboarding(f, c.code, time.Second, func() bool { return false })
			if err == nil || strings.Contains(err.Error(), c.leak) {
				t.Fatalf("err = %v, leaks %q", err, c.leak)
			}
		})
	}
}

// A short wrong paste is no code: hiding it would only damage the reason.
func TestCodeHiderShortPaste(t *testing.T) {
	if got := codeHider("grant")("invalid_grant"); got != "invalid_grant" {
		t.Fatalf("got %q", got)
	}
}

// The stored account describes the previous login: when the new one is not read in time, the
// card must show none rather than the old one.
func TestCaptureAccountDropsThePreviousAccount(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	saveAccount("old@example.com", "Pro")
	if email, _ := loadAccount(); email != "old@example.com" {
		t.Fatalf("setup: stored account = %q", email)
	}
	captureAccount(scriptedFlow(t, `exec sleep 60`), 0)
	if email, _ := loadAccount(); email != "" {
		t.Fatalf("account after a failed capture = %q, want none", email)
	}
}
