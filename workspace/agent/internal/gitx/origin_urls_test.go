package gitx

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// shimGitLogGlobal puts a git on PATH that appends the GIT_CONFIG_GLOBAL it was started with to the
// returned log, then runs the real git.
func shimGitLogGlobal(t *testing.T) (logPath, arm string) {
	t.Helper()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Skip("no git")
	}
	bin := t.TempDir()
	logPath = filepath.Join(bin, "calls.log")
	// Once <bin>/arm exists, the first call after it empties ~/.gitconfig, so a later git that
	// read the real file would no longer see its url.insteadOf.
	script := "#!/bin/sh\nprintf '%s\\n' \"$GIT_CONFIG_GLOBAL\" >> '" + logPath + "'\n" +
		"if [ -e '" + filepath.Join(bin, "arm") + "' ]; then rm '" + filepath.Join(bin, "arm") + "'; : > \"$HOME/.gitconfig\"; fi\n" +
		"exec '" + real + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return logPath, filepath.Join(bin, "arm")
}

func repoWithOrigin(t *testing.T, origin string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "copy")
	gitInit(t, dir)
	if out, err := exec.Command("git", "-C", dir, "remote", "add", "origin", origin).CombinedOutput(); err != nil {
		t.Fatalf("remote add: %v: %s", err, out)
	}
	return dir
}

// Every git of a batch runs on one snapshot of the global config, not on the real files: the
// real ~/.gitconfig is what an EFS home pays NFS opens for. url.*.insteadOf still applies, so
// the answer is the one GitOriginURL gives.
func TestGitOriginURLsRunsOnTheGlobalSnapshot(t *testing.T) {
	home := isolateGlobalConfig(t)
	writeFile(t, filepath.Join(home, ".gitconfig"), "[url \"https://github.com/\"]\n\tinsteadOf = gh:\n")
	a := repoWithOrigin(t, "gh:o/a.git")
	b := repoWithOrigin(t, "gh:o/b.git")
	c := repoWithOrigin(t, "https://bitbucket.org/w/c.git")
	bare := filepath.Join(t.TempDir(), "noremote")
	gitInit(t, bare)
	logPath, arm := shimGitLogGlobal(t)

	want, _ := GitOriginURL(a) // one plain git, on the real files
	// From now on the first git empties the real ~/.gitconfig. Only a snapshot taken before
	// it keeps the insteadOf for the gits after it.
	if err := os.WriteFile(arm, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	got := GitOriginURLs([]string{a, b, c, bare})

	if want != "https://github.com/o/a.git" || got[a] != want {
		t.Errorf("a: batch %q, GitOriginURL %q, want the insteadOf-rewritten URL", got[a], want)
	}
	if got[b] != "https://github.com/o/b.git" {
		t.Errorf("b = %q: the batch did not keep one snapshot for every git", got[b])
	}
	if got[c] != "https://bitbucket.org/w/c.git" {
		t.Errorf("c = %q", got[c])
	}
	if _, ok := got[bare]; ok {
		t.Errorf("a copy without origin is in the result: %q", got[bare])
	}
	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	// The plain GitOriginURL (no snapshot: empty), then four batch gits.
	if len(lines) != 5 {
		t.Fatalf("git ran %d times, want 5: %q", len(lines), lines)
	}
	if lines[0] != "" {
		t.Errorf("GitOriginURL ran with GIT_CONFIG_GLOBAL=%q, want the real files", lines[0])
	}
	for i, l := range lines[1:] {
		if !strings.Contains(l, "af-git-global-") || l != lines[1] {
			t.Errorf("batch git %d ran with GIT_CONFIG_GLOBAL=%q, want the batch's one snapshot %q", i, l, lines[1])
		}
	}
}

func TestGitOriginURLsEmpty(t *testing.T) {
	if got := GitOriginURLs(nil); len(got) != 0 {
		t.Errorf("GitOriginURLs(nil) = %v", got)
	}
}
