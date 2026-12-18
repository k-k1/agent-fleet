package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const defaultHostName = "af-workspace"

var hostNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// quoteProxyCommand quotes the program path for the shell that runs a ProxyCommand: sh on Unix,
// cmd.exe for OpenSSH for Windows. ssh expands %-tokens in the value first, so a literal % is %%.
func quoteProxyCommand(path, goos string) (string, error) {
	if path == "" || strings.ContainsAny(path, "\r\n\x00") {
		return "", errors.New("the path of this program cannot be written into an ssh config")
	}
	path = strings.ReplaceAll(path, "%", "%%")
	if goos == "windows" {
		if strings.Contains(path, `"`) {
			return "", errors.New("the path of this program contains a quote")
		}
		return `"` + path + `"`, nil
	}
	return `'` + strings.ReplaceAll(path, `'`, `'\''`) + `'`, nil
}

// quoteConfigPath quotes a file name for an ssh_config option, which ssh splits itself:
// double quotes, with \\ and \" as the only escapes. Windows paths use forward slashes, which
// OpenSSH for Windows accepts and which need no escaping at all.
func quoteConfigPath(path, goos string) (string, error) {
	if strings.ContainsAny(path, "\r\n\x00") {
		return "", errors.New("a path with a line break cannot be written into an ssh config")
	}
	path = strings.ReplaceAll(path, "%", "%%")
	if goos == "windows" {
		path = strings.ReplaceAll(path, `\`, "/")
		if strings.Contains(path, `"`) {
			return "", errors.New("a path with a quote cannot be written into an ssh config")
		}
		return `"` + path + `"`, nil
	}
	path = strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(path)
	return `"` + path + `"`, nil
}

func blockMarkers(name string) (begin, end string) {
	return "# >>> af-ssh-helper " + name + " >>>", "# <<< af-ssh-helper " + name + " <<<"
}

// sshBlock renders the managed Host block.
func sshBlock(name, origin, exe, knownHosts, alias, goos string) (string, error) {
	proxy, err := quoteProxyCommand(exe, goos)
	if err != nil {
		return "", err
	}
	kh, err := quoteConfigPath(knownHosts, goos)
	if err != nil {
		return "", err
	}
	if checkOrigin(origin) != nil {
		return "", errors.New("the origin is not usable")
	}
	begin, end := blockMarkers(name)
	return strings.Join([]string{
		begin,
		"Host " + name,
		"  User dev",
		"  ProxyCommand " + proxy + " connect " + origin,
		"  HostKeyAlias " + alias,
		"  UserKnownHostsFile " + kh,
		"  StrictHostKeyChecking yes",
		end,
	}, "\n") + "\n", nil
}

// applySSHBlock puts the block into an ssh config: it replaces the block of the same name in
// place, or appends one. Every other line is returned untouched.
func applySSHBlock(existing, name, block string) (out string, replaced bool, err error) {
	eol := "\n"
	if strings.Contains(existing, "\r\n") {
		eol = "\r\n"
		block = strings.ReplaceAll(block, "\n", eol)
	}
	begin, end := blockMarkers(name)
	lines := strings.SplitAfter(existing, "\n")
	b, e := -1, -1
	for i, l := range lines {
		switch strings.TrimRight(l, "\r\n") {
		case begin:
			if b >= 0 {
				return "", false, fmt.Errorf("the marker %q appears twice; fix the file by hand", begin)
			}
			b = i
		case end:
			if b >= 0 && e < 0 {
				e = i
			}
		}
	}
	if b >= 0 {
		if e < 0 {
			return "", false, fmt.Errorf("the marker %q has no matching end; fix the file by hand", begin)
		}
		return strings.Join(lines[:b], "") + block + strings.Join(lines[e+1:], ""), true, nil
	}
	if existing != "" && !strings.HasSuffix(existing, "\n") {
		existing += eol
	}
	if existing != "" {
		existing += eol
	}
	return existing + block, false, nil
}

