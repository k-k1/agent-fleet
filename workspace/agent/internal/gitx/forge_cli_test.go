package gitx

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
)

const fakeCA = "-----BEGIN CERTIFICATE-----\nMIIBfake\n-----END CERTIFICATE-----"

// forgeCLIWorld connects a GitLab at the root of git.example, a GitLab under /forge at
// sub.example:8443 and a Gitea under /tea at tea.example with a pinned CA. It returns a working
// copy whose origin is given.
func forgeCLIWorld(t *testing.T, conns map[string]secrets.GitEntry) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("GLAB_CONFIG_DIR", "")
	t.Setenv("XDG_CONFIG_DIRS", t.TempDir())
	t.Setenv("AF_SECRET_KEY", "")
	t.Cleanup(ForgeKindsChanged)
	if err := secrets.Update(func(s *secrets.Data) error {
		for h, e := range conns {
			s.Git[h] = e
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	ForgeKindsChanged()
}

func threeForges() map[string]secrets.GitEntry {
	return map[string]secrets.GitEntry{
		"git.example":      {Kind: ForgeGitLab, BaseURL: "https://git.example", Token: "fake-gl-root"},
		"sub.example:8443": {Kind: ForgeGitLab, BaseURL: "https://sub.example:8443/forge", Token: "fake-gl-sub"},
		"tea.example":      {Kind: ForgeGitea, BaseURL: "https://tea.example/tea", Token: "fake-gt", CAPEM: fakeCA},
	}
}

func cliRepoAt(t *testing.T, origin string) string {
	t.Helper()
	dir := t.TempDir()
	args := [][]string{{"init", "-q"}}
	if origin != "" {
		args = append(args, []string{"remote", "add", "origin", origin})
	}
	for _, a := range args {
		if out, err := exec.Command("git", append([]string{"-C", dir}, a...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", a, err, out)
		}
	}
	return dir
}

func forgeCred(t *testing.T, dir string, args ...string) map[string]string {
	t.Helper()
	var out bytes.Buffer
	ForgeCredGet(&out, args, dir)
	got := map[string]string{}
	for _, l := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		if k, v, ok := strings.Cut(l, "="); ok {
			got[k] = v
		}
	}
	return got
}

// Each command gets the server its repository is on, and only that one.
func TestForgeCredNamesTheServerOfTheRepository(t *testing.T) {
	forgeCLIWorld(t, threeForges())
	root := cliRepoAt(t, "git@git.example:grp/proj.git")
	sub := cliRepoAt(t, "https://sub.example:8443/forge/grp/sub/proj.git")
	tea := cliRepoAt(t, "https://tea.example/tea/own/demo.git")

	got := forgeCred(t, root, "glab")
	if got["host"] != "git.example" || got["token"] != "fake-gl-root" || got["ca_file"] != "" {
		t.Fatalf("root gitlab: %v", got)
	}
	// glab always runs on a config listing the one host, so its environment token is trusted
	// there alone; a root base needs no API host.
	cfg, err := os.ReadFile(filepath.Join(got["config_dir"], "config.yml"))
	if err != nil || string(cfg) != "hosts:\n  \"git.example\":\n    api_protocol: https\ncheck_update: false\n" {
		t.Fatalf("root glab config %q %v", cfg, err)
	}
	if st, err := os.Stat(filepath.Join(got["config_dir"], "config.yml")); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("glab refuses a config that is not 0600: %v %v", st.Mode(), err)
	}
	got = forgeCred(t, sub, "glab")
	if got["host"] != "sub.example:8443" || got["token"] != "fake-gl-sub" || got["base"] != "https://sub.example:8443/forge" {
		t.Fatalf("sub-path gitlab: %v", got)
	}
	cfg, err = os.ReadFile(filepath.Join(got["config_dir"], "config.yml"))
	if err != nil || !strings.Contains(string(cfg), `api_host: "sub.example:8443/forge"`) || strings.Contains(string(cfg), "fake-gl-sub") {
		t.Fatalf("glab config %q %v: want the API host and no token", cfg, err)
	}
	got = forgeCred(t, tea, "tea")
	if got["host"] != "tea.example" || got["token"] != "fake-gt" || got["base"] != "https://tea.example/tea" || got["config_dir"] != "" {
		t.Fatalf("gitea: %v", got)
	}
	bundle, err := os.ReadFile(got["ca_file"])
	if err != nil || !strings.HasSuffix(string(bundle), fakeCA+"\n") {
		t.Fatalf("CA bundle %q %v", bundle, err)
	}
	// The other CLI's kind is no answer, and neither is a host a repository URL names.
	for name, c := range map[string]struct {
		dir  string
		args []string
	}{
		"tea in a gitlab repo":         {root, []string{"tea"}},
		"glab in a gitea repo":         {tea, []string{"glab"}},
		"glab -R URL on another host":  {root, []string{"glab", "--repo", "https://elsewhere.example/o/r"}},
		"glab -R SSH on another host":  {root, []string{"glab", "--repo", "git@elsewhere.example:o/r.git"}},
		"glab -R SSH on a gitea":       {root, []string{"glab", "--repo", "git@tea.example:own/demo.git"}},
		"glab -R outside the sub-path": {root, []string{"glab", "--repo", "https://sub.example:8443/grp/proj"}},
		"glab -R on a gitea":           {root, []string{"glab", "--repo", "tea.example/tea/own/demo"}},
		"unknown CLI":                  {root, []string{"gh"}},
	} {
		if got := forgeCred(t, c.dir, c.args...); len(got) != 0 {
			t.Errorf("%s: %v, want nothing", name, got)
		}
	}
	// A repository flag with a connected host wins over the working copy's origin. glab keeps
	// a host-qualified name's whole path as the project, so only the host is matched there.
	for _, r := range []string{"sub.example:8443/grp/proj", "SUB.example:8443/forge/grp/proj", "https://sub.example:8443/forge/grp/proj/-/merge_requests"} {
		if got := forgeCred(t, root, "glab", "--repo", r); got["host"] != "sub.example:8443" {
			t.Errorf("glab -R %s: %v", r, got)
		}
	}
	// From three segments on glab reads gitlab.com as a host whatever its config says: not
	// connected, no token. Two segments are OWNER/NAME on the default host.
	if got := forgeCred(t, root, "glab", "--repo", "gitlab.com/o/r"); len(got) != 0 {
		t.Fatalf("glab -R gitlab.com/o/r: %v, want nothing", got)
	}
	for _, r := range []string{"gitlab.com/project", "sub.example:8443/proj"} {
		if got := forgeCred(t, root, "glab", "--repo", r); got["host"] != "git.example" {
			t.Errorf("glab -R %s is OWNER/NAME on the origin's server: %v", r, got)
		}
	}
	// Any other first segment glab's config does not list is a group on the default host.
	for _, r := range []string{"my.group/sub/proj", "other.example:22/grp/proj", "grp/proj"} {
		if got := forgeCred(t, root, "glab", "--repo", r); got["host"] != "git.example" {
			t.Errorf("glab -R %s: %v, want the origin's server", r, got)
		}
	}
	// tea's --remote names a remote of the working copy, and --repo a local path.
	git(t, root, "remote", "add", "up", "https://tea.example/tea/own/demo.git")
	if got := forgeCred(t, root, "tea", "--remote", "up"); got["host"] != "tea.example" {
		t.Errorf("tea --remote: %v", got)
	}
	if got := forgeCred(t, root, "tea", "--remote", "missing"); len(got) != 0 {
		t.Errorf("tea --remote missing: %v", got)
	}
	if got := forgeCred(t, root, "tea", "--repo", tea); got["host"] != "tea.example" {
		t.Errorf("tea --repo path: %v", got)
	}
	// --remote is a remote of the --repo directory, not of the working directory.
	git(t, tea, "remote", "add", "gl", "https://git.example/grp/proj.git")
	if got := forgeCred(t, root, "tea", "--repo", tea, "--remote", "gl"); len(got) != 0 {
		t.Errorf("tea --repo dir --remote gl: %v, want nothing (a GitLab remote)", got)
	}
	if got := forgeCred(t, root, "tea", "--repo", tea, "--remote", "origin"); got["host"] != "tea.example" {
		t.Errorf("tea --repo dir --remote origin: %v", got)
	}
}

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
}

