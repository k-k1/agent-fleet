package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func offPath(string) (string, error) { return "", exec.ErrNotFound }

// What the PATH finds decides between the bare name and the full path: the same file, through a
// symlink included, is this program; anything else is not, and nothing found there is run.
func TestProgramWordFollowsWhatThePathFinds(t *testing.T) {
	a, _, _ := testApp(t, nil)
	full := "'" + a.exe + "'"
	dir := t.TempDir()

	a.lookPath = func(name string) (string, error) {
		if name != "af-ssh-helper" {
			t.Errorf("looked for %q", name)
		}
		return a.exe, nil
	}
	if got := a.programWord(); got != "af-ssh-helper" {
		t.Errorf("on the PATH: %q", got)
	}

	a.lookPath = offPath
	if got := a.programWord(); got != full {
		t.Errorf("off the PATH: %q, want %q", got, full)
	}
	// Windows finds a file of the current directory first and says so with an error: PowerShell
	// would not run that one.
	a.lookPath = func(string) (string, error) { return a.exe, exec.ErrDot }
	if got := a.programWord(); got != full {
		t.Errorf("found in the current directory: %q", got)
	}

	ran := filepath.Join(dir, "ran")
	other := filepath.Join(dir, "af-ssh-helper")
	if err := os.WriteFile(other, []byte("#!/bin/sh\ntouch '"+ran+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	a.lookPath = func(string) (string, error) { return other, nil }
	if got := a.programWord(); got != full {
		t.Errorf("another program on the PATH: %q", got)
	}
	if fileExists(ran) {
		t.Error("the program found on the PATH was executed")
	}

	link := filepath.Join(dir, "link")
	if err := os.Symlink(a.exe, link); err != nil {
		t.Logf("no symlinks here: %v", err)
	} else {
		a.lookPath = func(string) (string, error) { return link, nil }
		if got := a.programWord(); got != "af-ssh-helper" {
			t.Errorf("a symlink to this program: %q", got)
		}
	}

	// The default lookup is the PATH of the process.
	a.lookPath = nil
	t.Setenv("PATH", filepath.Dir(a.exe))
	if runtime.GOOS != "windows" {
		if got := a.programWord(); got != "af-ssh-helper" {
			t.Errorf("exec.LookPath: %q", got)
		}
	}
}

func TestProgramWordQuotesForTheShell(t *testing.T) {
	a, _, _ := testApp(t, nil)
	a.lookPath = offPath
	for _, tc := range []struct{ goos, exe, want string }{
		{"linux", "/home/me/.local/bin/af-ssh-helper", `'/home/me/.local/bin/af-ssh-helper'`},
		{"darwin", "/Users/O'Brien $HOME/af-ssh-helper", `'/Users/O'\''Brien $HOME/af-ssh-helper'`},
		{"windows", `C:\Users\me\AppData\Local\af-ssh-helper\bin\af-ssh-helper.exe`, `& 'C:\Users\me\AppData\Local\af-ssh-helper\bin\af-ssh-helper.exe'`},
		{"windows", `C:\Users\O'Brien\af-ssh-helper.exe`, `& 'C:\Users\O''Brien\af-ssh-helper.exe'`},
		{"windows", "C:\\Users\\O\u2019Brien\\a.exe", "& 'C:\\Users\\O\u2019\u2019Brien\\a.exe'"},
		{"windows", "C:\\Users\\\u5c71\u7530\u3000\u592a\u90ce\\a.exe", "& 'C:\\Users\\\u5c71\u7530\u3000\u592a\u90ce\\a.exe'"},
		// Not quotable: the bare name.
		{"linux", "/tmp/a\nb/af-ssh-helper", "af-ssh-helper"},
		{"linux", "/tmp/a\x1b[31m/af-ssh-helper", "af-ssh-helper"},
		{"linux", "/tmp/a\u202eb/af-ssh-helper", "af-ssh-helper"},
		{"linux", "/tmp/a\xffb/af-ssh-helper", "af-ssh-helper"},
		{"windows", "", "af-ssh-helper"},
	} {
		a.goos, a.exe = tc.goos, tc.exe
		if got := a.programWord(); got != tc.want {
			t.Errorf("%s %q: %q, want %q", tc.goos, tc.exe, got, tc.want)
		}
	}
}

// The POSIX quoting read back by a real shell.
func TestQuoteForShellReadsBackInSh(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil || runtime.GOOS == "windows" {
		t.Skip("no sh")
	}
	for _, s := range []string{"a b", "it's", `back\slash "q" $(echo no) ` + "`echo no`", "[::1]", "*"} {
		q, ok := quoteForShell(s, "linux")
		if !ok {
			t.Fatalf("%q not quoted", s)
		}
		out, err := exec.Command(sh, "-c", "printf %s "+q).Output()
		if err != nil || string(out) != s {
			t.Errorf("%q came back as %q (%v)", s, out, err)
		}
	}
}

func TestCommandQuotesOnlyWhatNeedsIt(t *testing.T) {
	a, _, _ := testApp(t, nil)
	got := a.command("logout", "https://[::1]:8443", "--fingerprint", "SHA256:a+b/c", "--tenant", "<slug>", "a b")
	want := "af-ssh-helper logout 'https://[::1]:8443' --fingerprint SHA256:a+b/c --tenant <slug> 'a b'"
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

// Off the PATH every suggestion names the file, and connect still writes nothing to stdout.
func TestSuggestionsOffThePathNameTheFile(t *testing.T) {
	f := newFake(t, false)
	a, out, errOut := testApp(t, f)
	a.lookPath = offPath
	full := "'" + a.exe + "'"

	if rc := a.runArgs("connect", f.origin); rc != exitNotReady {
		t.Fatalf("rc=%d", rc)
	}
	if want := "\n\n  " + full + " login " + f.origin + "\n\n"; !strings.Contains(errOut.String(), want) || out.Len() != 0 {
		t.Errorf("stderr=%q stdout=%q", errOut, out)
	}

	errOut.Reset()
	loginOK(t, a, f)
	if want := "\n\n  " + full + " config " + f.origin + " --write\n\n"; !strings.Contains(out.String(), want) {
		t.Errorf("after login:\n%s", out)
	}
	if strings.Contains(out.String(), "  af-ssh-helper ") {
		t.Errorf("a bare command is suggested:\n%s", out)
	}

	out.Reset()
	f.srv.Close()
	a.runArgs("logout", f.origin)
	if want := "\n\n  " + full + " logout " + f.origin + " --local\n\n"; !strings.Contains(out.String(), want) {
		t.Errorf("logout offline:\n%s", out)
	}
}

// The newer-helper hint follows an error, so the reason is read first.
func TestTheUpdateHintFollowsTheError(t *testing.T) {
	a, _, errOut := testApp(t, nil)
	a.latest = "9.9.9"
	a.finish("connect", failf(exitNotReady, "the reason."))
	want := "af-ssh-helper: the reason.\naf-ssh-helper 9.9.9 is available (this is 1.0.0). To update:\n\n  af-ssh-helper update\n\n"
	if errOut.String() != want {
		t.Errorf("stderr = %q, want %q", errOut, want)
	}
}

// A stored device that cannot be used says why on one line and gives the command apart.
func TestNotUsedDeviceErrorCarriesItsFix(t *testing.T) {
	a, _, _ := testApp(t, nil)
	err := a.notUsedError(&view{problem: "the alias has no owner line for this device", fix: []string{"trust", "https://af.example.com", "--tenant", "team-a"}})
	want := "this device is not used: the alias has no owner line for this device\n\nTo fix it, run:\n\n  af-ssh-helper trust https://af.example.com --tenant team-a\n"
	var ee *exitError
	if !errors.As(err, &ee) || ee.code != exitNotReady || ee.msg != want {
		t.Errorf("got %q", err)
	}
}

func TestWrap(t *testing.T) {
	long := strings.Repeat("word ", 30)
	for _, line := range strings.Split(wrap("1. "+long), "\n")[1:] {
		if !strings.HasPrefix(line, "   word") {
			t.Errorf("the rest of a numbered item is not under its text: %q", line)
		}
	}
	for _, line := range strings.Split(wrap(long), "\n") {
		if len(line) > proseWidth || strings.HasPrefix(line, " ") {
			t.Errorf("wrapped line %q", line)
		}
	}
	url := "https://af.example.com/" + strings.Repeat("x", 100)
	if got := wrap("  " + url + " " + long); got != "  "+url+" "+long {
		t.Errorf("an indented line was wrapped: %q", got)
	}
	if got := wrap("see " + url + " now"); got != "see\n"+url+"\nnow" {
		t.Errorf("a word was split: %q", got)
	}
}
