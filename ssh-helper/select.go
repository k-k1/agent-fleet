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
		tenant = "not usable: " + visible(v.problem)
	case v.rec.Membership == "":
		tenant = "not labelled"
	default:
		tenant = "tenant " + v.rec.Tenant
	}
	name := v.rec.Name
	if name == "" {
		name = "-"
	}
	return fmt.Sprintf("%s  %s  device %q  %s", c.origin(), tenant, name, visible(c.fp()))
}

// selector is the words that name this candidate, and no other, after a command; nil when there
// are none. takesFP: the command has --fingerprint (logout alone does).
func (c candidate) selector(takesFP bool) []string {
	v := c.v
	byFP := takesFP && c.fp() != ""
	// The address by itself names a candidate that is the only one there.
	only := 0
	if c.set != nil {
		for _, o := range c.set.views {
			if o.state == stDevice || takesFP && (o.state == stOrphan || o.state == stQuarantined) {
				only++
			}
		}
	}
	switch {
	case c.origin() == "":
		if byFP {
			return []string{"<address>", "--fingerprint", c.fp()}
		}
	case v.state == stDevice && v.rec.Membership != "":
		return []string{c.origin(), "--tenant", v.rec.Tenant}
	case byFP && (v.state != stDevice || !v.usable || only != 1):
		return []string{c.origin(), "--fingerprint", c.fp()}
	case only == 1:
		return []string{c.origin()}
	}
	return nil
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
	// The address is shown and suggested again below, so it is the canonical form from here on, not
	// what was typed (which may carry line breaks around it). One that is not an address is
	// refused by collect.
	if n, err := normalizeOrigin(originArg); err == nil {
		originArg = n
	}
	cs, err := a.collect(originArg, o)
	if err != nil {
		return candidate{}, err
	}
	kept, unlabelled := filterCandidates(cs, o)
	if unlabelled > 0 && len(kept) > 0 {
		(&layout{}).say("note: %d device(s) without a label were not looked at; name the address to label them", unlabelled).show(a.stderr)
	}
	switch len(kept) {
	case 1:
		return kept[0], nil
	case 0:
		return candidate{}, a.noMatch(originArg, o, cs, unlabelled)
	}
	return a.choose(kept, o.manage)
}

func (a *app) noMatch(originArg string, o pickOpts, all []candidate, unlabelled int) error {
	if len(all) == 0 {
		return a.notSignedIn(originArg, o.tenant)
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
	err := failf(exitNotReady, "%s", b.String())
	if o.tenant != "" && originArg != "" {
		return a.then(err, "To sign in as that tenant:", "login", originArg, "--tenant", o.tenant)
	}
	return err
}

// cannotName is the entry of a candidate no command line can single out. Printing the address alone
// for it would give this same list again, so it says what can be done instead.
func (a *app) cannotName(l *layout, c candidate) {
	v := c.v
	why := "it is not used"
	switch {
	case v.recErr != nil:
		why = "its record is damaged"
	case v.rec.Membership == "":
		why = "it is not labelled"
	}
	l.gap().say("One device at %s cannot be named on a command line, because %s. Run this command in a terminal to choose it by number.", visible(c.origin()), why)
	if v.recErr != nil && c.origin() != "" && c.fp() != "" {
		l.say("Or remove it from this computer:").alone(a.command("logout", c.origin(), "--fingerprint", c.fp(), "--local"))
	}
}

// choose asks in a terminal; without one it prints the candidates and stops, as it does today for
// several addresses.
func (a *app) choose(cs []candidate, manage bool) (candidate, error) {
	if !a.interactive {
		l := (&layout{}).line("several devices match; name one.")
		for _, c := range cs {
			v := c.v
			sel := c.selector(manage)
			if sel == nil {
				a.cannotName(l, c)
				continue
			}
			switch {
			case c.origin() == "":
				// Not wrapped: the folder path may hold spaces.
				l.gap().line(fmt.Sprintf("The address of this key is not known (folder %s):", visible(v.slot.dir)))
			case v.state == stDevice && v.rec.Membership == "" && v.usable:
				l.gap().say("The device that is not labelled:")
			}
			l.alone(a.command(a.naming(sel...)...))
		}
		return candidate{}, &exitError{code: exitUsage, msg: l.String()}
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
