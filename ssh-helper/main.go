// Command af-ssh-helper is the Workspace SSH helper for Agent Fleet (ADR 0152): it signs the
// member in, keeps the device key and the Workspace's host key, and is the OpenSSH ProxyCommand
// that relays the SSH byte stream to the Workspace through the Control Plane.
//
// `connect` is a ProxyCommand: stdout carries SSH protocol bytes only, and on success stderr
// stays empty, because some clients merge stderr into the transport.
//
// `ws <url>` and `tcp <host:port>` are hidden test-only relays without sign-in (testpath.go), used
// by workspace/agent/internal/sshx and scripts/workspace-ssh-reference; they are not usage text.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
)

const usage = `usage: af-ssh-helper <command>

  login <origin> [--tenant T]  sign in through the browser and register this device;
                               --tenant adds a device for another tenant of the same address
  connect <origin> [--tenant T --membership ID]
                               the OpenSSH ProxyCommand (not for typing)
  trust [origin] [--tenant T] [--replace FINGERPRINT]
                               pin the Workspace's host key
  logout [origin] [--tenant T] [--fingerprint FP] [--local]
                               revoke a device; --local deletes the key without the server
  config [origin] [--tenant T] [--name N] [--write [--yes]]
                               print or install the ~/.ssh/config block
  update [--check]             replace this binary with the newest release
  uninstall [--keep-known-hosts]
                               revoke every device and remove the helper's files
  version                      print the version

origin is your Agent Fleet address, such as https://af.example.com; T is a tenant's short name
`

func main() {
	removeStaleBinary()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(runMain(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func runMain(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	a, err := newApp(stdin, stdout, stderr)
	if err != nil {
		fmt.Fprintln(stderr, "af-ssh-helper:", err)
		return exitFailed
	}
	return a.run(ctx, args)
}

// run dispatches one command and maps its error to an exit code.
func (a *app) run(ctx context.Context, args []string) int {
	if len(args) == 0 {
		fmt.Fprint(a.stderr, usage)
		return exitUsage
	}
	var err error
	a.args = args
	rest := args[1:]
	switch args[0] {
	case "login":
		err = a.cmdLogin(ctx, rest)
	case "connect":
		err = a.cmdConnect(ctx, rest)
	case "trust":
		err = a.cmdTrust(ctx, rest)
	case "logout":
		err = a.cmdLogout(ctx, rest)
	case "config":
		err = a.cmdConfig(ctx, rest)
	case "update":
		err = a.cmdUpdate(ctx, rest)
	case "uninstall":
		err = a.cmdUninstall(ctx, rest)
	case "ws": // hidden: test path, see testpath.go
		err = a.cmdTestWS(ctx, rest)
	case "tcp": // hidden: test path, see testpath.go
		err = a.cmdTestTCP(ctx, rest)
	case "version", "--version", "-version":
		err = a.cmdVersion(rest)
	case "help", "--help", "-h":
		fmt.Fprint(a.stdout, usage)
	default:
		fmt.Fprint(a.stderr, usage)
		return exitUsage
	}
	return a.finish(args[0], err)
}

func (a *app) finish(cmd string, err error) int {
	// The newest-version hint never rides on a connect that worked: its stderr must stay empty. It
	// comes after an error, so the reason is read first.
	if (cmd != "connect" && cmd != "ws" && cmd != "tcp" && cmd != "version") || err != nil {
		defer a.notice()
	}
	if err == nil {
		return exitOK
	}
	if ee, ok := err.(*exitError); ok {
		if ee.msg != "" {
			fmt.Fprintln(a.stderr, "af-ssh-helper:", withShellNote(ee.msg))
		}
		return ee.code
	}
	fmt.Fprintln(a.stderr, "af-ssh-helper:", err)
	return exitFailed
}

// parseFlags splits args into positional ones and known flags, so that a flag may come before or
// after the origin. bools are switches; anything else starting with '-' is a usage error.
func parseFlags(args []string, bools map[string]*bool, strs map[string]*string) ([]string, error) {
	var pos []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			pos = append(pos, arg)
			continue
		}
		name, val, hasVal := strings.Cut(strings.TrimLeft(arg, "-"), "=")
		if b, ok := bools[name]; ok && !hasVal {
			*b = true
			continue
		}
		if s, ok := strs[name]; ok {
			if !hasVal {
				if i+1 >= len(args) {
					return nil, failf(exitUsage, "--%s needs a value", name)
				}
				i++
				val = args[i]
			}
			*s = val
			continue
		}
		return nil, failf(exitUsage, "unknown option %s", arg)
	}
	return pos, nil
}

func oneOrigin(pos []string) (string, error) {
	switch len(pos) {
	case 0:
		return "", nil
	case 1:
		return pos[0], nil
	}
	return "", failf(exitUsage, "expected at most one address, got %d", len(pos))
}

func absResolved(p string) (string, error) {
	p, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(p)
}

func dirJoin(elem ...string) string { return filepath.Join(elem...) }

func osHostname() string {
	h, err := os.Hostname()
	if err != nil {
		return ""
	}
	return h
}

// cmdVersion prints the version. With --json it prints the build-time values, for the release
// job to check what was compiled in: one line, exactly these three keys in this order, the values
// as -X set them (the AF_SSH_HELPER_UPDATE_URL override is not applied), nothing on stderr.
func (a *app) cmdVersion(args []string) error {
	switch {
	case len(args) == 0:
		fmt.Fprintf(a.stdout, "af-ssh-helper %s (%s/%s)\n", a.version, a.goos, a.goarch)
	case len(args) == 1 && args[0] == "--json":
		out, err := json.Marshal(struct {
			Version    string `json:"version"`
			ReleaseKey string `json:"releaseKey"`
			UpdateURL  string `json:"updateURL"`
		}{a.version, a.releaseKey, a.builtURL})
		if err != nil {
			return err
		}
		fmt.Fprintf(a.stdout, "%s\n", out)
	default:
		return a.usageError("version [--json]")
	}
	return nil
}
