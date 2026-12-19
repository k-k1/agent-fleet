package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// The PowerShell installer runs on Windows (PowerShell 5.1 and 7) and, for the logic that
// does not depend on the OS, on Linux under pwsh. Windows PowerShell only trusts the
// Windows certificate store, so the test certificate is added to the machine store for the test.

// psShells lists the PowerShells to test. CI has to run all of them: Windows PowerShell 5.1
// takes branches that PowerShell 7 never does, so a runner that lost one must fail, not pass.
func psShells(t *testing.T) []string {
	t.Helper()
	shells := findPSShells(t)
	if len(shells) == 0 {
		t.Skip("no PowerShell")
	}
	needTool(t, "ssh-keygen")
	return shells
}

// findPSShells is psShells without the skip, for a test that has other work besides.
func findPSShells(t *testing.T) []string {
	t.Helper()
	want := []string{"pwsh"}
	if runtime.GOOS == "windows" {
		want = append(want, "powershell")
	}
	var shells []string
	for _, n := range want {
		p, err := exec.LookPath(n)
		if err != nil {
			if os.Getenv("AF_REQUIRE_INSTALLER_TESTS") != "" {
				t.Fatalf("%s is required in CI", n)
			}
			continue
		}
		shells = append(shells, p)
	}
	return shells
}

// trustCert adds the fixture's one-run certificate to the machine's root store on Windows,
// which is what Windows PowerShell and curl.exe consult, and removes it by its thumbprint.
// The CurrentUser store was tried first: adding to it raises a confirmation dialog that
// nobody answers on a runner, and the job hangs. The certificate is generated for this run,
// its key never leaves the test process, and it expires in an hour, so a certificate left
// behind by an interrupted run trusts nothing anyone could use.
func trustCert(t *testing.T, f *fixture) {
	if runtime.GOOS != "windows" {
		return
	}
	run := func(args ...string) ([]byte, error) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		return exec.CommandContext(ctx, "certutil", args...).CombinedOutput()
	}
	if out, err := run("-addstore", "-f", "Root", f.caFile); err != nil {
		t.Fatalf("certutil (needs an administrator): %v\n%s", err, out)
	}
	t.Cleanup(func() { run("-delstore", "Root", f.certHash) })
}

func runInstallPS(t *testing.T, shell string, f *fixture, mode, channel string, extraEnv ...string) shRun {
	t.Helper()
	src, err := os.ReadFile(filepath.Join("..", "install", "install.ps1"))
	if err != nil {
		t.Fatal(err)
	}
	script := string(src)
	if channel != "raw" {
		if script, err = Stamp(script, f.pub, channel); err != nil {
			t.Fatal(err)
		}
	}
	home := t.TempDir()
	file := filepath.Join(home, "install.ps1")
	if err := os.WriteFile(file, []byte(script), 0o644); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(home, "bin")
	args := []string{"-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass"}
	switch mode {
	case "file":
		args = append(args, "-File", file)
	case "oneliner":
		// The command the guide shows, fetching the installer over https from the fixture.
		line := oneliner(t, "powershell", f.Channel)
		if runtime.GOOS != "windows" {
			line = strings.ReplaceAll(line, "curl.exe", "curl")
		}
		args = append(args, "-Command", line)
	case "execbit":
		// PowerShell on Linux writes the downloaded file without the execute bit, so nothing it
		// installs can start. A copy that sets the bit stands in for the Windows rule that any
		// file with an .exe name can be started; the script itself is the committed one.
		args = append(args, "-Command", "function Copy-Item { param([string]$Path, [string]$Destination, [switch]$Force) "+
			"Microsoft.PowerShell.Management\\Copy-Item -Path $Path -Destination $Destination -Force:$Force; chmod 755 $Destination }; "+
			"& ([scriptblock]::Create([IO.File]::ReadAllText('"+file+"')))")
	default:
		args = append(args, "-Command", "& ([scriptblock]::Create([IO.File]::ReadAllText('"+file+"')))")
	}
	c := exec.Command(shell, args...)
	tmpdir := filepath.Join(home, "tmp")
	os.MkdirAll(tmpdir, 0o755)
	// Windows PowerShell 5.1 started from pwsh inherits pwsh's module path and then finds no
	// built-in cmdlets; a member's shell is not started that way.
	var base []string
	for _, e := range os.Environ() {
		if !strings.HasPrefix(strings.ToUpper(e), "PSMODULEPATH=") {
			base = append(base, e)
		}
	}
	c.Env = append(base,
		"AF_SSH_HELPER_DIR="+dir, "TMPDIR="+tmpdir, "TEMP="+tmpdir, "TMP="+tmpdir,
		"SSL_CERT_FILE="+f.caFile, "CURL_CA_BUNDLE="+f.caFile)
	c.Env = append(c.Env, extraEnv...)
	var out bytes.Buffer
	c.Stdout, c.Stderr = &out, &out
	err = c.Run()
	return shRun{out: out.String(), err: err, home: tmpdir, dir: dir}
}

