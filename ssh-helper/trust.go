package main

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// A start that has not checked its host key yet answers 503 host_key_unverified with Retry-After
// (ADR 0152, "Helper routes"). The helper waits what the server says, within a bound, and asks
// again; each ask is a new signed request, because the server remembers every nonce it has seen.
const (
	hostKeyWaitBudget = 30 * time.Second // one deadline over every request and every wait
	hostKeyWaitMin    = time.Second
	hostKeyWaitMax    = 10 * time.Second
	hostKeyWaitSpare  = 5 * time.Second // when the server names no usable interval
)

// hostKeyAnswer is what GET /ssh/hostkey said, with the key validated.
type hostKeyAnswer struct {
	state       string // "trusted" or "held"
	key         string // canonical "type base64", only for trusted
	fingerprint string
	label       *labels // the membership and tenant of the device that asked, when the server says
}

var errNeverStarted = errors.New("the Workspace has never started, so it has no host key yet")

// neverStartedError is errNeverStarted with the label the server's 409 carries.
type neverStartedError struct{ label *labels }

func (e *neverStartedError) Error() string        { return errNeverStarted.Error() }
func (e *neverStartedError) Is(target error) bool { return target == errNeverStarted }

// fetchHostKey asks the Control Plane for the Workspace's recorded host key, signed by the device.
// While the server says the key is not checked yet, it waits and asks again (see above). One
// deadline covers every request and every wait, so a slow answer cannot stretch the bound; once
// an unverified answer has been seen, running out of it ends with exitNotReady. Ctrl-C ends the
// call at any point, as one kind of interruption.
func (a *app) fetchHostKey(ctx context.Context, d device, key ed25519.PrivateKey) (hostKeyAnswer, error) {
	parent := ctx
	ctx, cancel := context.WithTimeout(parent, a.hostKeyBudget())
	defer cancel()
	var waited time.Duration
	unverified := false
	for {
		ans, retryAfter, err := a.fetchHostKeyOnce(ctx, d, key)
		if err != nil && errors.Is(parent.Err(), context.Canceled) {
			return hostKeyAnswer{}, errHostKeyInterrupted
		}
		if err != nil && unverified && ctx.Err() != nil {
			return hostKeyAnswer{}, a.hostKeyNotReady(d)
		}
		if retryAfter == 0 {
			return ans, err
		}
		unverified = true
		if waited+retryAfter > a.hostKeyBudget() {
			return hostKeyAnswer{}, a.hostKeyNotReady(d)
		}
		if waited == 0 {
			// One line, never wrapped: `config` without --write can reach here, and its stdout is
			// the block the member appends to a file.
			fmt.Fprintf(a.stdout, "The Workspace is still starting and its host key is being checked; waiting up to %d seconds.\n", int(a.hostKeyBudget()/time.Second))
		}
		if err := a.pause(ctx, retryAfter); err != nil {
			if errors.Is(parent.Err(), context.Canceled) {
				return hostKeyAnswer{}, errHostKeyInterrupted
			}
			return hostKeyAnswer{}, a.hostKeyNotReady(d)
		}
		waited += retryAfter
	}
}

// errHostKeyInterrupted is what Ctrl-C during the host key lookup ends with, whether it came
// while waiting or while a request was in flight. login tells it apart by identity.
var errHostKeyInterrupted = failf(exitFailed, "interrupted while asking for the Workspace's host key")

// hostKeyNotReady is what ends the wait: the same explanation as while waiting, and the code for
// "not ready".
func (a *app) hostKeyNotReady(d device) error {
	return a.failThen(exitNotReady, "the Workspace is still starting and its host key is being checked.",
		"Wait a little, then run:", deviceArgs("trust", d)...)
}

func (a *app) hostKeyBudget() time.Duration {
	if a.hostKeyWait > 0 {
		return a.hostKeyWait
	}
	return hostKeyWaitBudget
}

