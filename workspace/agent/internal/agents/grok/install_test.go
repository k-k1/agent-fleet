package grok

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/installx"
)

func TestInstallBinaryChecksDigestAndVersionBeforeReplacing(t *testing.T) {
	dir := t.TempDir()
	stage := filepath.Join(dir, "stage")
	if err := os.Mkdir(stage, 0o700); err != nil {
		t.Fatal(err)
	}
	local := filepath.Join(dir, "grok")
	if err := os.WriteFile(local, []byte("current"), 0o755); err != nil {
		t.Fatal(err)
	}
	candidate := []byte("#!/bin/sh\nprintf '%s\\n' 'grok 2.0.21 (abcdefgh, public 1.0.112) [unified]'\n")
	fetch := func(dst string) error { return os.WriteFile(dst, candidate, 0o600) }
	digest := fmt.Sprintf("%x", sha256.Sum256(candidate))
	for _, check := range []struct{ version, digest string }{
		{"2.0.21", strings.Repeat("0", 64)},
		{"2.0.20", digest},
	} {
		if err := installBinary(stage, local, check.version, check.digest, fetch); err == nil {
			t.Fatal("an unverified candidate replaced the installed CLI")
		}
		if data, err := os.ReadFile(local); err != nil || string(data) != "current" {
			t.Fatalf("installed binary changed on failure: %q, %v", data, err)
		}
	}
	if err := installBinary(stage, local, "2.0.21", digest, fetch); err != nil {
		t.Fatal(err)
	}
	if version := installedVersion(local); version != "2.0.21" {
		t.Fatalf("installed version = %q", version)
	}
	for _, other := range []string{"agent", "gork", "agent-host", "cursor-agent"} {
		if _, err := os.Lstat(filepath.Join(dir, other)); !os.IsNotExist(err) {
			t.Fatalf("install created or touched %q", other)
		}
	}
}

func TestPinnedBinaryChecksBytesWithoutExecuting(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "grok")
	marker := filepath.Join(dir, "ran")
	// An executable can report the pinned version regardless of its contents.
	data := []byte("#!/bin/sh\ntouch \"$(dirname \"$0\")/ran\"\nprintf '%s\\n' 'grok 2.0.21 (abcdefgh, public 1.0.112) [unified]'\n")
	if err := os.WriteFile(binary, data, 0o700); err != nil {
		t.Fatal(err)
	}
	if isPinnedBinary(binary, strings.Repeat("0", 64)) {
		t.Fatal("accepted an executable with the wrong digest")
	}
	if !isPinnedBinary(binary, fmt.Sprintf("%x", sha256.Sum256(data))) {
		t.Fatal("rejected an executable with the pinned digest")
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("checking the binary ran it: %v", err)
	}
}

// fakeCLI is a grok that only answers --version with line.
func fakeCLI(line string) []byte {
	return []byte("#!/bin/sh\nprintf '%s\\n' '" + line + "'\n")
}