func eachPS(t *testing.T, body func(t *testing.T, shell string, f *fixture)) {
	for _, shell := range psShells(t) {
		t.Run(filepath.Base(shell), func(t *testing.T) {
			f := newFixture(t)
			trustCert(t, f)
			body(t, shell, f)
		})
	}
}

func TestInstallPSInstallsAndUpgrades(t *testing.T) {
	eachPS(t, func(t *testing.T, shell string, f *fixture) {
		for _, mode := range []string{"file", "scriptblock"} {
			r := runInstallPS(t, shell, f, mode, f.Channel)
			if r.err != nil {
				t.Fatalf("%s: install failed: %v\n%s", mode, r.err, r.out)
			}
			got, err := os.ReadFile(filepath.Join(r.dir, "af-ssh-helper.exe"))
			if err != nil || !bytes.Equal(got, f.files["/ch/"+f.winName()]) {
				t.Fatalf("%s: installed file is not the windows build (%v)", mode, err)
			}
			if es, _ := os.ReadDir(r.dir); len(es) != 1 {
				t.Errorf("expected only the helper in %s, got %v", r.dir, es)
			}
			for _, want := range []string{"installing for windows/", "checking the signature", "login <URL of your Agent Fleet>"} {
				if !strings.Contains(r.out, want) {
					t.Errorf("output lacks %q:\n%s", want, r.out)
				}
			}
		}
		// Upgrade over an existing file.
		old := filepath.Join(t.TempDir(), "bin")
		os.MkdirAll(old, 0o755)
		os.WriteFile(filepath.Join(old, "af-ssh-helper.exe"), []byte("#!/bin/sh\necho 'af-ssh-helper 1.0.0'\n"), 0o755)
		env := []string{"AF_SSH_HELPER_DIR=" + old}
		if runtime.GOOS == "windows" {
			// The stand-in cannot run here, so its version is unknown: replacing it is opt-in.
			env = append(env, "AF_SSH_HELPER_ALLOW_DOWNGRADE=1")
		}
		r := runInstallPS(t, shell, f, "file", f.Channel, env...)
		if got, _ := os.ReadFile(filepath.Join(old, "af-ssh-helper.exe")); r.err != nil || !bytes.Equal(got, f.files["/ch/"+f.winName()]) {
			t.Fatalf("upgrade failed: %v\n%s", r.err, r.out)
		}
		if es, _ := os.ReadDir(old); len(es) != 1 {
			t.Errorf("leftovers after upgrade: %v", es)
		}
	})
}

func TestInstallPSRefusals(t *testing.T) {
	eachPS(t, func(t *testing.T, shell string, f *fixture) {
		key := "/ch/" + f.winName()
		orig := f.files[key]

		check := func(name, want string, r shRun) {
			t.Helper()
			r.refused(t)
			if !strings.Contains(r.out, want) {
				t.Errorf("%s: expected %q in:\n%s", name, want, r.out)
			}
		}

		b := append([]byte(nil), orig...)
		b[len(b)-2] ^= 0xff
		f.files[key] = b
		check("tampered file", "signed size and checksum", runInstallPS(t, shell, f, "file", f.Channel))

		f.files[key] = append(append([]byte(nil), orig...), 'x')
		check("wrong size", "signed size and checksum", runInstallPS(t, shell, f, "file", f.Channel))
		f.files[key] = orig

		m := f.files["/ch/manifest.json"]
		f.files["/ch/manifest.json"] = bytes.Replace(m, []byte(testReleased), []byte("2026-12-02T10:00:00Z"), 1)
		check("tampered manifest", "not signed by the release key", runInstallPS(t, shell, f, "file", f.Channel))
		f.files["/ch/manifest.json"] = m

		other, _ := newKey(t)
		f.publish(other)
		check("wrong key", "not signed by the release key", runInstallPS(t, shell, f, "file", f.Channel))
		f.publish(f.priv)

		hits := f.hits.Load()
		check("http channel", "not https", runInstallPS(t, shell, f, "file", "https://example.com/ch", "AF_SSH_HELPER_CHANNEL=http://127.0.0.1:1/ch"))
		if f.hits.Load() != hits {
			t.Error("server was contacted for an http channel")
		}

		pm, _ := ParseManifest(f.files["/ch/manifest.json"])
		for i := range pm.Files {
			pm.Files[i].URL = "http://127.0.0.1:1/" + pm.Files[i].Name
		}
		mb, _ := pm.Marshal()
		f.files["/ch/manifest.json"] = mb
		f.files["/ch/manifest.json.sshsig"] = SignSSH(f.priv, mb)
		check("http download url", "not https", runInstallPS(t, shell, f, "file", f.Channel))
		f.publish(f.priv)

		check("unstamped copy", "no release key", runInstallPS(t, shell, f, "file", "raw"))
	})
}

