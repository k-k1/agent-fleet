package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestAgentNotificationRowOrigin(t *testing.T) {
	decode := func(s string) agentNotification {
		var in agentNotification
		if err := json.Unmarshal([]byte(s), &in); err != nil {
			t.Fatal(err)
		}
		return in
	}
	for _, c := range []struct {
		name, body, root string
		child            bool
	}{
		{"old agent", `{"id":"1","kind":"question","sessionName":"s"}`, "own", false},
		{"autorun child", `{"id":"2","kind":"question","sessionName":"s","originRoot":"autorun","originChild":true}`, "autorun", true},
		{"schedule root", `{"id":"3","kind":"question","sessionName":"s","originRoot":"schedule"}`, "schedule", false},
		{"unknown root", `{"id":"4","kind":"question","sessionName":"s","originRoot":"x","originChild":true}`, "own", true},
		{"project child", `{"id":"5","kind":"question","sessionName":"s","originRoot":"project","originChild":true,"originProject":"Fleet"}`, "project", true},
		{"assistant", `{"id":"6","kind":"assistant-message","targetType":"assistant","originRoot":"assistant"}`, "assistant", false},
	} {
		n := agentNotificationRow(decode(c.body), "m1")
		if n.OriginRoot != c.root || n.OriginChild != c.child {
			t.Errorf("%s: got (%q,%v), want (%q,%v)", c.name, n.OriginRoot, n.OriginChild, c.root, c.child)
		}
	}
}

// One entry with wrongly typed origin keys must neither fail the decode of the response nor take
// its neighbours down.
func TestOutboxWithMalformedOriginStillDecodes(t *testing.T) {
	body := `{"notifications":[{"id":"1","kind":"question","sessionName":"a","originChild":"true","originRoot":7},` +
		`{"id":"2","kind":"question","sessionName":"b","originRoot":"schedule","originChild":true}]}`
	entries, _, ok := readOutboxEntries(strings.NewReader(body), 1<<20)
	if !ok || len(entries) != 2 {
		t.Fatalf("ok=%v entries=%d", ok, len(entries))
	}
	if r, c, _ := entries[0].originOf(); r != "own" || c {
		t.Errorf("malformed = (%q,%v)", r, c)
	}
	if r, c, _ := entries[1].originOf(); r != "schedule" || !c {
		t.Errorf("good = (%q,%v)", r, c)
	}
}

// The project's name is kept under the project root only, and bounded.
func TestOriginProjectName(t *testing.T) {
	long := strings.Repeat("あ", 200)
	for body, want := range map[string]string{
		`{"originRoot":"project","originProject":"Fleet"}`:        "Fleet",
		`{"originRoot":"own","originProject":"Fleet"}`:            "",
		`{"originRoot":"project","originProject":7}`:              "",
		`{"originRoot":"project","originProject":"` + long + `"}`: strings.Repeat("あ", maxOriginProject),
	} {
		var in agentNotification
		if err := json.Unmarshal([]byte(body), &in); err != nil {
			t.Fatal(err)
		}
		if got := agentNotificationRow(in, "m1").OriginProject; got != want {
			t.Errorf("%.60s: got %q", body, got)
		}
	}
}

// The deadline is kept as sent; one of the wrong type becomes unreadable, which pushes nothing.
func TestPushUntilIsCarried(t *testing.T) {
	for body, want := range map[string]string{
		`{}`: "", `{"pushUntil":null}`: "", `{"pushUntil":7}`: "invalid",
		`{"pushUntil":"2027-01-02T22:00:00Z"}`: "2027-01-02T22:00:00Z",
	} {
		var in agentNotification
		if err := json.Unmarshal([]byte(body), &in); err != nil {
			t.Fatal(err)
		}
		if got := agentNotificationRow(in, "m1").PushUntil; got != want {
			t.Errorf("%s: got %q", body, got)
		}
	}
}
