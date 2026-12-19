package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// What the installer says when the file it just installed cannot be started: Defender's attack
// surface reduction rule "Use advanced protection against ransomware" refuses an unsigned
// executable with no reputation, and `af-ssh-helper version` then fails with "Access is denied".
// The fixture's default build is a shell script, which PowerShell on Linux starts anyway and
// Windows cannot, so these tests give the installer a build of their own: bytes that no
// operating system can start (the start throws, as it does for "Access is denied"), and a real
// program that starts and ends with a failing status.

// startFailureWords are what the one line has to say: that the file is there, the rule, and
// where to read more.
var startFailureWords = []string{
	"installed but could not be started",
	"Use advanced protection against ransomware",
	"https://agent-fleet.org/docs/user/troubleshooting/ssh/",
}

func TestInstallPSSaysWhenTheInstalledHelperCannotStart(t *testing.T) {
	eachPS(t, func(t *testing.T, shell string, f *fixture) {
		f.winBuild = []byte("\x00\x01 not a program that any system can start\n")
		f.publish(f.priv)
		r := runInstallPS(t, shell, f, execMode(), f.Channel)
		if r.err != nil {
			t.Fatalf("a helper that cannot start failed the install: %v\n%s", r.err, r.out)
		}
		for _, want := range startFailureWords {
			if !strings.Contains(r.out, want) {
				t.Errorf("output lacks %q:\n%s", want, r.out)
			}
		}
		// The install stays whole: the verified file is in place, and the usual next step is shown.
		got, err := os.ReadFile(filepath.Join(r.dir, "af-ssh-helper.exe"))
		if err != nil || !bytes.Equal(got, f.files["/ch/"+f.winName()]) {
			t.Errorf("the installed file was rolled back or changed (%v)", err)
		}
		if es, _ := os.ReadDir(r.dir); len(es) != 1 {
			t.Errorf("expected only the helper in %s, got %v", r.dir, es)
		}
		if !strings.Contains(r.out, "af-ssh-helper login") {
			t.Errorf("the next step is missing:\n%s", r.out)
		}
	})
}

// A helper that starts gets no warning, whatever status it ends with.
func TestInstallPSSaysNothingWhenTheInstalledHelperStarts(t *testing.T) {
	bin := buildRunnableHelper(t)
	eachPS(t, func(t *testing.T, shell string, f *fixture) {
		f.winBuild = bin
		f.publish(f.priv)
		r := runInstallPS(t, shell, f, execMode(), f.Channel)
		if r.err != nil {
			t.Fatalf("install failed: %v\n%s", r.err, r.out)
		}
		for _, banned := range append([]string{"could not be started"}, startFailureWords...) {
			if strings.Contains(r.out, banned) {
				t.Errorf("a helper that starts was reported as blocked (%q):\n%s", banned, r.out)
			}
		}
		if !strings.Contains(r.out, "af-ssh-helper login") {
			t.Errorf("the next step is missing:\n%s", r.out)
		}
	})
}

// buildRunnableHelper compiles a stand-in that starts on this machine, prints a version line and
// ends with a failing status: starting is what the installer asks about, not succeeding.
func buildRunnableHelper(t *testing.T) []byte {
	t.Helper()
	goTool, err := exec.LookPath("go")
	if err != nil {
		t.Fatalf("no go tool to build a stand-in helper: %v", err)
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "main.go")
	const prog = "package main\n\nimport (\n\t\"fmt\"\n\t\"os\"\n)\n\nfunc main() {\n\tfmt.Println(\"af-ssh-helper 9.9.9 (stand-in)\")\n\tos.Exit(3)\n}\n"
	if err := os.WriteFile(src, []byte(prog), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "helper.bin")
	c := exec.Command(goTool, "build", "-o", out, src)
	c.Dir = dir
	c.Env = append(os.Environ(), "CGO_ENABLED=0", "GOFLAGS=-mod=mod")
	if b, err := c.CombinedOutput(); err != nil {
		t.Fatalf("building the stand-in helper: %v\n%s", err, b)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// execMode is the way to run the installer so that a file it installs can be started where the
// OS needs a mode bit for it: PowerShell on Linux writes the downloaded file without one.
func execMode() string {
	if runtime.GOOS == "windows" {
		return "file"
	}
	return "execbit"
}
