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
// The profile Settings names when the host is picked must still be that account when the
// credentials are fetched: a relabel in between (the profile now another account) refuses.
func TestSSMPinsTheRunToTheProfilesAccount(t *testing.T) {
	rig := newSSHRig(t, true)
	rig.hosts = ssmTestHosts()
	rig.profileAccount = "999999999999" // Settings says this; the login is 123456789012
	os.WriteFile(filepath.Join(rig.home, "loggedIn"), nil, 0o600)
	code, out := rig.ssm(t, true, "web")
	if code == 0 || readSSMArgs(t, rig) != "" || !strings.Contains(out, "999999999999") {
		t.Fatalf("exit %d, session %q:\n%s", code, readSSMArgs(t, rig), out)
	}
}

// The CP could not read the hosts but the profiles are good: say so, which is neither "none"
// nor "an older Control Plane".
func TestSSMTheControlPlaneCouldNotReadTheHosts(t *testing.T) {
	rig := newSSHRig(t, true)
	rig.hostsUnavailable = true
	code, out := rig.ssm(t, false, "--list")
	if code != 1 || !strings.Contains(out, "could not read your SSM hosts this time") || strings.Contains(out, "does not send SSM hosts yet") {
		t.Fatalf("exit %d:\n%s", code, out)
	}
}

// --help, --version and a bad option answer before anything pulls Settings, for af-aws-exec and
// af-ssm alike: a Control Plane that is down must not delay them, and nothing is rewritten.
func TestHelpAndVersionPullNothing(t *testing.T) {
	rig := newSSHRig(t, true)
	for _, args := range [][]string{{"--help"}, {"--version"}, {"--bogus"}} {
		rig.hits.Store(0)
		rig.run(t, false, nil, args...)
		rig.ssm(t, false, args...)
		if n := rig.hits.Load(); n != 0 {
			t.Errorf("%v pulled Settings %d time(s)", args, n)
		}
	}
	rig.hits.Store(0)
	if code, out := rig.ssm(t, false, "--list"); code != 1 && code != 0 || rig.hits.Load() == 0 {
		t.Fatalf("control: --list did not pull (exit %d):\n%s", code, out)
	}
}

// In a Console shell the process has the Agent's environment and pulls itself. A Control Plane that
// is down must not put its address or the transport's words on the terminal, from af-ssm or from the
// af-aws-exec it hands the pull to.
func TestSSMInAConsoleShellPrintsNoControlPlaneDetails(t *testing.T) {
	rig := newSSHRig(t, false)
	rig.hosts = ssmTestHosts()
	env := []string{"AF_CP_BASE_URL=" + rig.cp.URL, "AF_AWS_PROFILES_TOKEN=bridge-token"}
	if code, out := rig.runChild(t, ssmChildEnv, false, env, "--list"); code != 0 || !strings.Contains(out, "web\t") {
		t.Fatalf("online list: exit %d:\n%s", code, out)
	}
	os.WriteFile(filepath.Join(rig.home, "loggedIn"), nil, 0o600)
	cpURL := rig.cp.URL
	rig.cp.Close()
	host := strings.TrimPrefix(cpURL, "http://")
	for name, tc := range map[string]struct {
		args []string
		code int
		want string
	}{
		"list": {[]string{"--list"}, 0, "using the last copy"},
		// A host is opened only from a list fetched just now, never from the last copy.
		"open": {[]string{"web"}, 1, "not opened from the last copy"},
	} {
		code, out := rig.runChild(t, ssmChildEnv, true, env, tc.args...)
		if code != tc.code || !strings.Contains(out, tc.want) {
			t.Fatalf("%s: exit %d, want %d with %q:\n%s", name, code, tc.code, tc.want, out)
		}
		for _, leak := range []string{host, "127.0.0.1", "connection refused", "dial tcp", "/internal/aws-profiles"} {
			if strings.Contains(out, leak) {
				t.Errorf("%s printed %q:\n%s", name, leak, out)
			}
		}
	}
	if readSSMArgs(t, rig) != "" {
		t.Error("a host was opened from the last copy")
	}
}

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
