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
	"time"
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
	return sshBlockFor(name, origin, exe, knownHosts, keyFile, alias, goos, "", "")
}

// sshBlockFor is sshBlock for a device that has a label: its ProxyCommand names the tenant (the
// slug the device was created under) and the membership. Both are local lookup keys that
// `connect` checks against its store before it signs; neither is sent to the server.
func sshBlockFor(name, origin, exe, knownHosts, keyFile, alias, goos, tenant, membership string) (string, error) {
	proxy, err := quoteProxyCommand(exe, goos)
	if err != nil {
		return "", err
	}
	arg, err := quoteProxyCommand(origin, goos)
	if err != nil {
		return "", err
	}
	proxyTail := ""
	if tenant != "" {
		t, err := quoteProxyCommand(tenant, goos)
		if err != nil {
			return "", err
		}
		m, err := quoteProxyCommand(membership, goos)
		if err != nil {
			return "", err
		}
		proxyTail = " --tenant " + t + " --membership " + m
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
		"  ProxyCommand " + proxy + " connect " + arg + proxyTail,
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

// proxyTarget is what a managed block's ProxyCommand points at.
type proxyTarget struct {
	origin, slug, membership string
	primary                  bool // the target is the address's primary device (for a new block)
}

// splitQuoted splits a ProxyCommand the way the quoting of this helper writes it: single quotes
// on Unix (with '\” for a quote inside), double quotes on Windows, %% for a literal %.
func splitQuoted(s string) ([]string, bool) {
	var out []string
	var cur strings.Builder
	in := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\'':
			j := strings.IndexByte(s[i+1:], '\'')
			if j < 0 {
				return nil, false
			}
			cur.WriteString(s[i+1 : i+1+j])
			i += j + 1
			in = true
		case c == '"':
			j := strings.IndexByte(s[i+1:], '"')
			if j < 0 {
				return nil, false
			}
			cur.WriteString(s[i+1 : i+1+j])
			i += j + 1
			in = true
		case c == '\\' && i+1 < len(s) && s[i+1] == '\'':
			cur.WriteByte('\'')
			i++
			in = true
		case c == ' ' || c == '\t':
			if in {
				out = append(out, strings.ReplaceAll(cur.String(), "%%", "%"))
				cur.Reset()
				in = false
			}
		default:
			cur.WriteByte(c)
			in = true
		}
	}
	if in {
		out = append(out, strings.ReplaceAll(cur.String(), "%%", "%"))
	}
	return out, true
}

// existingTarget reads what the managed block called name in an ssh config points at. found: there
// is such a block; ok: its ProxyCommand could be read.
func existingTarget(existing, name string) (t proxyTarget, found, ok bool) {
	lines := strings.SplitAfter(existing, "\n")
	spans, err := findBlocks(lines)
	if err != nil {
		return proxyTarget{}, false, false
	}
	for _, sp := range spans {
		if sp.name != name {
			continue
		}
		for _, l := range lines[sp.begin : sp.end+1] {
			rest, has := strings.CutPrefix(strings.TrimSpace(l), "ProxyCommand ")
			if !has {
				continue
			}
			toks, good := splitQuoted(rest)
			at := -1
			for i, tk := range toks {
				if tk == "connect" {
					at = i
					break
				}
			}
			if !good || at < 0 || at+1 >= len(toks) {
				return proxyTarget{}, true, false
			}
			t.origin = toks[at+1]
			if checkOrigin(t.origin) != nil {
				return proxyTarget{}, true, false
			}
			// The rest is exactly what this helper writes: --tenant <slug> and --membership <id>, each
			// at most once, each with a value of the right shape. Anything else is a block this helper
			// cannot read (a hand edit), and says so rather than guessing.
			tail := toks[at+2:]
			if len(tail)%2 != 0 {
				return proxyTarget{}, true, false
			}
			for i := 0; i < len(tail); i += 2 {
				switch {
				case tail[i] == "--tenant" && t.slug == "" && slugRE.MatchString(tail[i+1]):
					t.slug = tail[i+1]
				case tail[i] == "--membership" && t.membership == "" && membershipRE.MatchString(tail[i+1]):
					t.membership = tail[i+1]
				default:
					return proxyTarget{}, true, false
				}
			}
			return t, true, true
		}
		return proxyTarget{}, true, false
	}
	return proxyTarget{}, false, false
}

// describeTarget names a target for a person.
func describeTarget(t proxyTarget) string {
	switch {
	case t.slug != "" && t.membership != "":
		return t.origin + " tenant " + t.slug + " (membership " + t.membership + ")"
	case t.slug != "":
		return t.origin + " tenant " + t.slug
	case t.membership != "":
		return t.origin + " (membership " + t.membership + ")"
	}
	return t.origin
}

