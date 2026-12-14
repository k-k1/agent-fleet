package gitx

import (
	"bytes"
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
	// A repository flag with a connected host wins over the working copy's origin.
	for _, r := range []string{"sub.example:8443/forge/grp/proj", "https://sub.example:8443/forge/grp/proj/-/merge_requests"} {
		if got := forgeCred(t, root, "glab", "--repo", r); got["host"] != "sub.example:8443" {
			t.Errorf("glab -R %s: %v", r, got)
		}
	}
	// A first segment glab's config does not list is a group on the default host: the target.
	for _, r := range []string{"gitlab.com/o/r", "my.group/sub/proj", "grp/proj"} {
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

// Without an origin on a connected forge, the other remotes decide before any fallback.
func TestForgeCredReadsTheOtherRemotes(t *testing.T) {
	conns := threeForges()
	conns["tea2.example"] = secrets.GitEntry{Kind: ForgeGitea, BaseURL: "https://tea2.example", Token: "fake-gt2"}
	forgeCLIWorld(t, conns)
	r := cliRepoAt(t, "https://github.com/o/r.git")
	git(t, r, "remote", "add", "upstream", "https://tea2.example/own/demo.git")
	if got := forgeCred(t, r, "tea"); got["host"] != "tea2.example" {
		t.Fatalf("upstream on one gitea: %v", got)
	}
	git(t, r, "remote", "add", "mirror", "https://tea.example/tea/own/demo.git")
	if got := forgeCred(t, r, "tea"); len(got) != 0 {
		t.Fatalf("remotes on two giteas: %v, want nothing", got)
	}
	// A remote on a connected forge of the other kind is not "no remote on a forge".
	g := cliRepoAt(t, "https://github.com/o/r.git")
	git(t, g, "remote", "add", "upstream", "https://git.example/grp/proj.git")
	if got := forgeCred(t, g, "tea"); len(got) != 0 {
		t.Fatalf("tea with a GitLab upstream: %v, want nothing", got)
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
}

// A login the member made with the CLI itself, for any server, is their setup: nothing is
// injected next to it.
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
	legacy := filepath.Join(home, ".config", "glab-cli", "config.yml")
	xdg := filepath.Join(t.TempDir(), "xdg")
	t.Setenv("XDG_CONFIG_HOME", xdg)
	glabFiles := []string{legacy, filepath.Join(xdg, "glab-cli", "config.yml"), filepath.Join(os.Getenv("XDG_CONFIG_DIRS"), "glab-cli", "config.yml")}
	// glab writes its defaults on the first run (four-space indents): no login in them.
	noLogin := []string{
		"git_protocol: ssh\nhosts:\n    gitlab.com:\n        api_protocol: https\n        token: \n        use_keyring: false\n",
		"hosts:\n  gitlab.com:\n    token: # none yet\n    job_token: null\n    oauth2_refresh_token: ~\n",
	}
	login := []string{
		"hosts:\n    gitlab.com:\n        token: glpat-other\n",
		"hosts:\n  \"gitlab.example\":\n    token: \"glpat-q\"  # mine\n",
		"hosts:\n  ci.example:\n    job_token: x\n",
		"hosts:\n  gitlab.com:\n    use_keyring: true\n",
		"hosts: {gitlab.com: {api_protocol: https, token: glpat-flow}}\n",
	}
	for _, f := range glabFiles {
		for _, c := range noLogin {
			write(f, c)
			if got := forgeCred(t, root, "glab"); got["host"] != "git.example" {
				t.Errorf("%s with %q: %v, want injection", f, c, got)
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
		write(f, "logins: []\npreferences:\n  editor: false\n")
		if got := forgeCred(t, tea, "tea"); got["host"] != "tea.example" {
			t.Errorf("%s without logins: %v", f, got)
		}
		for _, c := range []string{
			"logins:\n  - name: other\n    url: https://other.example\n",
			"logins:\n  - {name: mine, url: \"https://tea.example/tea\", token: x}\n",
		} {
			write(f, c)
			if got := forgeCred(t, tea, "tea"); len(got) != 0 {
				t.Errorf("%s with %q: %v, want nothing", f, c, got)
			}
		}
		write(f, "")
	}
}

// glab's config is put back whenever glab has changed it, and follows the base.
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
	if _, err := glabConfigDir("sub.example:8443", "https://sub.example:8443/a%20b"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(p); !strings.Contains(string(b), `api_host: "sub.example:8443/a b"`) {
		t.Fatalf("moved base not written decoded: %q", b)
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
