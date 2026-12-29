package runtime

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// keptSignIns is every file of a sign-in a Clean home must leave, written out rather than
// read from the keep list: a path dropped there has to fail here.
var keptSignIns = []string{
	".aws/sso/cache/0a1b.json",
	".aws/sso/cache/botocore-client-id-us-east-1.json",
	".gemini/antigravity-cli/antigravity-oauth-token",
	".gemini/antigravity-cli/antigravity-oauth-token-unified",
	".gemini/antigravity-cli/antigravity-oauth-token-unified-session",
	".gemini/antigravity-cli/cache/onboarding.json",
	".gemini/antigravity-cli/jetski_state.pbtxt",
	".grok/auth.json",
	".local/share/kiro-cli/data.sqlite3",
	".local/share/kiro-cli/data.sqlite3-journal",
	".local/share/kiro-cli/data.sqlite3-shm",
	".local/share/kiro-cli/data.sqlite3-wal",
	".local/share/opencode/opencode.db",
	".local/share/opencode/opencode.db-journal",
	".local/share/opencode/opencode.db-shm",
	".local/share/opencode/opencode.db-wal",
	".local/state/agent-fleet/gcloud/configurations/config_af-prod",
	".local/state/agent-fleet/gcloud/credentials.db",
	".local/state/agent-fleet/keep-home.json",
}

// besideSignIns sit next to the files above, at every level, and go.
var besideSignIns = []string{
	".aws/af-sessions/s1.config",
	".aws/cli/cache/role.json",
	".aws/config",
	".aws/sso/other",
	".gemini/antigravity-cli/brain/c1/transcript.jsonl",
	".gemini/antigravity-cli/cache/projects.json",
	".gemini/antigravity-cli/conversations/c1.db",
	".gemini/antigravity-cli/settings.json",
	".gemini/config/mcp_config.json",
	".grok/sessions/s1/chat.jsonl",
	".local/bin/claude",
	".local/share/agent-fleet/pg/data",
	".local/share/kiro-cli/bun",
	".local/share/opencode/log/x.log",
	".local/state/agent-fleet/sessions/s1.json",
	".local/state/other/x",
	"repos/.grok/auth.json",
	"spaces/a/.aws/sso/cache/x.json",
}

// homeCleaners are the four ways a Clean home reaches a home, each given a home directory
// it is to clean.
func homeCleaners(t *testing.T) map[string]func(t *testing.T, home string) error {
	t.Helper()
	sh := func(script string) error { return exec.Command("/bin/sh", "-c", script).Run() }
	return map[string]func(t *testing.T, home string) error{
		"local": func(_ *testing.T, home string) error { return cleanHomeDir(context.Background(), home) },
		"efs task": func(t *testing.T, home string) error {
			root := t.TempDir()
			prev := isEFSMount
			isEFSMount = func(string) (bool, error) { return true, nil }
			defer func() { isEFSMount = prev }()
			if err := os.Mkdir(filepath.Join(root, "home"), 0o755); err != nil {
				return err
			}
			at := filepath.Join(root, "home", "M-1")
			if err := os.Rename(home, at); err != nil {
				return err
			}
			err := RunEFSHomeOp(context.Background(), root, "clean", "M-1")
			return errors.Join(err, os.Rename(at, home))
		},
		"slot":       func(_ *testing.T, home string) error { return sh(homeCleanShell(home)) },
		"kubernetes": func(_ *testing.T, home string) error { return sh("set -eu\n" + homeCleanCommand(home)) },
	}
}

// homeFiles lists every entry under home that is not a directory.
func homeFiles(t *testing.T, home string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(home, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(home, p)
		out = append(out, rel)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(out)
	return out
}

// Clean home keeps the files of the sign-ins and nothing that sits beside them, on every
// adapter that empties a home in place.
func TestCleanHomeKeepsTheSignInFilesOnly(t *testing.T) {
	for name, clean := range homeCleaners(t) {
		t.Run(name, func(t *testing.T) {
			home := filepath.Join(t.TempDir(), "it's home")
			for _, f := range slices.Concat(keptSignIns, besideSignIns, []string{".config/agent-fleet/secrets.enc", ".gitconfig"}) {
				mustWrite(t, filepath.Join(home, f))
			}
			want := slices.Concat(keptSignIns, []string{".config/agent-fleet/secrets.enc", ".gitconfig"})
			slices.Sort(want)
			// The second pass is a retry after a start that failed.
			for range 2 {
				if err := clean(t, home); err != nil {
					t.Fatal(err)
				}
				if got := homeFiles(t, home); !slices.Equal(got, want) {
					t.Fatalf("after Clean home:\n got %v\nwant %v", got, want)
				}
			}
			for _, d := range []string{".aws/cli", ".gemini/config", ".local/bin", ".local/state/other"} {
				if _, err := os.Lstat(filepath.Join(home, d)); !os.IsNotExist(err) {
					t.Errorf("Clean home left ~/%s (%v)", d, err)
				}
			}
		})
	}
}

// With nobody signed in, no empty directory is left where a sign-in would be.
func TestCleanHomeLeavesNoEmptyTreeWithoutSignIns(t *testing.T) {
	for name, clean := range homeCleaners(t) {
		t.Run(name, func(t *testing.T) {
			home := filepath.Join(t.TempDir(), "home")
			for _, f := range append([]string{".gitconfig"}, besideSignIns...) {
				mustWrite(t, filepath.Join(home, f))
			}
			if err := clean(t, home); err != nil {
				t.Fatal(err)
			}
			if got := entries(t, home); !slices.Equal(got, []string{".gitconfig"}) {
				t.Errorf("after Clean home = %v, want ~/.gitconfig alone", got)
			}
		})
	}
}

// A link or a file where a directory of the keep list would be is removed like any other
// entry, and what a link points at is not touched.
func TestCleanHomeDoesNotFollowALinkOnTheWayToASignIn(t *testing.T) {
	for name, clean := range homeCleaners(t) {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			home, outside := filepath.Join(dir, "home"), filepath.Join(dir, "outside")
			mustWrite(t, filepath.Join(outside, "share", "opencode", "opencode.db"))
			mustWrite(t, filepath.Join(outside, "work.txt"))
			mustWrite(t, filepath.Join(home, ".aws", "config"))
			mustWrite(t, filepath.Join(home, ".grok"))
			for link, target := range map[string]string{".local": outside, ".aws/sso": outside} {
				if err := os.Symlink(target, filepath.Join(home, link)); err != nil {
					t.Fatal(err)
				}
			}
			if err := clean(t, home); err != nil {
				t.Fatal(err)
			}
			if got := entries(t, home); len(got) != 0 {
				t.Errorf("after Clean home = %v, want nothing", got)
			}
			if got := homeFiles(t, outside); !slices.Equal(got, []string{"share/opencode/opencode.db", "work.txt"}) {
				t.Errorf("Clean home reached through a link: %v", got)
			}
		})
	}
}

