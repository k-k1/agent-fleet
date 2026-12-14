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

	if got := forgeCred(t, root, "glab"); got["host"] != "git.example" || got["token"] != "fake-gl-root" || got["config_dir"] != "" || got["ca_file"] != "" {
		t.Fatalf("root gitlab: %v", got)
	}
	got := forgeCred(t, sub, "glab")
	if got["host"] != "sub.example:8443" || got["token"] != "fake-gl-sub" || got["base"] != "https://sub.example:8443/forge" || got["config_dir"] == "" {
		t.Fatalf("sub-path gitlab: %v", got)
	}
	cfg, err := os.ReadFile(filepath.Join(got["config_dir"], "config.yml"))
	if err != nil || !strings.Contains(string(cfg), "api_host: sub.example:8443/forge") || strings.Contains(string(cfg), "fake-gl-sub") {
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
	// The other CLI's kind is no answer, and neither is a host the repository flag names.
	for name, c := range map[string]struct {
		dir  string
		args []string
	}{
		"tea in a gitlab repo":         {root, []string{"tea"}},
		"glab in a gitea repo":         {tea, []string{"glab"}},
		"glab -R on another host":      {root, []string{"glab", "--repo", "gitlab.com/o/r"}},
		"glab -R URL on another host":  {root, []string{"glab", "--repo", "https://elsewhere.example/o/r"}},
		"glab -R outside the sub-path": {root, []string{"glab", "--repo", "https://sub.example:8443/grp/proj"}},
		"unknown CLI":                  {root, []string{"gh"}},
	} {
		if got := forgeCred(t, c.dir, c.args...); len(got) != 0 {
			t.Errorf("%s: %v, want nothing", name, got)
		}
	}
	// A repository flag with a host wins over the working copy's origin.
	if got := forgeCred(t, tea, "glab", "--repo", "sub.example:8443/forge/grp/proj"); got["host"] != "sub.example:8443" {
		t.Errorf("glab -R host/path: %v", got)
	}
	if got := forgeCred(t, tea, "glab", "--repo", "https://git.example/grp/proj/-/merge_requests"); got["host"] != "git.example" {
		t.Errorf("glab -R URL: %v", got)
	}
	// tea's --remote names a remote of the working copy, and --repo a local path.
	if out, err := exec.Command("git", "-C", root, "remote", "add", "up", "https://tea.example/tea/own/demo.git").CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if got := forgeCred(t, root, "tea", "--remote", "up"); got["host"] != "tea.example" {
		t.Errorf("tea --remote: %v", got)
	}
	if got := forgeCred(t, root, "tea", "--remote", "missing"); len(got) != 0 {
		t.Errorf("tea --remote missing: %v", got)
	}
	if got := forgeCred(t, root, "tea", "--repo", tea); got["host"] != "tea.example" {
		t.Errorf("tea --repo path: %v", got)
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
	if out, err := exec.Command("git", "-C", tea, "remote", "add", "gh", "https://github.com/o/r.git").CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if got := forgeCred(t, tea, "tea", "--remote", "gh"); len(got) != 0 {
		t.Fatalf("tea --remote on another host: %v, want nothing", got)
	}
	if got := forgeCred(t, t.TempDir(), "tea"); got["host"] != "tea.example" {
		t.Fatalf("no repository: %v", got)
	}
}

// A login the member made with the CLI itself is theirs: nothing is injected over it.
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
	glabCfg := filepath.Join(home, ".config", "glab-cli", "config.yml")
	// glab writes its defaults on the first run: a config without a login is not one.
	write(glabCfg, "git_protocol: ssh\nhosts:\n  gitlab.com:\n    api_protocol: https\n    token: \n  git.example:\n    api_protocol: https\n")
	if got := forgeCred(t, root, "glab"); got["host"] != "git.example" {
		t.Fatalf("glab defaults only: %v", got)
	}
	write(glabCfg, "git_protocol: ssh\nhosts:\n  gitlab.com:\n    token: glpat-other\n  git.example:\n    api_protocol: https\n    token: glpat-mine\n")
	if got := forgeCred(t, root, "glab"); len(got) != 0 {
		t.Fatalf("glab login of the member's own: %v", got)
	}
	write(filepath.Join(home, ".config", "tea", "config.yml"), "logins:\n  - name: other\n    url: https://other.example\n")
	if got := forgeCred(t, tea, "tea"); got["host"] != "tea.example" {
		t.Fatalf("tea login for another host: %v", got)
	}
	write(filepath.Join(home, ".config", "tea", "config.yml"), "logins:\n  - name: mine\n    url: https://tea.example/tea\n    token: x\n")
	if got := forgeCred(t, tea, "tea"); len(got) != 0 {
		t.Fatalf("tea login of the member's own: %v", got)
	}
}

// A sub-path glab config survives what glab adds to it, and is rewritten when the base moves.
func TestGlabSubPathConfigKeepsItsHostEntry(t *testing.T) {
	forgeCLIWorld(t, nil)
	dir, err := glabSubPathConfig("sub.example:8443", "https://sub.example:8443/forge")
	if err != nil || dir == "" {
		t.Fatal(dir, err)
	}
	p := filepath.Join(dir, "config.yml")
	b, _ := os.ReadFile(p)
	grown := string(b) + "check_update: false\n"
	if err := os.WriteFile(p, []byte(grown), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := glabSubPathConfig("sub.example:8443", "https://sub.example:8443/forge"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(p); string(b) != grown {
		t.Fatalf("glab's own keys were dropped: %q", b)
	}
	if _, err := glabSubPathConfig("sub.example:8443", "https://sub.example:8443/other"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(p); !strings.Contains(string(b), "api_host: sub.example:8443/other") {
		t.Fatalf("moved base not written: %q", b)
	}
	if dir, err := glabSubPathConfig("git.example", "https://git.example"); dir != "" || err != nil {
		t.Fatalf("root base: %q %v", dir, err)
	}
}