func TestInstallPSOneLiner(t *testing.T) {
	eachPS(t, func(t *testing.T, shell string, f *fixture) {
		r := runInstallPS(t, shell, f, "oneliner", f.Channel)
		if r.err != nil {
			t.Fatalf("the documented one-liner failed: %v\n%s", r.err, r.out)
		}
		if got, err := os.ReadFile(filepath.Join(r.dir, "af-ssh-helper.exe")); err != nil || !bytes.Equal(got, f.files["/ch/"+f.winName()]) {
			t.Fatalf("not installed (%v)\n%s", err, r.out)
		}
	})
}

func TestInstallPSRefusesARedirectToHTTP(t *testing.T) {
	eachPS(t, func(t *testing.T, shell string, f *fixture) {
		n := f.redirectToHTTP()
		r := runInstallPS(t, shell, f, "file", f.Channel)
		r.refused(t)
		// PowerShell wraps its error text, so only a short phrase is matched.
		if !strings.Contains(r.out, "refusing a URL") {
			t.Errorf("expected an https refusal:\n%s", r.out)
		}
		if n.Load() != 0 {
			t.Errorf("the http side was requested %d times", n.Load())
		}
	})
}

func TestInstallPSPrereleaseAndDowngrade(t *testing.T) {
	eachPS(t, func(t *testing.T, shell string, f *fixture) {
		f.version = "1.2.3-rc.1"
		f.publish(f.priv)
		r := runInstallPS(t, shell, f, "file", f.Channel)
		r.refused(t)
		if !strings.Contains(r.out, "pre-release") {
			t.Errorf("expected a pre-release refusal:\n%s", r.out)
		}
		if r := runInstallPS(t, shell, f, "file", f.Channel, "AF_SSH_HELPER_ALLOW_PRERELEASE=1"); r.err != nil {
			t.Fatalf("explicit pre-release install failed: %v\n%s", r.err, r.out)
		}
		if runtime.GOOS == "windows" {
			return // the stand-in helper below is a shell script
		}
		f.version = testVersion
		f.publish(f.priv)
		dir := filepath.Join(t.TempDir(), "bin")
		os.MkdirAll(dir, 0o755)
		old := []byte("#!/bin/sh\necho 'af-ssh-helper 9.0.0'\n")
		os.WriteFile(filepath.Join(dir, "af-ssh-helper.exe"), old, 0o755)
		r = runInstallPS(t, shell, f, "file", f.Channel, "AF_SSH_HELPER_DIR="+dir)
		if r.err == nil || !strings.Contains(r.out, "newer than") {
			t.Fatalf("downgrade was not refused:\n%s", r.out)
		}
		if got, _ := os.ReadFile(filepath.Join(dir, "af-ssh-helper.exe")); !bytes.Equal(got, old) {
			t.Error("the installed helper was changed")
		}
		if r := runInstallPS(t, shell, f, "file", f.Channel, "AF_SSH_HELPER_DIR="+dir, "AF_SSH_HELPER_ALLOW_DOWNGRADE=1"); r.err != nil {
			t.Fatalf("explicit downgrade failed: %v\n%s", r.err, r.out)
		}
	})
}

