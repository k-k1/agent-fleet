package main

import (
	"bytes"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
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
		if !strings.Contains(r.out, "login <URL of your Agent Fleet>") {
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
		if !strings.Contains(r.out, "login <URL of your Agent Fleet>") {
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

// psNext is the last step the installer prints: the command alone on its line, between blank lines.
func psNext(command string) string {
	return "\nNext: sign in this computer\n\n  " + command + " login <URL of your Agent Fleet>\n\n"
}

// runPSNext runs the command printed under "Next:", with `version` in place of the sign-in, in a
// new shell of the same kind with the PATH the installer had.
func runPSNext(t *testing.T, shell, out, path string) {
	t.Helper()
	_, rest, ok := strings.Cut(psText(out), "\nNext: sign in this computer\n\n  ")
	command, _, ok2 := strings.Cut(rest, " login <URL of your Agent Fleet>\n")
	if !ok || !ok2 {
		t.Fatalf("no next step:\n%s", out)
	}
	c := exec.Command(shell, "-NoProfile", "-NonInteractive", "-Command", command+" version")
	c.Env = append(os.Environ(), "PATH="+path)
	// The stand-in ends with a failing status; what it prints shows that it was found and started.
	got, _ := c.CombinedOutput()
	if !strings.Contains(string(got), "af-ssh-helper 9.9.9 (stand-in)") {
		t.Errorf("the next step %q did not start the installed helper:\n%s", command, got)
	}
}

// psText is the installer's output with the line endings of one OS.
func psText(out string) string { return strings.ReplaceAll(out, "\r\n", "\n") }

// The next three read several lines at once, so they install a file that can be started: on
// Linux an unstartable one makes another program write into the middle of the output.
//
// A directory that is not on the PATH: the member is told how to go on in this very window, and
// the next step names the file in full, because `af-ssh-helper login` would fail right there.
// The text is only printed; the session is not changed (the iex tests prove that).
func TestInstallPSOffThePathNextStepWorksInThisWindow(t *testing.T) {
	bin := buildRunnableHelper(t)
	eachPS(t, func(t *testing.T, shell string, f *fixture) {
		f.winBuild = bin
		f.publish(f.priv)
		for name, dir := range map[string]string{
			"plain": filepath.Join(t.TempDir(), "bin"),
			"quote": filepath.Join(t.TempDir(), "o'brien", "bin"),
		} {
			r := runInstallPS(t, shell, f, execMode(), f.Channel, "AF_SSH_HELPER_DIR="+dir)
			if r.err != nil {
				t.Fatalf("%s: install failed: %v\n%s", name, r.err, r.out)
			}
			q := strings.ReplaceAll(dir, "'", "''")
			exe := strings.ReplaceAll(filepath.Join(dir, "af-ssh-helper.exe"), "'", "''")
			for _, want := range []string{
				dir + " is not on your PATH.",
				"For this PowerShell window only:\n\n  $env:Path += ';" + q + "'\n\n",
				"To add it for your user for good (then open a new window):\n\n  ",
				"[Environment]::GetEnvironmentVariable('Path','User') + ';" + q + "', 'User')\n\n",
				"\n\n  $env:AF_SSH_HELPER_ADD_TO_PATH='1'; irm '" + f.Channel + "/install.ps1' | iex\n\n",
				psNext("& '" + exe + "'"),
			} {
				if !strings.Contains(psText(r.out), want) {
					t.Errorf("%s: output lacks %q:\n%s", name, want, r.out)
				}
			}
			runPSNext(t, shell, r.out, os.Getenv("PATH"))
			for _, banned := range []string{"-AddToPath", "  af-ssh-helper login"} {
				if strings.Contains(r.out, banned) {
					t.Errorf("%s: output has %q, which does not work here:\n%s", name, banned, r.out)
				}
			}
		}
	})
}

// Just added to the user PATH: this window still has the old one, and what a new window finds
// first cannot be told from here, so the next step names the file in full.
func TestInstallPSAddedToThePathNextStepNamesTheFile(t *testing.T) {
	eachPS(t, func(t *testing.T, shell string, f *fixture) {
		dir := filepath.Join(t.TempDir(), "bin")
		r := runInstallPS(t, shell, f, execMode(), f.Channel, "AF_SSH_HELPER_DIR="+dir, "AF_SSH_HELPER_ADD_TO_PATH=1")
		if r.err != nil {
			t.Fatalf("install failed: %v\n%s", r.err, r.out)
		}
		exe := filepath.Join(dir, "af-ssh-helper.exe")
		for _, want := range []string{"open a new terminal to pick it up", psNext("& '" + exe + "'")} {
			if !strings.Contains(psText(r.out), want) {
				t.Errorf("output lacks %q:\n%s", want, r.out)
			}
		}
	})
}

// The PATH of this window decides whether `af-ssh-helper` can be typed here; the user's stored
// PATH does not. With the folder on this window's PATH nothing is said about it, and the next
// step is the plain command.
func TestInstallPSOnThisWindowsPathKeepsThePlainNextStep(t *testing.T) {
	bin := buildRunnableHelper(t)
	eachPS(t, func(t *testing.T, shell string, f *fixture) {
		f.winBuild = bin
		f.publish(f.priv)
		dir := filepath.Join(t.TempDir(), "bin")
		sep := string(os.PathListSeparator)
		// The folder goes in front of the real PATH: the installer needs ssh-keygen from it.
		r := runInstallPS(t, shell, f, execMode(), f.Channel, "AF_SSH_HELPER_DIR="+dir, "PATH="+dir+sep+os.Getenv("PATH"))
		if r.err != nil {
			t.Fatalf("install failed: %v\n%s", r.err, r.out)
		}
		want, banned := "af-ssh-helper", []string{"is not on your PATH", "user PATH", "$env:Path +=", "  & '"}
		if runtime.GOOS != "windows" {
			// The installed file is af-ssh-helper.exe, which the bare name does not find here.
			want, banned = "& '"+filepath.Join(dir, "af-ssh-helper.exe")+"'", banned[:3]
		}
		if !strings.Contains(psText(r.out), psNext(want)) {
			t.Errorf("the next step is not %q:\n%s", want, r.out)
		}
		runPSNext(t, shell, r.out, dir+sep+os.Getenv("PATH"))
		for _, banned := range banned {
			if strings.Contains(r.out, banned) {
				t.Errorf("output has %q although the folder is on this window's PATH:\n%s", banned, r.out)
			}
		}
	})
}

// On the user's stored PATH since an earlier install, but not on the PATH of a window opened
// before that: `af-ssh-helper` fails there, so the next step names the file in full. The user
// PATH is the Windows registry, so this runs on Windows only, and puts the registry back.
func TestInstallPSOnTheUserPathButNotThisWindowsNamesTheFile(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("the user PATH is a Windows registry value")
	}
	eachPS(t, func(t *testing.T, shell string, f *fixture) {
		get := func() string {
			out, err := exec.Command(shell, "-NoProfile", "-Command", "[Environment]::GetEnvironmentVariable('Path','User')").Output()
			if err != nil {
				t.Fatal(err)
			}
			return strings.TrimRight(string(out), "\r\n")
		}
		saved := get()
		t.Cleanup(func() {
			quoted := strings.ReplaceAll(saved, "'", "''")
			if out, err := exec.Command(shell, "-NoProfile", "-Command", "[Environment]::SetEnvironmentVariable('Path','"+quoted+"','User')").CombinedOutput(); err != nil {
				t.Errorf("could not put the user PATH back: %v\n%s", err, out)
			}
		})
		dir := filepath.Join(t.TempDir(), "bin")
		if r := runInstallPS(t, shell, f, "file", f.Channel, "AF_SSH_HELPER_DIR="+dir, "AF_SSH_HELPER_ADD_TO_PATH=1"); r.err != nil {
			t.Fatalf("first install failed: %v\n%s", r.err, r.out)
		}
		// A second install from a window that started without the folder.
		// The stand-in helper of the first run is a shell script that Windows cannot start, so its
		// version is unknown and replacing it is opt-in (as in TestInstallPSInstallsAndUpgrades).
		r := runInstallPS(t, shell, f, "file", f.Channel, "AF_SSH_HELPER_DIR="+dir, "AF_SSH_HELPER_ALLOW_DOWNGRADE=1")
		if r.err != nil {
			t.Fatalf("second install failed: %v\n%s", r.err, r.out)
		}
		exe := filepath.Join(dir, "af-ssh-helper.exe")
		for _, want := range []string{
			dir + " is on your user PATH, but this PowerShell window was opened before that",
			"\n\n  $env:Path += ';" + dir + "'\n\n",
			psNext("& '" + exe + "'"),
		} {
			if !strings.Contains(psText(r.out), want) {
				t.Errorf("output lacks %q:\n%s", want, r.out)
			}
		}
		if strings.Contains(r.out, "  af-ssh-helper login") {
			t.Errorf("the plain next step fails in this window:\n%s", r.out)
		}
	})
}

// An older install earlier on this window's PATH would run for the bare name.
func TestInstallPSNamesTheFileWhenAnotherComesFirstOnThePath(t *testing.T) {
	bin := buildRunnableHelper(t)
	eachPS(t, func(t *testing.T, shell string, f *fixture) {
		f.winBuild = bin
		f.publish(f.priv)
		older, dir := t.TempDir(), filepath.Join(t.TempDir(), "bin")
		name := "af-ssh-helper"
		if runtime.GOOS == "windows" {
			name += ".exe"
		}
		if err := os.WriteFile(filepath.Join(older, name), []byte("#!/bin/sh\necho 'af-ssh-helper 1.0.0'\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		sep := string(os.PathListSeparator)
		r := runInstallPS(t, shell, f, execMode(), f.Channel, "AF_SSH_HELPER_DIR="+dir, "PATH="+older+sep+dir+sep+os.Getenv("PATH"))
		if r.err != nil {
			t.Fatalf("install failed: %v\n%s", r.err, r.out)
		}
		out := psText(r.out)
		for _, want := range []string{
			"\nAnother af-ssh-helper comes first in this window: " + filepath.Join(older, name) + "\n",
			psNext("& '" + filepath.Join(dir, "af-ssh-helper.exe") + "'"),
		} {
			// Windows may answer a file name in another case.
			if !strings.Contains(strings.ToLower(out), strings.ToLower(want)) {
				t.Errorf("output lacks %q:\n%s", want, r.out)
			}
		}
		if strings.Contains(out, "  af-ssh-helper login") {
			t.Errorf("the next step would run the older install:\n%s", r.out)
		}
		runPSNext(t, shell, r.out, older+sep+dir+sep+os.Getenv("PATH"))
	})
}

// PowerShell ends a single-quoted string at the typographic quotes too, so a folder name holding
// one has to be doubled like a plain quote.
func TestInstallPSDoublesTypographicQuotes(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("redirected PowerShell output on Windows does not carry these characters")
	}
	bin := buildRunnableHelper(t)
	eachPS(t, func(t *testing.T, shell string, f *fixture) {
		f.winBuild = bin
		f.publish(f.priv)
		dir := filepath.Join(t.TempDir(), "o\u2019brien \u2018x\u201a\u201b", "bin")
		r := runInstallPS(t, shell, f, execMode(), f.Channel, "AF_SSH_HELPER_DIR="+dir)
		if r.err != nil {
			t.Fatalf("install failed: %v\n%s", r.err, r.out)
		}
		q := func(s string) string {
			for _, c := range []string{"'", "\u2018", "\u2019", "\u201a", "\u201b"} {
				s = strings.ReplaceAll(s, c, c+c)
			}
			return s
		}
		runPSNext(t, shell, r.out, os.Getenv("PATH"))
		out := psText(r.out)
		for _, want := range []string{
			"\n\n  $env:Path += ';" + q(dir) + "'\n\n",
			psNext("& '" + q(filepath.Join(dir, "af-ssh-helper.exe")) + "'"),
		} {
			if !strings.Contains(out, want) {
				t.Errorf("output lacks %q:\n%s", want, r.out)
			}
		}
	})
}

// The same rule as install.sh: no command for a folder name that cannot be pasted.
func TestInstallPSPrintsNoCommandForAFolderThatCannotBePasted(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows does not allow control characters in a name, and drops the others here")
	}
	eachPS(t, func(t *testing.T, shell string, f *fixture) {
		for name, leaf := range map[string]string{
			"newline":        "a\nrm -rf ~\nb",
			"escape":         "a\x1bb",
			"direction mark": "a\u202eb",
			"tag character":  "a\U000e0001b",
		} {
			dir := filepath.Join(t.TempDir(), leaf)
			r := runInstallPS(t, shell, f, execMode(), f.Channel, "AF_SSH_HELPER_DIR="+dir)
			if r.err != nil {
				t.Fatalf("%s: install failed: %v\n%s", name, r.err, r.out)
			}
			if _, err := os.Stat(filepath.Join(dir, "af-ssh-helper.exe")); err != nil {
				t.Fatalf("%s: not installed: %v", name, err)
			}
			checkNoCommandShown(t, psText(r.out))
		}
	})
}

// A mirror's URL goes into the reinstall command whole and quoted: a semicolon or a quote in it
// must reach irm, not end the statement. One that cannot be pasted gets no command.
func TestInstallPSQuotesTheChannelInTheReinstallCommand(t *testing.T) {
	const marker = "$env:AF_SSH_HELPER_ADD_TO_PATH='1'; irm "
	eachPS(t, func(t *testing.T, shell string, f *fixture) {
		var suffix string
		var fetched atomic.Int32
		f.hook = func(w http.ResponseWriter, r *http.Request) bool {
			if rest, ok := strings.CutPrefix(r.URL.Path, "/ch"+suffix+"/"); ok {
				if rest == "install.ps1" {
					fetched.Add(1)
				}
				r.URL.Path = "/ch/" + rest
			}
			return false
		}
		install := func() string {
			dir := filepath.Join(t.TempDir(), "bin")
			r := runInstallPS(t, shell, f, execMode(), f.Channel, "AF_SSH_HELPER_DIR="+dir, "AF_SSH_HELPER_CHANNEL="+f.Channel+suffix)
			if r.err != nil {
				t.Fatalf("install failed: %v\n%s", r.err, r.out)
			}
			return psText(r.out)
		}

		suffix = ";o'x"
		out := install()
		_, rest, ok := strings.Cut(out, "\n\n  "+marker)
		command, _, ok2 := strings.Cut(rest, " | iex\n")
		if !ok || !ok2 {
			t.Fatalf("no reinstall command:\n%s", out)
		}
		// The download the member would paste, without running what it gets.
		c := exec.Command(shell, "-NoProfile", "-NonInteractive", "-Command", "$null = irm "+command)
		c.Env = append(os.Environ(), "SSL_CERT_FILE="+f.caFile)
		got, err := c.CombinedOutput()
		if err != nil || fetched.Load() != 1 {
			t.Errorf("`irm %s` did not fetch the mirror's installer (%v, %d requests):\n%s", command, err, fetched.Load(), got)
		}

		suffix = "\u202ex"
		out = install()
		if strings.Contains(out, marker) || strings.ContainsRune(out, 0x202e) {
			t.Errorf("a URL that cannot be pasted is in a command, or shown as it is:\n%q", out)
		}
		if !strings.Contains(out, "$env:Path += ';") {
			t.Errorf("the other commands are gone:\n%s", out)
		}
	})
}

// The installer's own rule covers every control, format and separator character Go knows.
func TestInstallPSRefusesEveryControlAndFormatCharacter(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("..", "install", "install.ps1"))
	if err != nil {
		t.Fatal(err)
	}
	var rule []string
	for _, l := range strings.Split(psText(string(src)), "\n") {
		if s := strings.TrimSpace(l); strings.HasPrefix(s, "$Unshowable =") || strings.HasPrefix(s, "function Test-Pasteable") {
			rule = append(rule, s)
		}
	}
	if len(rule) != 2 {
		t.Fatalf("the rule was not found in install.ps1: %q", rule)
	}
	var points []string
	for _, r := range unshowableRunes() {
		points = append(points, fmt.Sprintf("0x%X", r))
	}
	eachPS(t, func(t *testing.T, shell string, f *fixture) {
		script := strings.Join(rule, "\n") +
			"\nforeach ($c in " + strings.Join(points, ",") + ") { if (Test-Pasteable ('a' + [char]::ConvertFromUtf32($c) + 'b')) { 'passed {0:X}' -f $c } }" +
			// Ordinary names, a surrogate pair among them.
			"\nforeach ($s in 'a b', \"o'x\", [char]::ConvertFromUtf32(0x3000), [char]::ConvertFromUtf32(0x2019), [char]::ConvertFromUtf32(0x1F600)) { if (-not (Test-Pasteable $s)) { 'refused ' + $s } }" +
			"\n'done'"
		out, err := exec.Command(shell, "-NoProfile", "-NonInteractive", "-Command", script).CombinedOutput()
		if err != nil || strings.TrimSpace(string(out)) != "done" {
			t.Errorf("%v:\n%s", err, out)
		}
	})
}