// A sign-in file that is itself a link is kept by name, and what it points at is not touched.
func TestCleanHomeKeepsASignInThatIsALink(t *testing.T) {
	for name, clean := range homeCleaners(t) {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			home, outside := filepath.Join(dir, "home"), filepath.Join(dir, "outside")
			mustWrite(t, filepath.Join(outside, "auth.json"))
			mustWrite(t, filepath.Join(outside, "cache", "0a1b.json"))
			mustWrite(t, filepath.Join(home, ".grok", "sessions", "s1"))
			mustWrite(t, filepath.Join(home, ".aws", "sso", "other"))
			for link, target := range map[string]string{".grok/auth.json": "auth.json", ".aws/sso/cache": "cache"} {
				if err := os.Symlink(filepath.Join(outside, target), filepath.Join(home, link)); err != nil {
					t.Fatal(err)
				}
			}
			if err := clean(t, home); err != nil {
				t.Fatal(err)
			}
			if got := homeFiles(t, home); !slices.Equal(got, []string{".aws/sso/cache", ".grok/auth.json"}) {
				t.Errorf("after Clean home = %v, want the two links alone", got)
			}
			if got := homeFiles(t, outside); !slices.Equal(got, []string{"auth.json", "cache/0a1b.json"}) {
				t.Errorf("Clean home reached through a kept link: %v", got)
			}
		})
	}
}

// The modes of what is kept do not change: a token stays 0600, and a directory kept whole
// is left alone by the step that makes the rest writable for rm.
func TestCleanHomeLeavesTheModesOfASignIn(t *testing.T) {
	for name, clean := range homeCleaners(t) {
		t.Run(name, func(t *testing.T) {
			home := filepath.Join(t.TempDir(), "home")
			token, cache := filepath.Join(home, ".grok", "auth.json"), filepath.Join(home, ".aws", "sso", "cache")
			mustWrite(t, token)
			mustWrite(t, filepath.Join(cache, "0a1b.json"))
			if err := os.Chmod(token, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(cache, 0o500); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(cache, 0o700) })
			if err := clean(t, home); err != nil {
				t.Fatal(err)
			}
			for p, want := range map[string]os.FileMode{token: 0o600, cache: 0o500} {
				if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != want {
					t.Errorf("%s after Clean home: %v, %v, want mode %o", p, fi, err, want)
				}
			}
		})
	}
}

// No keep path lies inside another. newKeepTree would turn the outer one from kept whole
// into a directory of which only the inner one is kept.
func TestKeepPathsDoNotNest(t *testing.T) {
	all := slices.Concat(keepNames(), homeKeepSignIns, []string{homeKeepID})
	for _, outer := range all {
		for _, inner := range all {
			if strings.HasPrefix(inner, outer+"/") {
				t.Errorf("%s is listed inside %s, which is kept whole", inner, outer)
			}
		}
	}
	want := slices.Clone(all)
	slices.Sort(want)
	got := homeKeepPaths()
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("the keep tree holds %v, want %v", got, want)
	}
}

// A removal that fails below the top level is reported, not passed over by the steps after it.
func TestCleanHomeReportsAFailureBesideASignIn(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root ignores the directory mode this relies on")
	}
	for name, clean := range homeCleaners(t) {
		if name == "kubernetes" {
			continue // its first step makes every directory writable
		}
		t.Run(name, func(t *testing.T) {
			home := filepath.Join(t.TempDir(), "home")
			mustWrite(t, filepath.Join(home, ".grok", "auth.json"))
			stuck := filepath.Join(home, ".grok", "sessions")
			mustWrite(t, filepath.Join(stuck, "s1"))
			if err := os.Chmod(stuck, 0o555); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(stuck, 0o755) })
			if err := clean(t, home); err == nil {
				t.Error("a Clean home that left ~/.grok/sessions reported success")
			}
		})
	}
}
