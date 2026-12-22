package main

import (
	"bufio"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// A command that works on one device (trust, config, logout) finds it among the devices on this
// machine, filtered by what the member typed. Only a terminal is asked; connect never asks.

type pickOpts struct {
	tenant      string // --tenant
	fingerprint string // --fingerprint (logout)
	// manage lists what `logout` may remove besides a usable device: a key with no record and a
	// quarantined device. Other commands never offer them.
	manage bool
}

// candidate is one slot a command may act on.
type candidate struct {
	set *originSet
	v   *view
}

func (c candidate) origin() string { return c.set.origin }

// fp is the fingerprint to show: the key file's measured value, or the record's when the key cannot
// be read.
func (c candidate) fp() string {
	if c.v.keyFP != "" {
		return c.v.keyFP
	}
	return c.v.rec.Fingerprint
}

// fps are the fingerprints a slot shows, the key file's first: a record's own value can be stale,
// so both are compared wherever one slot is told from another.
func (c candidate) fps() []string {
	var out []string
	for _, f := range []string{c.v.keyFP, c.v.rec.Fingerprint} {
		if f != "" && (len(out) == 0 || out[0] != f) {
			out = append(out, f)
		}
	}
	return out
}

// line describes a candidate on one line of a list.
func (c candidate) line() string {
	v := c.v
	var tenant string
	switch {
	case v.state == stOrphan:
		tenant = "key with no record (not usable)"
	case v.state == stQuarantined:
		tenant = "not usable: " + v.problem
	case v.rec.Membership == "":
		tenant = "not labelled"
	default:
		tenant = "tenant " + v.rec.Tenant
	}
	name := v.rec.Name
	if name == "" {
		name = "-"
	}
	return fmt.Sprintf("%s  %s  device %q  %s", c.origin(), tenant, name, c.fp())
}

// cmdArgs is what a member types after a command to name this candidate.
func (c candidate) cmdArgs() string {
	v := c.v
	switch {
	case c.origin() == "":
		return "--fingerprint " + c.fp()
	case v.state == stOrphan || v.state == stQuarantined || v.rec.Membership == "" && !v.usable:
		return c.origin() + " --fingerprint " + c.fp()
	case v.rec.Membership == "":
		return c.origin()
	}
	return c.origin() + " --tenant " + v.rec.Tenant
}

// hint is a line of the list printed when there is no terminal to ask.
func (c candidate) hint() string {
	v := c.v
	if c.origin() == "" {
		return "(address unknown; folder " + v.slot.dir + ")  --fingerprint " + c.fp()
	}
	switch {
	case v.state == stOrphan || v.state == stQuarantined || v.rec.Membership == "" && v.state == stDevice && !v.usable:
		return c.origin() + " --fingerprint " + c.fp()
	case v.rec.Membership == "":
		return c.origin() + "  (not labelled)"
	}
	return c.origin() + " --tenant " + v.rec.Tenant
}

// collect lists the candidates of a command, before the --tenant and --fingerprint filters.
func (a *app) collect(originArg string, o pickOpts) ([]candidate, error) {
	var sets []originSet
	if originArg != "" {
		origin, err := normalizeOrigin(originArg)
		if err != nil {
			return nil, failf(exitUsage, "%v", err)
		}
		sets = []originSet{a.store.inspectOrigin(origin)}
	} else {
		all, err := a.store.inspectAll()
		if err != nil {
			return nil, err
		}
		sets = all
	}
	var out []candidate
	for i := range sets {
		for j := range sets[i].views {
			v := &sets[i].views[j]
			switch v.state {
			case stDevice:
			case stOrphan, stQuarantined:
				if !o.manage {
					continue
				}
			default:
				continue
			}
			out = append(out, candidate{set: &sets[i], v: v})
		}
	}
	return out, nil
}

// filter applies --tenant and --fingerprint.
func filterCandidates(cs []candidate, o pickOpts) (kept []candidate, unlabelled int) {
	for _, c := range cs {
		if o.tenant != "" {
			if c.v.rec.Membership == "" {
				unlabelled++
				continue
			}
			if c.v.rec.Slot != o.tenant && c.v.rec.Tenant != o.tenant {
				continue
			}
		}
		if o.fingerprint != "" && !slices.Contains(c.fps(), o.fingerprint) {
			continue
		}
		kept = append(kept, c)
	}
	return kept, unlabelled
}

// pick resolves the device a command works on. none is the error for "nothing matches".
func (a *app) pick(originArg string, o pickOpts) (candidate, error) {
	if o.tenant != "" && !slugRE.MatchString(o.tenant) {
		return candidate{}, failf(exitUsage, "--tenant must be a tenant's short name (lower-case letters, digits and hyphens)")
	}
	cs, err := a.collect(originArg, o)
	if err != nil {
		return candidate{}, err
	}
	kept, unlabelled := filterCandidates(cs, o)
	if unlabelled > 0 && len(kept) > 0 {
		fmt.Fprintf(a.stderr, "note: %d device(s) without a label were not looked at; name the address to label them\n", unlabelled)
	}
	switch len(kept) {
	case 1:
		return kept[0], nil
	case 0:
		return candidate{}, a.noMatch(originArg, o, cs, unlabelled)
	}
	return a.choose(kept)
}

func (a *app) noMatch(originArg string, o pickOpts, all []candidate, unlabelled int) error {
	if len(all) == 0 {
		if originArg != "" {
			return failf(exitNotReady, "not signed in to %s; run: af-ssh-helper login %s", originArg, originArg)
		}
		return failf(exitNotReady, "not signed in; run: af-ssh-helper login <https://your-agent-fleet>")
	}
	var b strings.Builder
	switch {
	case o.tenant != "":
		fmt.Fprintf(&b, "no device on this computer is signed in as tenant %q", o.tenant)
		if originArg != "" {
			fmt.Fprintf(&b, " at %s", originArg)
		}
	default:
		fmt.Fprintf(&b, "no device on this computer has the fingerprint %s", safeVersion(o.fingerprint))
	}
	if unlabelled > 0 {
		fmt.Fprintf(&b, " (%d device(s) without a label were not looked at; name the address to label them)", unlabelled)
	}
	b.WriteString("; devices here:")
	for _, c := range all {
		b.WriteString("\n  " + c.line())
	}
	return failf(exitNotReady, "%s", b.String())
}

// choose asks in a terminal; without one it prints the candidates and stops, as it does today for
// several addresses.
func (a *app) choose(cs []candidate) (candidate, error) {
	if !a.interactive {
		var b strings.Builder
		b.WriteString("several devices match; name one:")
		for _, c := range cs {
			b.WriteString("\n  " + c.hint())
		}
		return candidate{}, failf(exitUsage, "%s", b.String())
	}
	fmt.Fprintln(a.stdout, "Several devices match:")
	for i, c := range cs {
		fmt.Fprintf(a.stdout, "  %d) %s\n", i+1, c.line())
	}
	fmt.Fprint(a.stdout, "Number (empty or q cancels): ")
	line, _ := bufio.NewReader(a.stdin).ReadString('\n')
	s := strings.TrimSpace(line)
	if s == "" || strings.EqualFold(s, "q") {
		return candidate{}, failf(exitUsage, "cancelled")
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 || n > len(cs) {
		return candidate{}, failf(exitUsage, "%q is not one of the numbers above", truncate(printable([]byte(s)), 20))
	}
	return cs[n-1], nil
}