// pause waits d, or until ctx ends (Ctrl-C), whichever comes first.
func (a *app) pause(ctx context.Context, d time.Duration) error {
	if a.sleep != nil {
		return a.sleep(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// retryAfterOf reads the interval of a Retry-After header in seconds, bounded. The bounds are
// applied to the integer before it becomes a Duration, since a huge count of seconds would
// overflow it. A number too large for an integer is a long wait; an HTTP date or anything else
// that is not a number gives the default.
func retryAfterOf(h http.Header) time.Duration {
	v := strings.TrimSpace(h.Get("Retry-After"))
	n, err := strconv.ParseInt(v, 10, 64)
	switch {
	case errors.Is(err, strconv.ErrRange):
		// ParseInt reports a range error before it reaches a trailing non-digit, so the rest
		// has to be checked: "99999999999999999999999s" is junk, not a long wait.
		digits := strings.TrimLeft(v, "+-")
		if len(v)-len(digits) > 1 || digits == "" || strings.Trim(digits, "0123456789") != "" {
			return hostKeyWaitSpare
		}
		if strings.HasPrefix(v, "-") {
			n = 0
		} else {
			n = int64(hostKeyWaitMax / time.Second)
		}
	case err != nil:
		return hostKeyWaitSpare
	}
	n = min(max(n, int64(hostKeyWaitMin/time.Second)), int64(hostKeyWaitMax/time.Second))
	return time.Duration(n) * time.Second
}

// fetchHostKeyOnce makes one signed request. A non-zero second result means "not checked yet:
// ask again after this long".
func (a *app) fetchHostKeyOnce(ctx context.Context, d device, key ed25519.PrivateKey) (hostKeyAnswer, time.Duration, error) {
	res, err := a.signedCall(ctx, d, key, purposeTrust, http.MethodGet, "/ssh/hostkey")
	if err != nil {
		var old *tooOldError
		var ne *netError
		switch {
		case errors.As(err, &old):
			return hostKeyAnswer{}, 0, failf(exitTooOld, "%v", err)
		case errors.As(err, &ne):
			return hostKeyAnswer{}, 0, failf(exitNetwork, "cannot reach %s: %v", d.Origin, err)
		}
		return hostKeyAnswer{}, 0, err
	}
	if res.status == http.StatusConflict && res.code() == "workspace_never_started" {
		var w struct {
			MembershipID string `json:"membership_id"`
			Tenant       string `json:"tenant"`
		}
		if json.Unmarshal(res.body, &w) != nil {
			return hostKeyAnswer{}, 0, failf(exitFailed, "the server's host key answer is not understood")
		}
		l, err := parseLabels(w.MembershipID, w.Tenant)
		if err == nil {
			err = checkBinding(d, l)
		}
		if err != nil {
			return hostKeyAnswer{}, 0, err
		}
		return hostKeyAnswer{}, 0, &neverStartedError{label: l}
	}
	if res.status == http.StatusServiceUnavailable && res.code() == "host_key_unverified" {
		return hostKeyAnswer{}, retryAfterOf(res.header), nil
	}
	if res.status != http.StatusOK {
		return hostKeyAnswer{}, 0, a.deviceRefusal("trust", res, d)
	}
	var w struct {
		State        string `json:"state"`
		HostKey      string `json:"host_key"`
		MembershipID string `json:"membership_id"`
		Tenant       string `json:"tenant"`
	}
	if json.Unmarshal(res.body, &w) != nil {
		return hostKeyAnswer{}, 0, failf(exitFailed, "the server's host key answer is not understood")
	}
	label, lerr := parseLabels(w.MembershipID, w.Tenant)
	if lerr == nil {
		lerr = checkBinding(d, label)
	}
	if lerr != nil {
		return hostKeyAnswer{}, 0, lerr
	}
	switch w.State {
	case "held":
		return hostKeyAnswer{state: "held", label: label}, 0, nil
	case "trusted":
		canon, fp, err := parseHostKey(w.HostKey)
		if err != nil {
			return hostKeyAnswer{}, 0, failf(exitFailed, "the server sent a host key that cannot be used: %v", err)
		}
		return hostKeyAnswer{state: "trusted", key: canon, fingerprint: fp, label: label}, 0, nil
	}
	return hostKeyAnswer{}, 0, failf(exitFailed, "the server's host key state is not understood")
}

// checkBinding refuses an answer that names another membership than the device's own. The device is
// bound to one membership for life (the server fixes it at the approval), so an answer for another
// one is a server or a store that is not what this helper thinks; nothing is written on its word.
// A device with no label yet has nothing to compare, and an answer with no label is an older server.
func checkBinding(d device, l *labels) error {
	if l == nil || d.Membership == "" || l.membership == d.Membership {
		return nil
	}
	return errBindingMismatch
}

// errBindingMismatch is the one error checkBinding returns, so a caller can tell it from the rest.
var errBindingMismatch = failf(exitFailed, "the server says this device belongs to another membership than the one it was signed in under; nothing was changed")

type pinAction int

const (
	pinNew      pinAction = iota // nothing pinned: pin
	pinSame                      // already the same key
	pinConflict                  // a different key is pinned and no --replace was given
	pinReplace                   // a different key is pinned and --replace was given
)

// decidePin is the whole policy for changing a pin: pin only when nothing is pinned, and replace
// only on an explicit request.
func decidePin(existing string, has bool, offered string, replace bool) pinAction {
	switch {
	case !has:
		return pinNew
	case existing == offered:
		return pinSame
	case replace:
		return pinReplace
	}
	return pinConflict
}

// trustSnap is what `trust` read under the locks before it asked the server, and what it must find
// again under the locks before it writes anything.
type trustSnap struct {
	epoch    string
	deviceID string
	fp       string
	owner    owner
	hasOwner bool
	pin      string
	hasPin   bool
	claim    *originClaim
}

// takeSnapshot reads the state a trust decision rests on; the caller holds the locks.
func (a *app) takeSnapshot(sd slotDir, origin string, dev device) (trustSnap, error) {
	var t trustSnap
	var err error
	if t.epoch, err = a.store.readEpoch(); err != nil {
		return t, failf(exitNotReady, "%v", err)
	}
	set := a.store.inspectOrigin(origin)
	if set.ownersErr != nil {
		return t, failf(exitNotReady, "%v", set.ownersErr)
	}
	if set.claimErr != nil {
		return t, failf(exitNotReady, "%v", set.claimErr)
	}
	rec, err := a.store.loadRecord(sd)
	if err != nil {
		return t, failf(exitNotReady, "%v", err)
	}
	// The request is signed with the key of the device that was chosen; the snapshot must be of it.
	if rec.DeviceID != dev.DeviceID || rec.Fingerprint != dev.Fingerprint {
		return t, failf(exitFailed, "the device changed while the command was starting; run it again")
	}
	t.deviceID, t.fp = rec.DeviceID, rec.Fingerprint
	t.owner, t.hasOwner = set.owners[dev.Alias]
	t.claim = set.claim
	if t.pin, t.hasPin, err = a.store.pinned(dev.Alias); err != nil {
		return t, failf(exitNotReady, "%v", err)
	}
	return t, nil
}

func (t trustSnap) same(o trustSnap) bool {
	return t.epoch == o.epoch && t.deviceID == o.deviceID && t.fp == o.fp && t.hasOwner == o.hasOwner && t.owner == o.owner &&
		t.hasPin == o.hasPin && t.pin == o.pin && (t.claim == nil) == (o.claim == nil) && (t.claim == nil || *t.claim == *o.claim)
}

// cmdTrust pins the Workspace's host key in the helper's own known_hosts. An existing pin is
// replaced only by `--replace <fingerprint>` naming the fingerprint the member read from this
// command's own output, and only while the pin and the server's key are still the ones shown. The
// state it decides from is read under the locks first and read again under them before anything
// is written (ADR 0152 addendum 2026-12-22, "The store epoch").
func (a *app) cmdTrust(ctx context.Context, args []string) error {
	var replaceFP, tenant string
	pos, err := parseFlags(args, nil, map[string]*string{"replace": &replaceFP, "tenant": &tenant})
	if err != nil {
		return err
	}
	arg, err := oneOrigin(pos)
	if err != nil {
		return err
	}
	// A store written by 0.1.x has no epoch; the first command of a new helper that may write a
	// pin creates it.
	if _, err := a.store.ensureEpoch(); err != nil {
		return failf(exitNotReady, "%v", err)
	}
	c, err := a.pick(arg, pickOpts{tenant: tenant})
	if err != nil {
		return err
	}
	origin, sd := c.origin(), c.v.slot
	d := c.v.rec
	key, err := a.store.loadKey(d)
	if err != nil {
		return failf(exitNotReady, "refusing to use the device key: %v", err)
	}
	if a.afterSelect != nil {
		a.afterSelect()
	}
	ls, err := a.store.lockChain(origin, &sd, true, 5*time.Second)
	if err != nil {
		return failf(exitFailed, "%v", err)
	}
	snap, err := a.takeSnapshot(sd, origin, d)
	ls.release()
	if err != nil {
		return err
	}

	ans, err := a.fetchHostKey(ctx, d, key)
	if a.afterFetch != nil {
		a.afterFetch()
	}
	var ns *neverStartedError
	if errors.As(err, &ns) {
		if ns.label != nil {
			// The label is written only if the store is still what the request was made under.
			if lerr := a.writeLabelAfterAsk(c.v, d, sd, origin, snap, *ns.label); lerr != nil {
				return lerr
			}
		}
		return a.failThen(exitRefused, "the Workspace has never started, so there is no host key to pin.",
			"To pin it, start it once from the Console, then run:", deviceArgs("trust", d)...)
	}
	if err != nil {
		return err
	}
	if ans.state == "held" {
		// A held answer still names the device's tenant: a label or a new tenant name is recorded
		// (under the locks, if the store is still what the request was made under); the key is not.
		if ans.label != nil {
			if lerr := a.writeLabelAfterAsk(c.v, d, sd, origin, snap, *ans.label); lerr != nil {
				return lerr
			}
		}
		return failf(exitRefused, "the Workspace's host key has changed and is held: it has to be approved in the Console (an administrator, or you there) before it can be pinned; nothing was changed")
	}

	ls, err = a.store.lockChain(origin, &sd, true, 5*time.Second)
	if err != nil {
		return failf(exitFailed, "%v", err)
	}
	defer ls.release()
	now, err := a.takeSnapshot(sd, origin, d)
	if err != nil {
		return err
	}
	if !snap.same(now) {
		return a.failThen(exitFailed, "the helper's files changed while the host key was being asked for; nothing was written.",
			"Run trust again:", deviceArgs("trust", d)...)
	}
	if ans.label != nil && d.Membership == "" {
		if err := a.labelLegacyLocked(c.v, *ans.label, snap.epoch); err != nil {
			return err
		}
		a.sayLabelled(c.v, *ans.label)
		if d, err = a.store.loadRecord(sd); err != nil {
			return err
		}
		if now, err = a.takeSnapshot(sd, origin, d); err != nil {
			return err
		}
	} else if ans.label != nil && ans.label.tenant != d.Tenant {
		// The tenant was renamed on the server: only the name changes; the slot, the folder and the
		// alias keep what the device was created under.
		if err := a.renameTenantLocked(d, ans.label.tenant); err != nil {
			return err
		}
		if d, err = a.store.loadRecord(sd); err != nil {
			return err
		}
		if now, err = a.takeSnapshot(sd, origin, d); err != nil {
			return err
		}
	}
	if err := a.trustWrite(&c, d, now, ans, replaceFP); err != nil {
		return err
	}
	if cur := a.store.inspectOrigin(origin); true {
		for _, v := range cur.views {
			if v.slot.dir == sd.dir && v.state == stDevice && !v.usable {
				note := (&layout{}).line("Note: this device is still not used: " + v.problem)
				if v.fix != nil {
					note.gap().say("To fix it, run:").alone(a.command(v.fix...))
				}
				note.show(a.stdout)
			}
		}
	}
	return nil
}

// writeLabelAfterAsk labels a device from the 409 answer, under the locks and only when the store is
// what the request was made under.
func (a *app) writeLabelAfterAsk(v *view, d device, sd slotDir, origin string, snap trustSnap, l labels) error {
	ls, err := a.store.lockChain(origin, &sd, true, 5*time.Second)
	if err != nil {
		return failf(exitFailed, "%v", err)
	}
	defer ls.release()
	now, err := a.takeSnapshot(sd, origin, d)
	if err != nil {
		return err
	}
	if !snap.same(now) {
		return a.failThen(exitFailed, "the helper's files changed while the host key was being asked for; nothing was written.",
			"Run trust again:", deviceArgs("trust", d)...)
	}
	if d.Membership == "" {
		return a.labelLegacyLocked(v, l, snap.epoch)
	}
	if l.tenant != d.Tenant {
		return a.renameTenantLocked(d, l.tenant)
	}
	return nil
}

// trustWrite applies the pin decision, and writes the claim and the owner line that belong with it,
// under the locks. The owner line of an alias that is pinned and has none is written only for the
// device the claim names, when the key equals the pin, or together with --replace in one write.
func (a *app) trustWrite(c *candidate, d device, snap trustSnap, ans hostKeyAnswer, replaceFP string) error {
	me := owner{origin: d.Origin, membership: d.Membership}
	labelled := d.Membership != ""
	primary := d.isPrimary(a.store)
	if labelled && snap.hasOwner && snap.owner != me {
		return failf(exitRefused, "the name %s belongs to another tenant; nothing was changed", d.Alias)
	}
	if labelled && primary && snap.claim == nil {
		if snap.hasOwner {
			// the owner line names this device, so the claim is this device's
		}
		if err := a.store.writeClaim(d.Origin, originClaim{PrimaryMembership: d.Membership, PrimaryTenant: d.Slot}); err != nil {
			return err
		}
		snap.claim = &originClaim{PrimaryMembership: d.Membership, PrimaryTenant: d.Slot}
	}
	if labelled && !primary {
		if err := a.ensureSlotMetaLocked(c.v.slot, d); err != nil {
			return err
		}
	}
	needOwner := labelled && !snap.hasOwner
	claimHolder := labelled && primary && snap.claim != nil && snap.claim.PrimaryMembership == d.Membership
	switch decidePin(snap.pin, snap.hasPin, ans.key, replaceFP != "") {
	case pinSame:
		if needOwner {
			if !claimHolder {
				return failf(exitRefused, "the name %s is pinned and has no owner, and this device does not hold the address's claim; nothing was changed", d.Alias)
			}
			if err := a.store.setOwnerLocked(d.Alias, me, "", nil); err != nil {
				return err
			}
			(&layout{}).say("The pinned key equals the Workspace's: recorded this device as its owner.").show(a.stdout)
		}
		(&layout{}).line("OK  Already pinned. Nothing to do.").detail("Fingerprint: %s", ans.fingerprint).show(a.stdout)
	case pinNew:
		var err error
		if needOwner {
			err = a.store.setOwnerLocked(d.Alias, me, ans.key, nil)
		} else {
			err = a.store.pinLocked(d.Alias, ans.key, nil)
		}
		if err != nil {
			return a.pinFailure(err, d)
		}
		(&layout{}).line("OK  Pinned the Workspace's host key").detail("Fingerprint: %s", ans.fingerprint).show(a.stdout)
	case pinConflict:
		fmt.Fprintf(a.stdout, "A different host key is already pinned.\n  pinned:  %s\n  offered: %s\n", fingerprintOfLine(snap.pin), ans.fingerprint)
		return a.failThen(exitRefused, "not changed: a different host key is already pinned.",
			"Only if you know the Workspace's key was rotated, check the fingerprints above, then run:",
			deviceArgs("trust", d, "--replace", ans.fingerprint)...)
	case pinReplace:
		fmt.Fprintf(a.stdout, "  pinned:  %s\n  offered: %s\n", fingerprintOfLine(snap.pin), ans.fingerprint)
		if replaceFP != ans.fingerprint {
			return failf(exitRefused, "not changed: --replace must name the offered fingerprint %s, the one shown above; you gave %s", ans.fingerprint, safeVersion(replaceFP))
		}
		var err error
		if needOwner {
			if !claimHolder {
				return failf(exitRefused, "the name %s is pinned and has no owner, and this device does not hold the address's claim; nothing was changed", d.Alias)
			}
			// One write: the new pin and this device's owner line.
			err = a.store.setOwnerLocked(d.Alias, me, ans.key, &snap.pin)
		} else {
			err = a.store.pinLocked(d.Alias, ans.key, &snap.pin)
		}
		if err != nil {
			return a.pinFailure(err, d)
		}
		fmt.Fprintln(a.stdout, "OK  Replaced the pinned host key.")
	}
	return nil
}

// pinFailure never suggests --replace: the pin is not the one the member was shown.
func (a *app) pinFailure(err error, d device) error {
	switch {
	case errors.Is(err, errAlreadyPinned), errors.Is(err, errPinChanged):
		return a.failThen(exitRefused, err.Error()+"; nothing was changed.", "To see the current state, run:", deviceArgs("trust", d)...)
	}
	return err
}
