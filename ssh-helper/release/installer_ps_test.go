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

// The PowerShell installer runs on Windows (PowerShell 5.1 and 7) and, for the logic that
// does not depend on the OS, on Linux under pwsh. Windows PowerShell only trusts the
// Windows certificate store, so the test certificate is added to it for the test.

func winName() string {
	arch := "amd64"
	if runtime.GOARCH == "arm64" {
		arch = "arm64"
	}
	return FileName(testVersion, "windows", arch)
}

func psShells(t *testing.T) []string {
	t.Helper()
	var shells []string
	for _, n := range []string{"pwsh", "powershell"} {
		if p, err := exec.LookPath(n); err == nil {
			shells = append(shells, p)
		}
	}
	if len(shells) == 0 {
		if os.Getenv("AF_REQUIRE_INSTALLER_TESTS") != "" {
			t.Fatal("pwsh is required in CI")
		}
		t.Skip("no PowerShell")
	}
	needTool(t, "ssh-keygen")
	return shells
}

func trustCert(t *testing.T, f *fixture) {
	if runtime.GOOS != "windows" {
		return
	}
	cert := f.srv.Certificate()
	if out, err := exec.Command("certutil", "-addstore", "-f", "Root", f.caFile).CombinedOutput(); err != nil {
		t.Fatalf("certutil: %v\n%s", err, out)
	}
	t.Cleanup(func() {
		exec.Command("certutil", "-delstore", "Root", cert.SerialNumber.Text(16)).Run()
	})
}

// runInstallPS runs the stamped installer with one shell. mode is "file" (-File) or
// "scriptblock" (the documented one-liner form, which is how -AddToPath is passed).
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
	if mode == "file" {
		args = append(args, "-File", file)
	} else {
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
		"SSL_CERT_FILE="+f.caFile)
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
			if err != nil || !bytes.Equal(got, f.files["/ch/"+winName()]) {
				t.Fatalf("%s: installed file is not the windows build (%v)", mode, err)
			}
			if es, _ := os.ReadDir(r.dir); len(es) != 1 {
				t.Errorf("expected only the helper in %s, got %v", r.dir, es)
			}
			for _, want := range []string{"installing for windows/", "checking the signature", "af-ssh-helper login"} {
				if !strings.Contains(r.out, want) {
					t.Errorf("output lacks %q:\n%s", want, r.out)
				}
			}
		}
		// Upgrade over an existing file.
		old := filepath.Join(t.TempDir(), "bin")
		os.MkdirAll(old, 0o755)
		os.WriteFile(filepath.Join(old, "af-ssh-helper.exe"), []byte("old"), 0o755)
		r := runInstallPS(t, shell, f, "file", f.Channel, "AF_SSH_HELPER_DIR="+old)
		if got, _ := os.ReadFile(filepath.Join(old, "af-ssh-helper.exe")); r.err != nil || !bytes.Equal(got, f.files["/ch/"+winName()]) {
			t.Fatalf("upgrade failed: %v\n%s", r.err, r.out)
		}
		if es, _ := os.ReadDir(old); len(es) != 1 {
			t.Errorf("leftovers after upgrade: %v", es)
		}
	})
}

func TestInstallPSRefusals(t *testing.T) {
	eachPS(t, func(t *testing.T, shell string, f *fixture) {
		key := "/ch/" + winName()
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
