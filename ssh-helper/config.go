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

// sshBlock renders the managed Host block. Every value that ends up in a shell or in ssh's own
// argument splitting is quoted for it, the origin included. The block pins the trust decision to
// the helper's file: one known_hosts for both the user and the global list, the registered key
// only, and no other source of host keys (DNS, updates from the server).
func sshBlock(name, origin, exe, knownHosts, keyFile, alias, goos string) (string, error) {
	proxy, err := quoteProxyCommand(exe, goos)
	if err != nil {
		return "", err
	}
	arg, err := quoteProxyCommand(origin, goos)
	if err != nil {
		return "", err
	}
	kh, err := quoteConfigPath(knownHosts, goos)
	if err != nil {
		return "", err
	}
	id, err := quoteConfigPath(keyFile, goos)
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
		"  ProxyCommand " + proxy + " connect " + arg,
		"  IdentityFile " + id,
		"  IdentitiesOnly yes",
		"  HostKeyAlias " + alias,
		"  UserKnownHostsFile " + kh,
		"  GlobalKnownHostsFile " + kh,
		"  StrictHostKeyChecking yes",
		"  UpdateHostKeys no",
		"  VerifyHostKeyDNS no",
		"  CheckHostIP no",
		"  KnownHostsCommand none",
		// Back to every host: lines the file had before any Host or Match belong to all hosts,
		// and must not fall under this block.
		"Host *",
		end,
	}, "\n") + "\n", nil
}

// blockSpan is one managed block in an ssh config: line indexes of its markers.
type blockSpan struct {
	name       string
	begin, end int
}

// findBlocks locates the managed blocks. Markers must pair exactly (same name, no nesting); any
// other arrangement is an error, so a damaged file is never edited around its damage.
func findBlocks(lines []string) ([]blockSpan, error) {
	var out []blockSpan
	open := -1
	openName := ""
	for i, l := range lines {
		t := strings.TrimRight(l, "\r\n")
		if n, ok := cutMarker(t, "# >>> af-ssh-helper ", " >>>"); ok {
			if open >= 0 {
				return nil, fmt.Errorf("the marker of block %q at line %d is not closed before the next begins; fix the file by hand", openName, open+1)
			}
			open, openName = i, n
		} else if n, ok := cutMarker(t, "# <<< af-ssh-helper ", " <<<"); ok {
			if open < 0 || n != openName {
				return nil, fmt.Errorf("the end marker at line %d does not match an open block; fix the file by hand", i+1)
			}
			out = append(out, blockSpan{name: n, begin: open, end: i})
			open = -1
		}
	}
	if open >= 0 {
		return nil, fmt.Errorf("the block %q at line %d has no end marker; fix the file by hand", openName, open+1)
	}
	return out, nil
}

func cutMarker(t, prefix, suffix string) (string, bool) {
	if !strings.HasPrefix(t, prefix) || !strings.HasSuffix(t, suffix) || len(t) <= len(prefix)+len(suffix) {
		return "", false
	}
	return t[len(prefix) : len(t)-len(suffix)], true
}

// withoutSpans drops the given blocks, and the one blank line that separated each from what
// follows.
func withoutSpans(lines []string, spans []blockSpan) []string {
	drop := map[int]bool{}
	for _, sp := range spans {
		for i := sp.begin; i <= sp.end; i++ {
			drop[i] = true
		}
		if sp.end+1 < len(lines) && strings.TrimRight(lines[sp.end+1], "\r\n") == "" {
			drop[sp.end+1] = true
		}
	}
	var out []string
	for i, l := range lines {
		if !drop[i] {
			out = append(out, l)
		}
	}
	return out
}

// applySSHBlock puts the block at the very top of an ssh config, replacing a block of the same
// name wherever it was. ssh takes the first value it finds for an option, so a block placed last
// would lose to an earlier "Host *" (StrictHostKeyChecking no, say); at the top it wins. Every
// other line is returned untouched, in order.
func applySSHBlock(existing, name, block string) (out string, replaced bool, err error) {
	eol := "\n"
	if strings.Contains(existing, "\r\n") {
		eol = "\r\n"
		block = strings.ReplaceAll(block, "\n", eol)
	}
	lines := strings.SplitAfter(existing, "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	spans, err := findBlocks(lines)
	if err != nil {
		return "", false, err
	}
	var mine []blockSpan
	for _, sp := range spans {
		if sp.name == name {
			mine = append(mine, sp)
		}
	}
	if len(mine) > 1 {
		return "", false, fmt.Errorf("the block %q appears twice; fix the file by hand", name)
	}
	rest := strings.Join(withoutSpans(lines, mine), "")
	if rest != "" && !strings.HasSuffix(rest, "\n") {
		rest += eol
	}
	if rest != "" {
		return block + eol + rest, len(mine) == 1, nil
	}
	return block, len(mine) == 1, nil
}

// removeSSHBlocks deletes every block this helper manages in an ssh config, and returns how many.
// A file whose markers do not pair is left alone.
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
	lines := strings.SplitAfter(string(data), "\n")
	spans, err := findBlocks(lines)
	if err != nil {
		return 0, err
	}
	if len(spans) == 0 {
		return 0, nil
	}
	return len(spans), writeIfUnchanged(real, string(data), strings.Join(withoutSpans(lines, spans), ""))
}

// writeIfUnchanged writes content only if the file still holds what the decision was made from:
// an edit made in between (an editor, another tool) is not overwritten.
func writeIfUnchanged(path, expected, content string) error {
	cur, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if string(cur) != expected {
		return errors.New("the file changed while this command was working; nothing was written, run it again")
	}
	return writeConfigFile(path, content)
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
	block, err := sshBlock(name, origin, a.exe, a.store.knownHostsPath(), filepath.Join(a.store.originDir(origin), "key"), alias, a.goos)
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
	verb := "add this block at the top of"
	if replaced {
		verb = "replace the block of the same name, moving it to the top of"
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
	if err := writeIfUnchanged(path, string(existing), out); err != nil {
		return failf(exitFailed, "%v", err)
	}
	fmt.Fprintf(a.stdout, "Wrote %s. Try: ssh %s\n", path, name)
	if d, err := a.store.loadDevice(origin); err == nil {
		if _, has, _ := a.store.pinned(d.Alias); !has {
			fmt.Fprintf(a.stderr, "note: no host key is pinned yet; run: af-ssh-helper trust %s\n", origin)
		}
	}
	return nil
}