// tea is given the remote tea itself would pick; glab works with the remotes on GITLAB_HOST
// only, so its origin decides first.
func TestForgeCredReadsTheOtherRemotes(t *testing.T) {
	conns := threeForges()
	conns["tea2.example"] = secrets.GitEntry{Kind: ForgeGitea, BaseURL: "https://tea2.example", Token: "fake-gt2"}
	forgeCLIWorld(t, conns)
	r := cliRepoAt(t, "https://github.com/o/r.git")
	git(t, r, "remote", "add", "upstream", "https://tea2.example/own/demo.git")
	if got := forgeCred(t, r, "tea"); got["host"] != "tea2.example" {
		t.Fatalf("upstream on one gitea: %v", got)
	}
	both := cliRepoAt(t, "https://tea.example/tea/own/demo.git")
	git(t, both, "remote", "add", "upstream", "https://tea2.example/own/demo.git")
	if got := forgeCred(t, both, "tea"); got["host"] != "tea2.example" {
		t.Fatalf("tea takes upstream before origin: %v", got)
	}
	// The remote main tracks comes first, connected or not: one on an unconnected server while
	// another remote is on a connected Gitea leaves tea without a target.
	git(t, both, "config", "branch.main.remote", "origin")
	if got := forgeCred(t, both, "tea"); got["host"] != "tea.example" {
		t.Fatalf("main tracks origin: %v", got)
	}
	git(t, both, "remote", "add", "fork", "https://unconnected.example/own/demo.git")
	git(t, both, "config", "branch.main.remote", "fork")
	if got := forgeCred(t, both, "tea"); len(got) != 0 {
		t.Fatalf("main tracks an unconnected server: %v, want nothing", got)
	}
	// The first of main, master and trunk with a section decides, even without a remote.
	git(t, both, "config", "--unset", "branch.main.remote")
	git(t, both, "config", "branch.main.merge", "refs/heads/main")
	git(t, both, "config", "branch.master.remote", "fork")
	if got := forgeCred(t, both, "tea"); got["host"] != "tea2.example" {
		t.Fatalf("main has a section, master is not read: %v", got)
	}
	// Without upstream or origin tea takes any remote: all of them must be on one server.
	anyRemote := cliRepoAt(t, "https://tea.example/tea/own/demo.git")
	git(t, anyRemote, "remote", "rename", "origin", "a")
	git(t, anyRemote, "remote", "add", "b", "https://unconnected.example/own/demo.git")
	if got := forgeCred(t, anyRemote, "tea"); len(got) != 0 {
		t.Fatalf("tea with an arbitrary remote: %v, want nothing", got)
	}
	git(t, anyRemote, "remote", "set-url", "b", "https://tea.example/tea/own/other.git")
	if got := forgeCred(t, anyRemote, "tea"); got["host"] != "tea.example" {
		t.Fatalf("every remote on one gitea: %v", got)
	}
	// tea's preferences name a remote for every command, as --remote does.
	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)
	pref := filepath.Join(xdg, "tea", "config.yml")
	if err := os.MkdirAll(filepath.Dir(pref), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pref, []byte("preferences:\n  flag_defaults:\n    remote: fork\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := forgeCred(t, both, "tea"); len(got) != 0 {
		t.Fatalf("preferred remote on an unconnected server: %v, want nothing", got)
	}
	if err := os.WriteFile(pref, []byte("preferences:\n  flag_defaults:\n    remote: origin\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := forgeCred(t, both, "tea"); got["host"] != "tea.example" {
		t.Fatalf("preferred remote origin: %v", got)
	}
	// The legacy tea.yml is read only while config.yml does not exist.
	legacy := filepath.Join(os.Getenv("HOME"), ".tea", "tea.yml")
	if err := os.MkdirAll(filepath.Dir(legacy), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacy, []byte("preferences:\n  flag_defaults:\n    remote: fork\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := forgeCred(t, both, "tea"); got["host"] != "tea.example" {
		t.Fatalf("legacy file read next to config.yml: %v", got)
	}
	if err := os.Remove(pref); err != nil {
		t.Fatal(err)
	}
	if got := forgeCred(t, both, "tea"); len(got) != 0 {
		t.Fatalf("legacy preferred remote on an unconnected server: %v, want nothing", got)
	}
	if err := os.Remove(legacy); err != nil {
		t.Fatal(err)
	}
	if got := forgeCred(t, both, "tea", "--remote", "upstream"); got["host"] != "tea2.example" {
		t.Fatalf("tea --remote upstream: %v", got)
	}
	// A remote on a connected forge of the other kind is not "no remote on a forge".
	g := cliRepoAt(t, "https://github.com/o/r.git")
	git(t, g, "remote", "add", "upstream", "https://git.example/grp/proj.git")
	if got := forgeCred(t, g, "tea"); len(got) != 0 {
		t.Fatalf("tea with a GitLab upstream: %v, want nothing", got)
	}
	gl := cliRepoAt(t, "https://git.example/grp/proj.git")
	git(t, gl, "remote", "add", "upstream", "https://sub.example:8443/forge/grp/proj.git")
	if got := forgeCred(t, gl, "glab"); got["host"] != "git.example" {
		t.Fatalf("glab with origin and upstream on two gitlabs: %v, want the origin's", got)
	}
	// The fetch URL is the one the CLIs read, not a push URL elsewhere.
	pushElsewhere := cliRepoAt(t, "https://tea2.example/own/demo.git")
	git(t, pushElsewhere, "config", "remote.origin.pushurl", "https://tea.example/tea/own/demo.git")
	if got := forgeCred(t, pushElsewhere, "tea"); got["host"] != "tea2.example" {
		t.Fatalf("origin with a push URL on another gitea: %v", got)
	}
	// glab reads remotes as git resolves them, url.<base>.insteadOf included; tea reads the raw
	// URL and matches its logins against that.
	moved := cliRepoAt(t, "https://tea.example/tea/own/demo.git")
	git(t, moved, "config", "url.https://tea2.example/.insteadOf", "https://tea.example/tea/")
	if got := forgeCred(t, moved, "tea"); got["host"] != "tea.example" {
		t.Fatalf("tea reads the raw URL, not the insteadOf one: %v", got)
	}
	short := cliRepoAt(t, "tt:own/demo.git")
	git(t, short, "config", "url.https://tea2.example/.insteadOf", "tt:")
	if got := forgeCred(t, short, "tea"); len(got) != 0 {
		t.Fatalf("tea on a raw URL no login matches: %v, want nothing", got)
	}
	glShort := cliRepoAt(t, "gl:grp/proj.git")
	git(t, glShort, "config", "url.https://git.example/.insteadOf", "gl:")
	if got := forgeCred(t, glShort, "glab"); got["host"] != "git.example" {
		t.Fatalf("glab on an insteadOf origin: %v", got)
	}
	// A remote whose URLs are on two connected servers leaves tea's choice open.
	twoURLs := cliRepoAt(t, "https://tea.example/tea/own/demo.git")
	git(t, twoURLs, "config", "--add", "remote.origin.url", "https://tea2.example/own/demo.git")
	if got := forgeCred(t, twoURLs, "tea"); len(got) != 0 {
		t.Fatalf("tea remote with URLs on two giteas: %v, want nothing", got)
	}
	// tea tests an https URL by a plain prefix of its login's URL, so /tea-old passes for a
	// connection at /tea and tea would use that project on the connection.
	oldFirst := cliRepoAt(t, "https://tea.example/tea-old/org/demo.git")
	git(t, oldFirst, "config", "--add", "remote.origin.url", "https://tea.example/tea/org/current.git")
	if got := forgeCred(t, oldFirst, "tea"); len(got) != 0 {
		t.Fatalf("a URL under a look-alike sub-path first: %v, want nothing", got)
	}
	// Alone, such a URL is not "no remote on a connected forge": no fallback either.
	forgeCLIWorld(t, threeForges())
	oldOnly := cliRepoAt(t, "https://tea.example/tea-old/org/demo.git")
	if got := forgeCred(t, oldOnly, "tea"); len(got) != 0 {
		t.Fatalf("a lone look-alike sub-path: %v, want nothing", got)
	}
	// tea picks an unconnected origin while another remote's URLs are left open by a look-alike
	// sub-path: that remote may be the connection's, so no fallback.
	elsewhere := cliRepoAt(t, "https://unconnected.example/own/demo.git")
	git(t, elsewhere, "remote", "add", "upstream", "https://tea.example/tea-old/org/demo.git")
	git(t, elsewhere, "config", "--add", "remote.upstream.url", "https://tea.example/tea/org/current.git")
	git(t, elsewhere, "config", "branch.main.remote", "origin")
	if got := forgeCred(t, elsewhere, "tea"); len(got) != 0 {
		t.Fatalf("unconnected origin, look-alike URLs on upstream: %v, want nothing", got)
	}
	// A URL on a server that is not connected next to one on the connection: not certain either.
	mixed := cliRepoAt(t, "https://tea.example/tea/own/demo.git")
	git(t, mixed, "config", "--add", "remote.origin.url", "https://unconnected.example/own/demo.git")
	if got := forgeCred(t, mixed, "tea"); len(got) != 0 {
		t.Fatalf("a remote with an unconnected URL too: %v, want nothing", got)
	}
	forgeCLIWorld(t, conns)
	// tea finds main, master or trunk by their remote and merge keys only, and the last of a
	// repeated key wins.
	keys := cliRepoAt(t, "https://tea.example/tea/own/demo.git")
	git(t, keys, "remote", "add", "upstream", "https://tea2.example/own/demo.git")
	git(t, keys, "remote", "add", "third", "https://tea.example/tea/own/third.git")
	git(t, keys, "config", "branch.main.rebase", "true")
	git(t, keys, "config", "branch.master.remote", "origin")
	if got := forgeCred(t, keys, "tea"); got["host"] != "tea.example" {
		t.Fatalf("main with only rebase: master decides: %v", got)
	}
	git(t, keys, "config", "--add", "branch.master.remote", "upstream")
	if got := forgeCred(t, keys, "tea"); got["host"] != "tea2.example" {
		t.Fatalf("the last of a repeated remote key: %v", got)
	}
}

// Outside a forge repository the one server of the kind is the answer; with two, none is.
func TestForgeCredFallsBackToTheOnlyServerOfItsKind(t *testing.T) {
	forgeCLIWorld(t, threeForges())
	plain := cliRepoAt(t, "https://github.com/o/r.git")
	if got := forgeCred(t, plain, "tea"); got["host"] != "tea.example" {
		t.Fatalf("one gitea: %v", got)
	}
	if got := forgeCred(t, plain, "glab"); len(got) != 0 {
		t.Fatalf("two gitlabs: %v, want nothing", got)
	}
	// A remote the command names on another host is not "no repository": the only Gitea's
	// token must not follow it.
	tea := cliRepoAt(t, "https://tea.example/tea/own/demo.git")
	git(t, tea, "remote", "add", "gh", "https://github.com/o/r.git")
	if got := forgeCred(t, tea, "tea", "--remote", "gh"); len(got) != 0 {
		t.Fatalf("tea --remote on another host: %v, want nothing", got)
	}
	if got := forgeCred(t, t.TempDir(), "tea"); got["host"] != "tea.example" {
		t.Fatalf("no repository: %v", got)
	}
	// tea takes upstream, on a server that is not connected, while origin is on the one Gitea:
	// the repository it works on is not the connection's, so no fallback either.
	fork := cliRepoAt(t, "https://tea.example/tea/own/demo.git")
	git(t, fork, "remote", "add", "upstream", "https://unconnected.example/own/demo.git")
	if got := forgeCred(t, fork, "tea"); len(got) != 0 {
		t.Fatalf("tea on an unconnected upstream: %v, want nothing", got)
	}
}

// A login the member made with the CLI itself, for any server, is their setup: nothing is
// injected next to it. A config that cannot be read as YAML counts as one.
func TestForgeCredLeavesTheMembersOwnLoginAlone(t *testing.T) {
	forgeCLIWorld(t, threeForges())
	root := cliRepoAt(t, "https://git.example/grp/proj.git")
	tea := cliRepoAt(t, "https://tea.example/tea/own/demo.git")
	home := os.Getenv("HOME")
	write := func(p, s string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	defaults, err := os.ReadFile(filepath.Join("testdata", "glab-default-config.yml"))
	if err != nil {
		t.Fatal(err)
	}
	legacy := filepath.Join(home, ".config", "glab-cli", "config.yml")
	xdg := filepath.Join(t.TempDir(), "xdg")
	t.Setenv("XDG_CONFIG_HOME", xdg)
	glabFiles := []string{legacy, filepath.Join(xdg, "glab-cli", "config.yml"), filepath.Join(os.Getenv("XDG_CONFIG_DIRS"), "glab-cli", "config.yml")}
	noLogin := []string{
		string(defaults), // what glab writes on its first run, empty token keys and all
		"hosts:\n  gitlab.com:\n    token: # none yet\n    job_token: null\n    oauth2_refresh_token: ~\n    use_keyring: false\n",
		"hosts: {gitlab.com: {token: \"\", api_protocol: https}}\n",
	}
	login := []string{
		"hosts:\n    gitlab.com:\n        token: glpat-other\n",
		"hosts:\n  \"gitlab.example\":\n    \"token\": \"glpat-q\"  # mine\n",
		"hosts:\n  ci.example:\n    job_token: x\n",
		"hosts:\n  gitlab.com:\n    use_keyring: true\n",
		"hosts: {gitlab.com: {token: glpat-flow}}\n",
		"hosts:\n  gitlab.com:\n    token:\n      valueFromCommand: token-helper\n",
		"hosts:\n  gitlab.com:\n    custom_headers:\n      - name: Authorization\n        valueFromCommand: token-helper\n",
		"hosts:\n  gitlab.com:\n    custom_headers:\n      - name: Authorization\n        valueFromEnv: MY_GL_AUTH\n",
		"hosts:\n  gitlab.com:\n    custom_headers:\n      - name: X-Proxy-Auth\n        value: static\n",
		"hosts:\n  gitlab.com:\n    future_credential:\n      valueFromEnv: MY_GL_AUTH\n",
		"hosts: [unclosed\n",
	}
	for _, f := range glabFiles {
		for _, c := range noLogin {
			write(f, c)
			if got := forgeCred(t, root, "glab"); got["host"] != "git.example" {
				t.Errorf("%s with %.60q: %v, want injection", f, c, got)
			}
		}
		for _, c := range login {
			write(f, c)
			if got := forgeCred(t, root, "glab"); len(got) != 0 {
				t.Errorf("%s with %q: %v, want nothing", f, c, got)
			}
		}
		write(f, "")
	}
	teaFiles := []string{filepath.Join(xdg, "tea", "config.yml"), filepath.Join(home, ".tea", "tea.yml")}
	for _, f := range teaFiles {
		for _, c := range []string{"logins: []\npreferences:\n  editor: false\n", "# url: https://old.example\nlogins: []\n", ""} {
			write(f, c)
			if got := forgeCred(t, tea, "tea"); got["host"] != "tea.example" {
				t.Errorf("%s with %q: %v, want injection", f, c, got)
			}
		}
		for _, c := range []string{
			"logins:\n  - name: other\n    url: https://other.example\n",
			"logins:\n  - {\"name\": \"mine\", \"url\": \"https://tea.example/tea\", \"token\": \"x\"}\n",
			"logins: [unclosed\n",
		} {
			write(f, c)
			if got := forgeCred(t, tea, "tea"); len(got) != 0 {
				t.Errorf("%s with %q: %v, want nothing", f, c, got)
			}
		}
		write(f, "")
	}
}

// glab's config is put back whenever glab has changed it, is kept apart per base URL, and is
// refused for a base path glab would read as something else.
func TestGlabConfigDirIsPutBack(t *testing.T) {
	forgeCLIWorld(t, nil)
	dir, err := glabConfigDir("sub.example:8443", "https://sub.example:8443/forge")
	if err != nil || dir == "" {
		t.Fatal(dir, err)
	}
	p := filepath.Join(dir, "config.yml")
	want, _ := os.ReadFile(p)
	if err := os.WriteFile(p, []byte("hosts:\n    other.example:\n        api_protocol: https\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := glabConfigDir("sub.example:8443", "https://sub.example:8443/forge"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(p); string(b) != string(want) {
		t.Fatalf("a host glab added survived: %q", b)
	}
	sum := sha256.Sum256([]byte("https://sub.example:8443/forge"))
	if !strings.HasSuffix(dir, "-"+hex.EncodeToString(sum[:])) {
		t.Fatalf("directory %q is not keyed by the whole digest of its base", dir)
	}
	other, err := glabConfigDir("sub.example:8443", "https://sub.example:8443/new-forge")
	if err != nil || other == dir {
		t.Fatalf("another base shares the directory: %q %v", other, err)
	}
	if b, _ := os.ReadFile(filepath.Join(other, "config.yml")); !strings.Contains(string(b), `api_host: "sub.example:8443/new-forge"`) {
		t.Fatalf("new base: %q", b)
	}
	for _, base := range []string{"https://sub.example:8443/forge%3Fv", "https://sub.example:8443/a%20b", "https://sub.example:8443/f%23x", "https://sub.example:8443/forge?x=1", "https://sub.example:8443/a/../b"} {
		if d, err := glabConfigDir("sub.example:8443", base); err == nil {
			t.Errorf("%s: %q, want refused", base, d)
		}
	}
	// An IPv6 literal is one quoted key and one directory.
	dir, err = glabConfigDir("[::1]:8443", "https://[::1]:8443")
	if err != nil || strings.ContainsAny(filepath.Base(dir), "[]/") {
		t.Fatalf("ipv6 dir %q %v", dir, err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "config.yml")); !strings.Contains(string(b), `"[::1]:8443":`) {
		t.Fatalf("ipv6 key not quoted: %q", b)
	}
}
