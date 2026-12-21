package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// ssmChildEnv makes TestMain run af-ssm with the newline-separated arguments it holds.
const ssmChildEnv = "AF_TEST_SSM_CHILD"

// The hosts of a member in the end-to-end tests below: one of each shape af-ssm has to tell apart.
// A host called "list" must open, "ghost" names a profile Settings no longer has, and the
// instance ids are the documentation's, not real ones.
func ssmTestHosts() []map[string]any {
	return []map[string]any{
		{"id": "h1", "alias": "web", "profileId": "p1", "instanceId": "i-0123456789abcdef0", "documentName": "AF-RunAs"},
		{"id": "h2", "alias": "db", "profileId": "p1", "instanceId": "i-0123456789abcdef1", "region": "eu-west-1"},
		{"id": "h3", "alias": "list", "profileId": "p1", "instanceId": "i-0123456789abcdef2"},
		{"id": "h4", "alias": "ghost", "profileId": "gone", "instanceId": "i-0123456789abcdef3"},
	}
}

func (r *sshRig) ssm(t *testing.T, withPTY bool, args ...string) (int, string) {
	t.Helper()
	return r.runChild(t, ssmChildEnv, withPTY, nil, args...)
}

func readSSMArgs(t *testing.T, rig *sshRig) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(rig.home, "ssmArgs"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// The acceptance case of #6775, over a Workspace SSH login: the process has none of the Agent's
// variables, the hosts come through the Agent's socket, the expired login is run in the terminal
// (#6774), and the session starts as af-aws-exec's child with the host's region, instance and
// run-as document and the profile's credentials.
func TestSSMOverSSHOpensTheHostThroughAWSExec(t *testing.T) {
	rig := newSSHRig(t, true)
	rig.hosts = ssmTestHosts()
	code, out := rig.ssm(t, true, "web")
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	for _, want := range []string{sshWarn, sshWhy, "ABCD-EFGH", "SESSION-STARTED"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	got := readSSMArgs(t, rig)
	if want := "ssm start-session --target=i-0123456789abcdef0 --document-name=AF-RunAs region=us-west-2 key=ASIAFAKE"; got != want {
		t.Errorf("aws ran as %q, want %q", got, want)
	}
	if strings.Contains(out, "bridge-token") {
		t.Errorf("the bridge token is in the output:\n%s", out)
	}
}

// A host's own region wins over its profile's, and a host called "list" is a host, not the
// listing: that is why the listing is a flag.
func TestSSMHostRegionAndAHostCalledList(t *testing.T) {
	rig := newSSHRig(t, true)
	rig.hosts = ssmTestHosts()
	os.WriteFile(filepath.Join(rig.home, "loggedIn"), nil, 0o600)
	if code, out := rig.ssm(t, true, "db"); code != 0 || !strings.Contains(readSSMArgs(t, rig), "--target=i-0123456789abcdef1 region=eu-west-1") {
		t.Fatalf("db: exit %d, aws ran as %q:\n%s", code, readSSMArgs(t, rig), out)
	}
	if code, out := rig.ssm(t, true, "list"); code != 0 || !strings.Contains(readSSMArgs(t, rig), "--target=i-0123456789abcdef2") {
		t.Fatalf("list: exit %d, aws ran as %q:\n%s", code, readSSMArgs(t, rig), out)
	}
}

func TestSSMListShowsTheHostsAndNoSecrets(t *testing.T) {
	rig := newSSHRig(t, true)
	rig.hosts = ssmTestHosts()
	code, out := rig.ssm(t, false, "--list") // ssh host cmd: no terminal
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	want := []string{
		"db\ti-0123456789abcdef1\teu-west-1\tprod\t-",
		"ghost\ti-0123456789abcdef3\t-\t-\t-\t(its profile is not among the exported Settings profiles",
		"list\ti-0123456789abcdef2\tus-west-2\tprod\t-",
		"web\ti-0123456789abcdef0\tus-west-2\tprod\tAF-RunAs",
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != len(want) {
		t.Fatalf("lines = %q", lines)
	}
	for i, w := range want {
		if !strings.HasPrefix(lines[i], w) {
			t.Errorf("line %d = %q, want prefix %q", i, lines[i], w)
		}
	}
	if strings.Contains(out, "bridge-token") || strings.Contains(out, "ASIAFAKE") {
		t.Errorf("a secret is in the listing:\n%s", out)
	}
}

func TestSSMUnknownAliasPrintsCandidatesAndExits2(t *testing.T) {
	rig := newSSHRig(t, true)
	rig.hosts = ssmTestHosts()
	for alias, wantIn := range map[string][]string{
		"we":  {"web"},               // near: part of a host's alias
		"xyz": {"web", "db", "list"}, // nothing near: all of them
	} {
		code, out := rig.ssm(t, true, alias)
		if code != 2 || !strings.Contains(out, "no host "+`"`+alias+`"`) || readSSMArgs(t, rig) != "" {
			t.Fatalf("%s: exit %d, session %q:\n%s", alias, code, readSSMArgs(t, rig), out)
		}
		for _, w := range wantIn {
			if !strings.Contains(out, "\n  "+w+"\t") {
				t.Errorf("%s: candidates lack %q:\n%s", alias, w, out)
			}
		}
	}
}

func TestSSMRefusesAHostWhoseProfileIsGone(t *testing.T) {
	rig := newSSHRig(t, true)
	rig.hosts = ssmTestHosts()
	code, out := rig.ssm(t, true, "ghost")
	if code != 1 || !strings.Contains(out, "not among the exported Settings profiles") || readSSMArgs(t, rig) != "" {
		t.Fatalf("exit %d, session %q:\n%s", code, readSSMArgs(t, rig), out)
	}
}

// --no-login never prompts: exit 3 with the login command, and no session.
func TestSSMNoLoginNeverPromptsAndStartsNothing(t *testing.T) {
	rig := newSSHRig(t, true)
	rig.hosts = ssmTestHosts()
	code, out := rig.ssm(t, true, "--no-login", "web")
	if code != 3 || strings.Contains(out, "ABCD-EFGH") || readSSMArgs(t, rig) != "" || !strings.Contains(out, "aws sso login --profile") {
		t.Fatalf("exit %d, session %q:\n%s", code, readSSMArgs(t, rig), out)
	}
}

// An older Control Plane sends no hosts key: say so, which is not the same as "you have none".
func TestSSMAnOlderControlPlaneSendsNoHosts(t *testing.T) {
	rig := newSSHRig(t, true)
	code, out := rig.ssm(t, false, "--list")
	if code != 1 || !strings.Contains(out, "does not send SSM hosts yet") {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	rig.hosts = []map[string]any{}
	code, out = rig.ssm(t, false, "--list")
	if code != 0 || !strings.Contains(out, "you have no SSM hosts") {
		t.Fatalf("a member with no hosts: exit %d:\n%s", code, out)
	}
}

// Without an Agent to ask, a Workspace SSH shell knows nothing of Settings.
func TestSSMWithoutAnAgentHasNoHosts(t *testing.T) {
	rig := newSSHRig(t, false)
	rig.hosts = ssmTestHosts()
	code, out := rig.ssm(t, true, "web")
	if code != 1 || !strings.Contains(out, "does not export Settings profiles") || readSSMArgs(t, rig) != "" {
		t.Fatalf("exit %d:\n%s", code, out)
	}
}