// removeSSHBlocks deletes every block this helper manages in an ssh config, and returns how many.
func removeSSHBlocks(path string) (int, error) {
	real, err := filepath.EvalSymlinks(path)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	data, err := os.ReadFile(real)
	if err != nil {
		return 0, err
	}
	var kept []string
	removed, inBlock := 0, false
	for _, l := range strings.SplitAfter(string(data), "\n") {
		t := strings.TrimRight(l, "\r\n")
		switch {
		case !inBlock && strings.HasPrefix(t, "# >>> af-ssh-helper ") && strings.HasSuffix(t, " >>>"):
			inBlock = true
		case inBlock && strings.HasPrefix(t, "# <<< af-ssh-helper ") && strings.HasSuffix(t, " <<<"):
			inBlock = false
			removed++
		case !inBlock:
			kept = append(kept, l)
		}
	}
	if inBlock {
		return 0, errors.New("an af-ssh-helper block has no end marker; fix the file by hand")
	}
	if removed == 0 {
		return 0, nil
	}
	return removed, writeConfigFile(real, strings.TrimRight(strings.Join(kept, ""), "\r\n")+"\n")
}

// writeConfigFile replaces a file atomically, keeping its mode (0600 for a new one).
func writeConfigFile(path, content string) error {
	real := path
	if r, err := filepath.EvalSymlinks(path); err == nil {
		real = r
	}
	mode := os.FileMode(0o600)
	if fi, err := os.Stat(real); err == nil {
		mode = fi.Mode().Perm()
	}
	if err := os.MkdirAll(filepath.Dir(real), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(real), ".af-ssh-helper-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if _, err := tmp.WriteString(content); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, real)
}

func defaultSSHConfigPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".ssh", "config"), nil
}

// cmdConfig prints the OpenSSH Host block, or with --write installs it between marker comments.
func (a *app) cmdConfig(ctx context.Context, args []string) error {
	var write, yes bool
	var name string
	pos, err := parseFlags(args, map[string]*bool{"write": &write, "yes": &yes}, map[string]*string{"name": &name})
	if err != nil {
		return err
	}
	arg, err := oneOrigin(pos)
	if err != nil {
		return err
	}
	origin, err := a.pickOrigin(arg)
	if err != nil {
		return err
	}
	if name == "" {
		name = defaultHostName
	}
	if !hostNameRE.MatchString(name) {
		return failf(exitUsage, "--name must be a plain host alias (letters, digits, . _ -)")
	}
	alias := hostAlias(origin)
	if d, err := a.store.loadDevice(origin); err == nil {
		alias = d.Alias
	}
	block, err := sshBlock(name, origin, a.exe, a.store.knownHostsPath(), alias, a.goos)
	if err != nil {
		return failf(exitFailed, "%v", err)
	}
	if !write {
		fmt.Fprint(a.stdout, block)
		return nil
	}
	path, err := a.sshConfigPath()
	if err != nil {
		return err
	}
	existing, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	out, replaced, err := applySSHBlock(string(existing), name, block)
	if err != nil {
		return failf(exitFailed, "%v", err)
	}
	if out == string(existing) {
		fmt.Fprintf(a.stdout, "%s already has this block; nothing to do.\n", path)
		return nil
	}
	verb := "append this block to"
	if replaced {
		verb = "replace the block of the same name in"
	}
	fmt.Fprintf(a.stdout, "Will %s %s (other lines are not touched):\n\n%s\n", verb, path, block)
	if !yes {
		if !a.interactive {
			return failf(exitUsage, "not writing without confirmation; run it in a terminal, or add --yes")
		}
		fmt.Fprint(a.stdout, "Write it? [y/N] ")
		line, _ := bufio.NewReader(a.stdin).ReadString('\n')
		if s := strings.ToLower(strings.TrimSpace(line)); s != "y" && s != "yes" {
			return failf(exitFailed, "not written")
		}
	}
	if err := writeConfigFile(path, out); err != nil {
		return err
	}
	fmt.Fprintf(a.stdout, "Wrote %s. Try: ssh %s\n", path, name)
	if d, err := a.store.loadDevice(origin); err == nil {
		if _, has, _ := a.store.pinned(d.Alias); !has {
			fmt.Fprintf(a.stderr, "note: no host key is pinned yet; run: af-ssh-helper trust %s\n", origin)
		}
	}
	return nil
}