// targetsDiffer compares bindings, not names: a block with a membership by (address, membership);
// one without names the address's primary by the current claim, so the block of a logged-out A,
// whose slug now belongs to B, is a different target; one with only a slug (edited by hand) is
// compared by the slug, and the answer is then not sure.
func (a *app) targetsDiffer(old, nw proxyTarget) (differ, sure bool) {
	if old.origin != nw.origin {
		return true, true
	}
	switch {
	case old.membership != "":
		return old.membership != nw.membership, true
	case old.slug != "":
		return old.slug != nw.slug, false
	}
	claim, _ := a.store.readClaim(nw.origin)
	if claim == nil {
		return !nw.primary, true
	}
	return claim.PrimaryMembership != nw.membership, true
}

// cmdConfig prints the OpenSSH Host block, or with --write installs it between marker comments.
// Before it replaces a block of the same name that points at another address or tenant, it says so
// (the replacement itself is as before, and --yes still skips the question).
func (a *app) cmdConfig(ctx context.Context, args []string) error {
	var write, yes bool
	var name, tenant string
	pos, err := parseFlags(args, map[string]*bool{"write": &write, "yes": &yes}, map[string]*string{"name": &name, "tenant": &tenant})
	if err != nil {
		return err
	}
	arg, err := oneOrigin(pos)
	if err != nil {
		return err
	}
	if name != "" && !hostNameRE.MatchString(name) {
		return failf(exitUsage, "--name must be a plain host alias (letters, digits, . _ -)")
	}
	origin, d, keyFile, epoch, err := a.configTarget(ctx, arg, tenant)
	if err != nil {
		return err
	}
	if name == "" {
		name = defaultHostFor(d.isPrimary(a.store), d.Slot)
	}
	alias := d.Alias
	if alias == "" {
		alias = hostAlias(origin)
	}
	block, err := sshBlockFor(name, origin, a.exe, a.store.knownHostsPath(), keyFile, alias, a.goos, d.Slot, d.Membership)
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
		return failf(exitFailed, "%s", visible(err.Error()))
	}
	out, replaced, err := applySSHBlock(string(existing), name, block)
	if err != nil {
		return failf(exitFailed, "%v", err)
	}
	if out == string(existing) {
		fmt.Fprintf(a.stdout, "OK  %s already has this block; nothing to do.\n", visible(path))
		return nil
	}
	verb := "add this block at the top of"
	if replaced {
		verb = "replace the block of the same name, moving it to the top of"
		a.warnReplace(string(existing), name, proxyTarget{origin: origin, slug: d.Slot, membership: d.Membership, primary: d.isPrimary(a.store)})
	}
	preview := (&layout{}).line(fmt.Sprintf("Will %s %s", verb, visible(path))).line("Other lines are not touched.")
	preview.block(block).show(a.stdout)
	if !yes {
		if !a.interactive {
			return a.failThen(exitUsage, "not writing without confirmation.", "Run it in a terminal, or add --yes:",
				append(append([]string{}, a.args...), "--yes")...)
		}
		fmt.Fprint(a.stdout, "Write it? [y/N] ")
		line, _ := bufio.NewReader(a.stdin).ReadString('\n')
		if s := strings.ToLower(strings.TrimSpace(line)); s != "y" && s != "yes" {
			return failf(exitFailed, "not written")
		}
	}
	// From the last check to the replacement of the file the store's locks are held, so nothing that
	// changes the device (a logout, an uninstall) can run in between.
	hold, err := a.holdTheDevice(d, epoch)
	if err != nil {
		return err
	}
	if a.beforeConfigWrite != nil {
		a.beforeConfigWrite()
	}
	werr := writeIfUnchanged(path, string(existing), out)
	hold()
	if werr != nil {
		return failf(exitFailed, "%s", visible(werr.Error()))
	}
	done := (&layout{}).line("OK  Wrote " + visible(path)).gap()
	pinned := true
	if d.DeviceID != "" {
		_, pinned, _ = a.store.pinned(d.Alias)
	}
	if pinned {
		done.line("Next: connect").alone("ssh " + name)
	} else {
		done.line("Next:").gap()
		done.say("1. Pin the host key; ssh cannot connect without it:").alone(a.command(deviceArgs("trust", d)...))
		done.say("2. Connect:").alone("ssh " + name)
	}
	done.show(a.stdout)
	return nil
}

// holdTheDevice is the check made after the member confirmed, and it keeps what it checked: it takes
// the store, origin, slot and known_hosts locks (in that order), finds the store's epoch and the
// device unchanged (same record and binding, and still usable: its claim, owner line and slot.json
// agree with it), and returns the function that lets the locks go. The caller replaces the ssh
// config before calling it, so an `uninstall` or a logout cannot fall between the check and the
// write. A block for a computer with no device (nothing to compare) takes no locks.
func (a *app) holdTheDevice(d device, epoch string) (func(), error) {
	if d.DeviceID == "" {
		return func() {}, nil
	}
	sd := a.store.slotOfDevice(d)
	ls, err := a.store.lockChain(d.Origin, &sd, true, 5*time.Second)
	if err != nil {
		return nil, failf(exitFailed, "%v", err)
	}
	changed := a.failThen(exitFailed, "the device changed while you were confirming; nothing was written.", "Run config again:", a.args...)
	if err := a.sameEpoch(epoch); err != nil {
		ls.release()
		return nil, err
	}
	set := a.store.inspectOrigin(d.Origin)
	for i := range set.views {
		v := &set.views[i]
		if v.slot.dir != sd.dir {
			continue
		}
		if v.state == stDevice && v.recErr == nil && v.usable && v.rec.DeviceID == d.DeviceID && v.rec.Fingerprint == d.Fingerprint && v.rec.Membership == d.Membership {
			return ls.release, nil
		}
		break
	}
	ls.release()
	return nil, changed
}