// A missing installer must not install anything or read as success. The one-liner does not
// refuse a redirect to http itself (Windows PowerShell 5.1 follows one; only the delivery host
// can send it); the installer's own downloads do, and TestInstallPSRefusesARedirectToHTTP
// covers that.
func TestInstallPSOneLinerStopsOnAFailedDownload(t *testing.T) {
	eachPS(t, func(t *testing.T, shell string, f *fixture) {
		delete(f.files, "/ch/install.ps1")
		r := runInstallPS(t, shell, f, "oneliner", f.Channel)
		if r.err == nil {
			t.Fatalf("a 404 for the installer read as success:\n%s", r.out)
		}
		if _, err := os.Stat(filepath.Join(r.dir, "af-ssh-helper.exe")); err == nil {
			t.Error("something was installed")
		}
	})
}

// Version rules that need a stand-in helper that can run, so Linux under pwsh only.
func TestInstallPSVersionRules(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in helper is a shell script")
	}
	eachPS(t, func(t *testing.T, shell string, f *fixture) {
		dir := filepath.Join(t.TempDir(), "bin")
		os.MkdirAll(dir, 0o755)
		installed := filepath.Join(dir, "af-ssh-helper.exe")
		os.WriteFile(installed, []byte("#!/bin/sh\nexit 3\n"), 0o755)
		r := runInstallPS(t, shell, f, "file", f.Channel, "AF_SSH_HELPER_DIR="+dir)
		if r.err == nil || !strings.Contains(r.out, "cannot tell") {
			t.Fatalf("an unreadable installed version was overwritten:\n%s", r.out)
		}
		cases := []struct {
			have, install string
			ok            bool
		}{
			{"1.2.3-rc.10", "1.2.3-rc.2", false},
			{"1.2.3-rc.2", "1.2.3-rc.10", true},
			{"1.2.3-rc.1", "1.2.3", true},
			{"1.2.3", "1.2.3-rc.1", false},
			{"1.2.3-alpha.1", "1.2.3-beta", true},
			{"1.10.0", "1.9.0", false},
		}
		for _, c := range cases {
			f.version = c.install
			f.publish(f.priv)
			// The previous case left a copy that PowerShell on Linux did not make executable,
			// and WriteFile keeps an existing file's mode.
			os.Remove(installed)
			os.WriteFile(installed, []byte("#!/bin/sh\necho 'af-ssh-helper "+c.have+"'\n"), 0o755)
			r := runInstallPS(t, shell, f, "file", f.Channel, "AF_SSH_HELPER_DIR="+dir, "AF_SSH_HELPER_ALLOW_PRERELEASE=1")
			if (r.err == nil) != c.ok {
				t.Errorf("have %s, install %s: ok=%v, want %v\n%s", c.have, c.install, r.err == nil, c.ok, r.out)
			}
		}
	})
}

// A run that stopped between moving the helper aside and moving the new one in leaves only the
// .old file; the next run must put it back and judge the version from it.
func TestInstallPSRecoversAnInterruptedSwap(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in helper is a shell script")
	}
	eachPS(t, func(t *testing.T, shell string, f *fixture) {
		dir := filepath.Join(t.TempDir(), "bin")
		os.MkdirAll(dir, 0o755)
		newer := "#!/bin/sh\necho 'af-ssh-helper 9.0.0'\n"
		os.WriteFile(filepath.Join(dir, "af-ssh-helper.exe.old"), []byte(newer), 0o755)
		r := runInstallPS(t, shell, f, "file", f.Channel, "AF_SSH_HELPER_DIR="+dir)
		if r.err == nil || !strings.Contains(r.out, "newer than") {
			t.Fatalf("an older version replaced the one left in .old:\n%s", r.out)
		}
		if b, _ := os.ReadFile(filepath.Join(dir, "af-ssh-helper.exe")); string(b) != newer {
			t.Errorf("the .old helper was not put back: %q", b)
		}
	})
}

// A failing helper that prints a version is not a known version.
func TestInstallPSRequiresAStrictVersionAnswer(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in helper is a shell script")
	}
	eachPS(t, func(t *testing.T, shell string, f *fixture) {
		dir := filepath.Join(t.TempDir(), "bin")
		os.MkdirAll(dir, 0o755)
		for _, body := range []string{
			"#!/bin/sh\necho 'af-ssh-helper 9.9.9'\nexit 1\n",
			"#!/bin/sh\necho 'other-tool 9.9.9'\n",
		} {
			os.WriteFile(filepath.Join(dir, "af-ssh-helper.exe"), []byte(body), 0o755)
			r := runInstallPS(t, shell, f, "file", f.Channel, "AF_SSH_HELPER_DIR="+dir)
			if r.err == nil || !strings.Contains(r.out, "cannot tell") {
				t.Errorf("helper %q counted as a known version:\n%s", body, r.out)
			}
		}
	})
}
