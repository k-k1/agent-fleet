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
func shimGitLogGlobal(t *testing.T) (logPath string) {
	t.Helper()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Skip("no git")
	}
	bin := t.TempDir()
	logPath = filepath.Join(bin, "calls.log")
	script := "#!/bin/sh\nprintf '%s\\n' \"$GIT_CONFIG_GLOBAL\" >> '" + logPath + "'\nexec '" + real + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return logPath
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

// Every git of a batch runs on the snapshot of the global config, not on the real files: the
// real ~/.gitconfig is what an EFS home pays NFS opens for. url.*.insteadOf still applies, so
// the answer is the one GitOriginURL gives.
func TestGitOriginURLsRunsOnTheGlobalSnapshot(t *testing.T) {
	home := isolateGlobalConfig(t)
	writeFile(t, filepath.Join(home, ".gitconfig"), "[url \"https://github.com/\"]\n\tinsteadOf = gh:\n")
	a := repoWithOrigin(t, "gh:o/a.git")
	b := repoWithOrigin(t, "https://bitbucket.org/w/b.git")
	bare := filepath.Join(t.TempDir(), "noremote")
	gitInit(t, bare)
	logPath := shimGitLogGlobal(t)

	got := GitOriginURLs([]string{a, b, bare})

	if got[a] != "https://github.com/o/a.git" {
		t.Errorf("a = %q, want the insteadOf-rewritten URL", got[a])
	}
	if got[b] != "https://bitbucket.org/w/b.git" {
		t.Errorf("b = %q", got[b])
	}
	if _, ok := got[bare]; ok {
		t.Errorf("a copy without origin is in the result: %q", got[bare])
	}
	if want, _ := GitOriginURL(a); want != got[a] {
		t.Errorf("GitOriginURL = %q, batch = %q: the snapshot changed the answer", want, got[a])
	}
	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	// Three batch gits, then the one GitOriginURL above (no snapshot: empty).
	if len(lines) != 4 {
		t.Fatalf("git ran %d times, want 4: %q", len(lines), lines)
	}
	for i, l := range lines[:3] {
		if !strings.Contains(l, "af-git-global-") {
			t.Errorf("batch git %d ran with GIT_CONFIG_GLOBAL=%q, want the snapshot", i, l)
		}
	}
	if lines[3] != "" {
		t.Errorf("GitOriginURL ran with GIT_CONFIG_GLOBAL=%q, want the real files", lines[3])
	}
}

func TestGitOriginURLsEmpty(t *testing.T) {
	if got := GitOriginURLs(nil); len(got) != 0 {
		t.Errorf("GitOriginURLs(nil) = %v", got)
	}
}