// warnReplace says what a replaced block pointed at, when that is not what the new one points at
// (or cannot be read), so a second address or tenant does not silently take over a Host name.
func (a *app) warnReplace(existing, name string, nw proxyTarget) {
	old, found, ok := existingTarget(existing, name)
	if !found {
		return
	}
	if !ok {
		(&layout{}).say("Warning: the block %q in your ssh config has a ProxyCommand this helper cannot read, so it cannot tell where it pointed; the new one points at %s. Use --name to keep both.", name, describeTarget(nw)).gap().show(a.stdout)
		return
	}
	differ, sure := a.targetsDiffer(old, nw)
	if !differ {
		return
	}
	hedge := ""
	if !sure {
		hedge = " (the old block names only a tenant, so this helper cannot be sure)"
	}
	(&layout{}).say("Warning: the block %q in your ssh config points at %s; the new one points at %s%s. Replacing it makes `ssh %s` go to the new target. Use --name to keep both.", name, describeTarget(old), describeTarget(nw), hedge, name).gap().show(a.stdout)
}

// configTarget resolves what `config` writes a block for. With no device on this computer it is
// the address's primary names, as before; a labelled selection or an address with several devices
// labels the devices that have no label first (one signed call each). A device that an interrupted
// sign-in left without its claim or owner line is completed when nothing conflicts.
func (a *app) configTarget(ctx context.Context, arg, tenant string) (origin string, d device, keyFile, epoch string, err error) {
	// The arguments are checked before anything is asked of any server.
	if tenant != "" && !slugRE.MatchString(tenant) {
		return "", device{}, "", "", failf(exitUsage, "--tenant must be a tenant's short name (lower-case letters, digits and hyphens)")
	}
	// Shown and suggested again below: the canonical form, not what was typed.
	if n, err := normalizeOrigin(arg); err == nil {
		arg = n
	}
	cs, err := a.collect(arg, pickOpts{})
	if err != nil {
		return "", device{}, "", "", err
	}
	if len(cs) == 0 {
		// A quarantined device holds the address's folder: no block is written as if it were not there.
		if all, _ := a.collect(arg, pickOpts{manage: true}); len(all) > 0 {
			for _, c := range all {
				if c.v.state == stQuarantined {
					return "", device{}, "", "", a.failThen(exitNotReady, c.origin()+" holds a device that is not used ("+visible(c.v.problem)+").",
						"Remove it:", append([]string{"logout"}, c.selector(true)...)...)
				}
			}
		}
		if tenant != "" {
			return "", device{}, "", "", a.noMatch(arg, pickOpts{tenant: tenant}, nil, 0)
		}
		o, err := a.pickOrigin(arg)
		if err != nil {
			return "", device{}, "", "", err
		}
		return o, device{Origin: o, Alias: hostAlias(o)}, filepath.Join(a.store.originDir(o), "key"), "", nil
	}
	// config may write a label, a claim or an owner line, so it secures the epoch like login and
	// trust (a store made by 0.1.x has none).
	if epoch, err = a.store.ensureEpoch(); err != nil {
		return "", device{}, "", "", failf(exitNotReady, "%v", err)
	}
	// Devices without a label are asked for theirs only when the answer decides the choice, and only
	// at the address the member named: without an address, --tenant picks among the labels already
	// written (the ones it could not look at are counted), and nothing is sent to an address the
	// member did not mean.
	if arg != "" {
		var here []candidate
		for _, c := range cs {
			here = append(here, c)
		}
		if tenant != "" || len(here) > 1 {
			if older, err := a.labelAll(ctx, here, epoch); err != nil {
				return "", device{}, "", "", err
			} else if older && tenant != "" {
				return "", device{}, "", "", failf(exitFailed, "this Agent Fleet does not support --tenant")
			}
		}
	}
	c, err := a.pick(arg, pickOpts{tenant: tenant})
	if err != nil {
		return "", device{}, "", "", err
	}
	if c.v.rec.Membership != "" && !c.v.usable {
		if _, err := a.repairSimple(c.v, epoch); err != nil {
			return "", device{}, "", "", err
		}
		if c, err = a.pick(arg, pickOpts{tenant: tenant}); err != nil {
			return "", device{}, "", "", err
		}
	}
	if !c.v.usable {
		return "", device{}, "", "", a.notUsedError(c.v)
	}
	return c.origin(), c.v.rec, c.v.slot.keyPath(), epoch, nil
}