// installFixture points HOME, PATH and the image pins at a temporary workspace
// pinned to 2.0.25, whose curl "downloads" the returned candidate.
func installFixture(t *testing.T) (local string, candidate []byte) {
	t.Helper()
	home := t.TempDir()
	bin := filepath.Join(home, ".local", "bin")
	tools := filepath.Join(home, "tools")
	for _, dir := range []string{bin, tools} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	t.Setenv("GROK_HOME", filepath.Join(home, ".grok"))
	t.Setenv("AGENT_GROK_BIN", "")
	t.Setenv("PATH", bin+":"+tools+":/usr/bin:/bin")

	candidate = fakeCLI("grok 2.0.25 (abcdefgh, public 1.0.112) [unified]")
	source := filepath.Join(home, "candidate")
	if err := os.WriteFile(source, candidate, 0o600); err != nil {
		t.Fatal(err)
	}
	curl := "#!/bin/sh\nwhile [ \"$1\" != -o ]; do shift; done\ncp '" + source + "' \"$2\"\n"
	if err := os.WriteFile(filepath.Join(tools, "curl"), []byte(curl), 0o755); err != nil {
		t.Fatal(err)
	}

	digest := fmt.Sprintf("%x", sha256.Sum256(candidate))
	pins := filepath.Join(home, "versions.json")
	data := `{"grok":"2.0.25","grok_sha256":"` + digest + `"}`
	if err := os.WriteFile(pins, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	previous := installx.BuildPinsPath
	installx.BuildPinsPath = pins
	t.Cleanup(func() { installx.BuildPinsPath = previous })
	return filepath.Join(bin, "grok"), candidate
}

func TestCheckReportsOnlyAKnownMismatch(t *testing.T) {
	local, candidate := installFixture(t)
	if got, want := check(), (cliState{pin: "2.0.25"}); got != want {
		t.Fatalf("missing CLI = %+v, want %+v", got, want)
	}
	for _, c := range []struct {
		name   string
		binary []byte
		want   cliState
	}{
		{"current", candidate, cliState{installed: true, version: "2.0.25", pin: "2.0.25"}},
		{"stale", fakeCLI("grok 2.0.21 (abcdefgh, public 1.0.112) [unified]"),
			cliState{installed: true, version: "2.0.21", pin: "2.0.25", updateAvailable: true}},
		{"unrecognised", fakeCLI("grok 1.0.112"), cliState{installed: true, pin: "2.0.25"}},
	} {
		if err := os.WriteFile(local, c.binary, 0o755); err != nil {
			t.Fatal(err)
		}
		if got := check(); got != c.want {
			t.Errorf("%s CLI = %+v, want %+v", c.name, got, c.want)
		}
	}

	// Install replaces only the home copy: offer it for another stale copy only
	// when the home one would then run instead.
	home := os.Getenv("HOME")
	stale := fakeCLI("grok 2.0.21 (abcdefgh, public 1.0.112) [unified]")
	other := filepath.Join(home, "tools", "grok")
	if err := os.WriteFile(other, stale, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(local); err != nil {
		t.Fatal(err)
	}
	if got := check(); !got.updateAvailable {
		t.Errorf("stale copy behind the home directory = %+v, want an update", got)
	}
	t.Setenv("PATH", filepath.Dir(other)+":"+os.Getenv("PATH"))
	if got := check(); got.updateAvailable || got.version != "2.0.21" {
		t.Errorf("stale copy ahead of the home directory = %+v, want no update", got)
	}
	t.Setenv("PATH", filepath.Dir(local)+":"+os.Getenv("PATH"))
	t.Setenv("AGENT_GROK_BIN", other)
	if got := check(); got.updateAvailable {
		t.Errorf("AGENT_GROK_BIN elsewhere = %+v, want no update", got)
	}
	t.Setenv("AGENT_GROK_BIN", "")

	// Install refuses a pin without a digest, so no update may be offered for it.
	if err := os.WriteFile(local, fakeCLI("grok 2.0.21 (abcdefgh, public 1.0.112) [unified]"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(installx.BuildPinsPath, []byte(`{"grok":"2.0.25"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := check(); got.updateAvailable {
		t.Fatalf("offered an update Install would refuse: %+v", got)
	}
}

func TestInstallUpdatesAStaleHomeCopyAndKeepsTheSignIn(t *testing.T) {
	local, _ := installFixture(t)
	if err := os.WriteFile(local, fakeCLI("grok 2.0.21 (abcdefgh, public 1.0.112) [unified]"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(Home(), 0o700); err != nil {
		t.Fatal(err)
	}
	signIn := filepath.Join(Home(), "auth.json")
	if err := os.WriteFile(signIn, []byte("stored sign-in"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := Install(); err != nil {
		t.Fatal(err)
	}
	if got, want := check(), (cliState{installed: true, version: "2.0.25", pin: "2.0.25"}); got != want {
		t.Fatalf("after the update = %+v, want %+v", got, want)
	}
	if data, err := os.ReadFile(signIn); err != nil || string(data) != "stored sign-in" {
		t.Fatalf("the update changed the sign-in: %q, %v", data, err)
	}
}
