package installx

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"

	"github.com/pelletier/go-toml/v2"
)

// The installer is versioned separately from the compiler and runs only on member request.
const rustupVersion = "1.29.3"

func rustDistribution() (triple, checksum string) {
	switch runtime.GOARCH {
	case "amd64":
		return "x86_64-unknown-linux-gnu", "b1c8cb14e30889e7e2999e6b69e62d9e9b9ffc0f4df8180564d306d9680e6c55"
	case "arm64":
		return "aarch64-unknown-linux-gnu", "9f608c142e0e38a78957d0661ba1dfaf0b6fb37184cfaa4b9a0aa57af6184282"
	default:
		return "", ""
	}
}

// RustReady reports whether the pinned toolchain is installed and active by default.
func RustReady(home, version string) bool {
	triple, _ := rustDistribution()
	if version == "" || triple == "" {
		return false
	}
	target := version + "-" + triple
	rustupHome := filepath.Join(home, ".rustup")
	cargoBin := filepath.Join(home, ".cargo", "bin")
	bin := filepath.Join(rustupHome, "toolchains", target, "bin")
	for _, name := range []string{"rustc", "cargo"} {
		if !FileExecutable(filepath.Join(bin, name)) || !FileExecutable(filepath.Join(cargoBin, name)) {
			return false
		}
	}
	var settings struct {
		Default string `toml:"default_toolchain"`
	}
	data, err := os.ReadFile(filepath.Join(rustupHome, "settings.toml"))
	return err == nil && toml.Unmarshal(data, &settings) == nil && settings.Default == target
}

// InstallRust installs and activates version in the member's rustup home.
func InstallRust(ctx context.Context, home, stage, version string) error {
	triple, checksum := rustDistribution()
	if triple == "" {
		return fmt.Errorf("Rust is unavailable on %s", runtime.GOARCH)
	}
	cargoHome := filepath.Join(home, ".cargo")
	rustup := filepath.Join(cargoHome, "bin", "rustup")
	run := func(path string, args ...string) error {
		cmd := exec.CommandContext(ctx, path, args...)
		cmd.Dir = stage
		cmd.Env = append(os.Environ(),
			"CARGO_HOME="+cargoHome, "RUSTUP_HOME="+filepath.Join(home, ".rustup"),
			"RUSTUP_DIST_SERVER=https://static.rust-lang.org", "RUSTUP_UPDATE_ROOT=https://static.rust-lang.org/rustup")
		cmd.Stderr = os.Stderr
		return cmd.Run()
	}
	if !FileExecutable(rustup) || !FileExecutable(filepath.Join(cargoHome, "bin", "rustc")) ||
		!FileExecutable(filepath.Join(cargoHome, "bin", "cargo")) {
		init := filepath.Join(stage, "rustup-init")
		url := fmt.Sprintf("https://static.rust-lang.org/rustup/archive/%s/%s/rustup-init", rustupVersion, triple)
		if err := run("curl", "-fsSL", "--proto", "=https", "--proto-redir", "=https",
			"--retry", "3", "--connect-timeout", "15", "-o", init, url); err != nil {
			return fmt.Errorf("download rustup: %w", err)
		}
		if err := VerifySha256(init, checksum); err != nil {
			return err
		}
		if err := os.Chmod(init, 0o700); err != nil {
			return err
		}
		if err := run(init, "-y", "--no-modify-path", "--default-host", triple, "--default-toolchain", "none"); err != nil {
			return fmt.Errorf("install rustup: %w", err)
		}
	}
	// Resolve the explicit host so a reused home can keep toolchains for other architectures.
	target := version + "-" + triple
	if err := run(rustup, "toolchain", "install", target, "--profile", "minimal",
		"--component", "rustfmt", "--component", "clippy", "--no-self-update"); err != nil {
		return fmt.Errorf("install Rust %s: %w", version, err)
	}
	if err := run(rustup, "default", target); err != nil {
		return fmt.Errorf("activate Rust %s: %w", version, err)
	}
	if !RustReady(home, version) {
		return fmt.Errorf("Rust %s could not be resolved as the default toolchain", version)
	}
	return nil
}
