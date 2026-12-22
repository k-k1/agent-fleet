package grok

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/cloudlogin"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/installx"
)

var (
	versionLine   = regexp.MustCompile(`^grok ([0-9]+\.[0-9]+\.[0-9]+) [^\n]*\[unified\]`)
	pinnedVersion = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`)
	pinnedDigest  = regexp.MustCompile(`^[a-f0-9]{64}$`)
)

// RunInstall is the explicit installation entry point for lean Workspaces.
func RunInstall(args []string) {
	if len(args) != 0 {
		fmt.Fprintln(os.Stderr, "usage: workspace-agent install-grok")
		os.Exit(2)
	}
	if err := Install(); err != nil {
		fmt.Fprintln(os.Stderr, "[install-grok]", err)
		os.Exit(1)
	}
}

// installed reports whether the workspace can launch Grok Build.
func installed() bool {
	_, err := exec.LookPath(bin())
	return err == nil
}

// cliState is what Settings shows about the CLI a launch would run.
type cliState struct {
	installed       bool
	version         string // "" when the CLI does not report a unified version
	pin             string
	updateAvailable bool
}

// check looks at the grok on PATH, not only the home copy: that is the one a
// session starts, and a home copy shadows a newer one baked into the image.
func check() cliState {
	pins := installx.ReadBuildPins()
	found := cliState{pin: pins["grok"]}
	path, err := exec.LookPath(bin())
	if err != nil {
		return found
	}
	found.installed = true
	found.version = installedVersion(path)
	// An unreadable version, or a pin Install would refuse, must not offer an update.
	found.updateAvailable = found.version != "" && found.version != found.pin &&
		installablePin(found.pin, pins["grok_sha256"]) && homeCopyWouldRun(path)
	return found
}

// homeCopyWouldRun reports whether the copy Install writes is, or would become,
// the one a session starts. An update offered otherwise would never clear.
func homeCopyWouldRun(path string) bool {
	dir := installx.LocalBin()
	if path == filepath.Join(dir, "grok") {
		return true
	}
	if bin() != "grok" { // AGENT_GROK_BIN names another file
		return false
	}
	for _, entry := range filepath.SplitList(os.Getenv("PATH")) {
		switch filepath.Clean(entry) {
		case dir:
			return true
		case filepath.Dir(path):
			return false
		}
	}
	return false
}

func installablePin(version, digest string) bool {
	return pinnedVersion.MatchString(version) && pinnedDigest.MatchString(digest)
}

// Install writes only ~/.local/bin/grok. The vendor installer creates additional
// aliases that can shadow the separate Cursor CLI.
func Install() error {
	pins := installx.ReadBuildPins()
	version, digest := pins["grok"], pins["grok_sha256"]
	if !installablePin(version, digest) {
		return fmt.Errorf("Grok Build のバージョンまたはチェックサムが versions.json にありません")
	}
	var asset string
	switch runtime.GOARCH {
	case "amd64":
		asset = "linux-x86_64"
	case "arm64":
		asset = "linux-aarch64"
	default:
		return fmt.Errorf("unsupported Grok architecture: %s", runtime.GOARCH)
	}
	dir := installx.LocalBin()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(dir, ".grok-install.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := cloudlogin.FlockEx(lock, nil, time.Now().Add(12*time.Minute)); err != nil {
		return err
	}
	local := filepath.Join(dir, "grok")
	if isPinnedBinary(local, digest) {
		return nil
	}
	if current, err := exec.LookPath("grok"); err == nil && current != local && isPinnedBinary(current, digest) {
		return nil
	}
	stage := filepath.Join(dir, ".grok-install")
	if err := os.RemoveAll(stage); err != nil {
		return err
	}
	if err := os.Mkdir(stage, 0o700); err != nil {
		return err
	}
	defer os.RemoveAll(stage)

	fmt.Fprintf(os.Stderr, "[install-grok] downloading Grok Build %s (%s) ...\n", version, asset)
	return installBinary(stage, local, version, digest, func(dst string) error {
		url := "https://x.ai/cli/unified/agent-host-" + version + "-" + asset
		return installx.RunCmd("curl", "-fsSL", "--retry", "3", "--retry-delay", "2",
			"--retry-all-errors", "--connect-timeout", "15", "--max-time", "180", "-o", dst, url)
	})
}

func isPinnedBinary(path, digest string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0 &&
		installx.VerifySha256(path, digest) == nil
}

func installBinary(stage, local, version, digest string, fetch func(string) error) error {
	binary := filepath.Join(stage, "grok")
	if err := fetch(binary); err != nil {
		return err
	}
	if err := installx.VerifySha256(binary, digest); err != nil {
		return err
	}
	if err := os.Chmod(binary, 0o755); err != nil {
		return err
	}
	if got := installedVersion(binary); got != version {
		return fmt.Errorf("Grok version = %q, expected %q", got, version)
	}
	return os.Rename(binary, local)
}

func installedVersion(binary string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, disableAutoUpdate, "--version")
	cmd.Env = cliEnv(Home())
	output, err := cmd.Output()
	if err != nil {
		return ""
	}
	if match := versionLine.FindSubmatch(output); match != nil {
		return string(match[1])
	}
	return ""
}
