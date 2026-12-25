package agy

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The screens below are what 1.6.4 drew, against a scripted Google endpoint.
const (
	planHead = ` Signing in...\n Signed in as mock@example.com\n Select plan\n Your plans\n`
	planTail = `2. Other plan options\nUse a Gemini Enterprise plan or a Google Cloud project.\n3. Sign out\n↑/↓ Navigate · enter Select`
	planPro  = ` > 1. g1-pro-tier\nHigher usage limits, billed through Google One\n`
)

// The login is written only after the plan is confirmed, so the sign-in needs that key.
func TestDriveOnboardingConfirmsTheOnlyPlan(t *testing.T) {
	token := filepath.Join(t.TempDir(), "token")
	f := scriptedFlow(t, `printf '`+planHead+planPro+planTail+`'; read x; touch `+token+`; printf '\n ? for shortcuts'; exec sleep 60`)
	if err := driveOnboarding(f, testCode, 20*time.Second, func() bool { return fileExists(token) }); err != nil {
		t.Fatal(err)
	}
}

// What cannot be chosen for the member ends at once with the reason, and presses nothing: the
// selected row of an account without a plan opens the Google Cloud project form.
func TestDriveOnboardingLeavesThePlanToTheMember(t *testing.T) {
	for name, c := range map[string]struct{ rows, want string }{
		"none":           {` No plan found\n No plan found for this account.\n > 1. Other plan options\nUse a Gemini Enterprise plan.\n2. Retry\n3. Sign out\n↑/↓ Navigate · enter Select`, "no plan"},
		"none, unmarked": {` No plan found\n 1. Other plan options\n2. Retry\n3. Sign out\n↑/↓ Navigate · enter Select`, "no plan"},
		"code in a plan": {planPro + `2. ` + testCode + `\n3. Other plan options\n↑/↓ Navigate · enter Select`, "(g1-pro-tier, [code])"},
		"two":            {planPro + `2. Acme Workspace\n3. Other plan options\n4. Sign out\n↑/↓ Navigate · enter Select`, "(g1-pro-tier, Acme Workspace)"},
	} {
		t.Run(name, func(t *testing.T) {
			pressed := filepath.Join(t.TempDir(), "pressed")
			f := scriptedFlow(t, `printf '`+planHead+c.rows+`'; read x; touch `+pressed+`; exec sleep 60`)
			start := time.Now()
			err := driveOnboarding(f, testCode, 20*time.Second, func() bool { return false })
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
			if d := time.Since(start); d > 10*time.Second {
				t.Fatalf("took %s: waited out the timeout", d)
			}
			if _, err := os.Stat(pressed); err == nil {
				t.Fatal("a key was pressed")
			}
		})
	}
}

// One plan, but Enter would act on another row, or on one that cannot be read: no key, and the
// timeout shows the screen.
func TestDriveOnboardingPressesOnlyOnThePlanRow(t *testing.T) {
	const plan = ` 1. g1-pro-tier\n`
	for name, rows := range map[string]string{
		"another row":   plan + ` > 2. Other plan options\n3. Sign out\n↑/↓ Navigate · enter Select`,
		"no marker":     plan + planTail,
		"marker moved":  planPro + planTail + `\n 1. g1-pro-tier\n > 2. Other plan options\n`,
		"marker erased": planPro + planTail + `\n 1. g1-pro-tier\n`,
	} {
		t.Run(name, func(t *testing.T) {
			pressed := filepath.Join(t.TempDir(), "pressed")
			f := scriptedFlow(t, `printf '`+planHead+rows+`'; read x; touch `+pressed+`; exec sleep 60`)
			err := driveOnboarding(f, testCode, 2*time.Second, func() bool { return false })
			if err == nil || !strings.Contains(err.Error(), "timed out") {
				t.Fatalf("err = %v, want the timeout", err)
			}
			if _, err := os.Stat(pressed); err == nil {
				t.Fatal("a key was pressed")
			}
		})
	}
}

// Two polls in a row must agree, whatever the reading is.
func TestAnswerPlanWaitsForASecondReading(t *testing.T) {
	text := strings.ReplaceAll(planHead+` 1. Other plan options\n2. Retry\nenter Select`, `\n`, "\n")
	var seen planScreen
	for i, c := range []struct {
		out  string
		fail bool
	}{{text, false}, {"redrawing", false}, {text, false}, {text, true}} {
		if _, err := answerPlan(nil, &seen, c.out); (err != nil) != c.fail {
			t.Fatalf("poll %d: err = %v, want a failure: %v", i, err, c.fail)
		}
	}
}

func TestReadPlansRedraw(t *testing.T) {
	text := func(s string) string { return strings.ReplaceAll(s, `\n`, "\n") }
	for name, c := range map[string]struct {
		out, selected string
		plans         int
	}{
		"the same rows again":    {planHead + planPro + planTail + `\n` + planPro + planTail, "g1-pro-tier", 1},
		"redrawn before the end": {planHead + planPro + planPro + planTail, "g1-pro-tier", 1},
		"a second plan arrives":  {planHead + planPro + planTail + `\n2. Acme Workspace\n3. Other plan options\n4. Sign out`, "g1-pro-tier", 2},
		"the plan arrives late":  {planHead + ` > 1. Other plan options\n2. Retry\n3. Sign out\nenter Select\n` + planPro + planTail, "g1-pro-tier", 1},
	} {
		if plans, sel, ok := readPlans(text(c.out)); !ok || len(plans) != c.plans || sel != c.selected {
			t.Errorf("%s: plans = %q, selected = %q, ok = %v", name, plans, sel, ok)
		}
	}
}

func TestReadPlans(t *testing.T) {
	text := func(s string) string { return strings.ReplaceAll(s, `\n`, "\n") }
	full := text(planHead + planPro + planTail)
	if plans, sel, ok := readPlans(full); !ok || len(plans) != 1 || plans[0] != "g1-pro-tier" || sel != "g1-pro-tier" {
		t.Fatalf("plans = %q, selected = %q, ok = %v", plans, sel, ok)
	}
	// Any cut before the footer is a screen still being drawn.
	for i := range full {
		if _, _, ok := readPlans(full[:i]); ok && !strings.Contains(full[:i], "enter Select") {
			t.Fatalf("read a half-drawn screen: %q", full[:i])
		}
	}
	if _, sel, ok := readPlans(strings.Replace(full, " > 1.", " 1.", 1)); !ok || sel != "" {
		t.Fatalf("selected = %q, ok = %v without a marker", sel, ok)
	}
}
