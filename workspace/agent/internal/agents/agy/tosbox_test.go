package agy

// The sign-in's answer to the terms screen: whatever the data-collection box starts as, Done is
// pressed only while it shows unchecked.

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestTosBox(t *testing.T) {
	for name, c := range map[string]struct {
		out            string
		checked, drawn bool
	}{
		"not drawn yet":       {"Terms of Service & Data Use\n", false, false},
		"unchecked":           {"> [ ] Yes, I agree to help improve\n[Previous]      [Done]", false, true},
		"checked":             {"> [x] Yes, I agree to help improve\n[Previous]      [Done]", true, true},
		"toggled off":         {"> [x] Yes, I agree to help improve\n[Previous]      [Done] ]", false, true},
		"toggled on":          {"> [ ] Yes, I agree to help improve\n[Previous]      [Done]x]", true, true},
		"a bracket before it": {"a[x]\n> [ ] Yes, I agree to help improve", false, true},
	} {
		if checked, drawn := tosBox(c.out); checked != c.checked || drawn != c.drawn {
			t.Errorf("%s: tosBox = %v, %v, want %v, %v", name, checked, drawn, c.checked, c.drawn)
		}
	}
}

func TestDriveOnboardingLeavesTheBoxUnchecked(t *testing.T) {
	const (
		head      = `stty raw -echo; printf ' Signing in...\r\n Terms of Service & Data Use\r\n'; `
		unchecked = `printf ' > [ ] Yes, I agree to help improve\r\n [Previous]      [Done]'; `
		checked   = `printf ' > [x] Yes, I agree to help improve\r\n [Previous]      [Done]'; `
		// done reads Down, Right, Enter (7 bytes) and leaves the screen.
		done  = `dd bs=1 count=7 2>/dev/null >>"$KEYS"; printf '\r\n ? for shortcuts'; exec sleep 60`
		patch = `dd bs=1 count=1 2>/dev/null >>"$KEYS"; printf '\033[3;4H ]'; `
		walk  = keyDown + "\x1b[C" + keyEnter
	)
	for name, c := range map[string]struct {
		script, keys string
		fails        bool
	}{
		"unchecked":           {head + unchecked + done, walk, false},
		"checked":             {head + checked + patch + done, keyEnter + walk, false},
		"the row comes late":  {head + `sleep 1; ` + checked + patch + done, keyEnter + walk, false},
		"the toggle is eaten": {head + checked + `exec cat >>"$KEYS"`, keyEnter, true},
		"the row never shows": {head + `exec cat >>"$KEYS"`, "", true},
	} {
		t.Run(name, func(t *testing.T) {
			keys := filepath.Join(t.TempDir(), "keys")
			t.Setenv("KEYS", keys)
			f := scriptedFlow(t, c.script)
			timeout := 20 * time.Second
			if c.fails {
				timeout = 3 * time.Second
			}
			err := driveOnboarding(f, testCode, timeout, func() bool { return true })
			if (err != nil) != c.fails {
				t.Fatalf("err = %v, want failure %v", err, c.fails)
			}
			got, _ := os.ReadFile(keys)
			if string(got) != c.keys {
				t.Errorf("keys = %q, want %q", got, c.keys)
			}
		})
	}
}
