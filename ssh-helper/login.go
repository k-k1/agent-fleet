package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// cmdLogin signs this machine in: it makes a key, sends the member to a Console page to approve
// it, receives the one-time code on a loopback port, and exchanges the code with a signature by
// the same key (ADR 0152, "Sign-in"). With --tenant it adds a device for another tenant of an
// address that already has one here (ADR 0152 addendum 2026-12-22, "Login: adding a tenant").
func (a *app) cmdLogin(ctx context.Context, args []string) error {
	var tenant string
	pos, err := parseFlags(args, nil, map[string]*string{"tenant": &tenant})
	if err != nil {
		return err
	}
	arg, err := oneOrigin(pos)
	if err != nil || arg == "" {
		return a.usageError("login <origin> [--tenant <slug>]")
	}
	origin, err := normalizeOrigin(arg)
	if err != nil {
		return failf(exitUsage, "%v", err)
	}
	if err := checkOrigin(origin); err != nil {
		return failf(exitUsage, "%v", err)
	}
	if tenant != "" && !slugRE.MatchString(tenant) {
		return failf(exitUsage, "--tenant must be a tenant's short name (lower-case letters, digits and hyphens)")
	}
	// The epoch is secured before anything else this command does, so an `uninstall` that runs
	// while the member is in the browser is noticed when the browser returns.
	epoch, err := a.store.ensureEpoch()
	if err != nil {
		return failf(exitNotReady, "%v", err)
	}
	if err := a.store.ensureDirs(origin); err != nil {
		return failf(exitNotReady, "%v", err)
	}
	if err := a.loginChecks(ctx, origin, tenant, epoch); err != nil {
		return err
	}

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	state, err := randomURLString(32)
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return fmt.Errorf("cannot listen on this machine for the sign-in: %w", err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port

	ctx, cancel := context.WithTimeout(ctx, a.loginTimeout)
	defer cancel()
	codes := make(chan string, 1)
	srv := &http.Server{Handler: callbackHandler(state, port, codes), ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()

	q := url.Values{
		"pubkey":   {sshPublicLine(pub)},
		"state":    {state},
		"callback": {"http://127.0.0.1:" + strconv.Itoa(port) + "/callback"},
		"name":     {cleanDeviceName(a.hostname())},
		"os":       {a.goos},
		"version":  {a.version},
	}
	if tenant != "" {
		q.Set("tenant_slug", tenant)
	}
	page := origin + "/ssh/login?" + q.Encode()
	fp := fingerprintOf(sshKeyBlob("ssh-ed25519", pub))
	intro := (&layout{}).line("Opening your browser to approve this device.")
	intro.detail("Server: %s", origin).detail("Key:    %s", fp).gap().show(a.stdout)
	if err := a.openBrowser(page); err != nil {
		(&layout{}).say("Could not open a browser (%v).", err).show(a.stdout)
	}
	// Printed on success too: a started opener proves nothing (xdg-open exits 0 in a headless
	// shell and shows nothing), and without the address the member only sees a silent wait.
	// The address holds state, the only value guarding the loopback callback: whoever reads this
	// output and can reach 127.0.0.1 here can send the first callback with a junk code and make
	// this login fail. That is denial only (the exchange is signed by the private key, so no
	// device can be registered or taken over), but the output is as sensitive as the page address.
	how := &layout{}
	if a.inRemoteShell() {
		remoteShellGuide(how, page, port)
	} else {
		how.say("If no page appears, open this address in a browser ON THIS COMPUTER:").alone(page)
		how.say("The approval comes back to 127.0.0.1:%d on this computer.", port)
		how.say("Press \"Allow\" only if you just ran this command.")
	}
	how.line("Waiting for approval...").show(a.stdout)

	var code string
	select {
	case code = <-codes:
	case <-ctx.Done():
		return a.failThen(exitFailed, "timed out waiting for the approval.", "Run login again:", loginArgs(origin, tenant)...)
	}
	// Let the browser's answer finish before the listener goes away.
	shut, stop := context.WithTimeout(context.Background(), 3*time.Second)
	_ = srv.Shutdown(shut)
	stop()

	return a.registerDevice(ctx, origin, tenant, epoch, code, pub, priv)
}

// loginChecks is "Before the browser": it stops a login that cannot succeed, and labels the
// devices that are here already when a tenant is being added.
func (a *app) loginChecks(ctx context.Context, origin, tenant, epoch string) error {
	set := a.store.inspectOrigin(origin)
	if set.claimErr != nil {
		return failf(exitNotReady, "%v", set.claimErr)
	}
	for _, v := range set.views {
		if v.recErr != nil {
			return failf(exitNotReady, "%v", v.recErr)
		}
	}
	devs := set.devices()
	switch {
	case len(devs) == 0:
	case tenant == "":
		l := (&layout{}).line("already signed in to " + origin + ".").gap()
		l.say("Sign out first (add --local if the server no longer accepts the device):").alone(a.command("logout", origin))
		l.say("Or, to add another tenant, name it:").alone(a.command("login", origin, "--tenant", "<slug>"))
		return &exitError{code: exitFailed, msg: l.String()}
	default:
		var cs []candidate
		for _, v := range devs {
			cs = append(cs, candidate{set: &set, v: v})
		}
		older, err := a.labelAll(ctx, cs, epoch)
		if err != nil {
			return err
		}
		if older {
			return a.failThen(exitFailed, "already signed in to "+origin+".\nThis Agent Fleet does not support --tenant.",
				"Sign out first (add --local if the server no longer accepts the device):", "logout", origin)
		}
		set = a.store.inspectOrigin(origin)
		if v := set.bySlug(tenant); v != nil {
			return a.failThen(exitFailed, "already signed in to "+origin+" as tenant "+tenant+".",
				"Sign out of it first:", "logout", origin, "--tenant", tenant)
		}
	}
	// A login that is running now would register a device of its own.
	rel, err := a.store.lock(a.store.originDir(origin), "login.lock", 0)
	if errors.Is(err, errLocked) {
		return failf(exitFailed, "another login to %s is in progress", origin)
	}
	if err != nil {
		return err
	}
	rel()
	return nil
}

// loginArgs is the login command of this attempt.
func loginArgs(origin, tenant string) []string {
	if tenant == "" {
		return []string{"login", origin}
	}
	return []string{"login", origin, "--tenant", tenant}
}

// The exchange's refusals that another login fixes; registerDevice adds the command, which needs
// the tenant.
var (
	errApprovalRefused  = failf(exitRefused, "the approval was not accepted (it lives 30 seconds and works once).")
	errSigninUnaccepted = failf(exitRefused, "sign-in: the server does not accept this device (revoked, expired, or the clock is far off).")
)

// errStoreReset is what a login ends with when the store's epoch is not the one it started under.
var errStoreReset = failf(exitFailed, "the helper's files were reset while the approval was open (uninstall); nothing was registered.")

// registerDevice is the sequence after the approval, under the locks (steps a to f of the
// addendum). The key has been in memory since the start.
func (a *app) registerDevice(ctx context.Context, origin, tenant, epoch, code string, pub ed25519.PublicKey, priv ed25519.PrivateKey) error {
	ls := &lockSet{}
	defer ls.release()
	// a. Locks and re-reading. Order: store, origin, the slot's, known_hosts.
	rel, err := a.store.lockStore(5 * time.Second)
	if err != nil {
		return failf(exitFailed, "%v", err)
	}
	ls.add(rel)
	if rel, err = a.store.lockOriginFile(origin, 5*time.Second); err != nil {
		return failf(exitFailed, "%v", err)
	}
	ls.add(rel)
	if rel, err = a.store.lockSlot(a.store.primarySlot(origin), 0); errors.Is(err, errLocked) {
		return failf(exitFailed, "another login to %s is in progress", origin)
	} else if err != nil {
		return err
	}
	ls.add(rel)
	// The epoch is compared first, before anything is read or written.
	if cur, err := a.store.readEpoch(); err != nil || cur != epoch {
		return a.then(errStoreReset, "Run login again:", loginArgs(origin, tenant)...)
	}
	set := a.store.inspectOrigin(origin)
	if set.claimErr != nil {
		return failf(exitNotReady, "%v", set.claimErr)
	}
	for _, v := range set.views {
		if v.recErr != nil {
			return failf(exitNotReady, "%v", v.recErr)
		}
	}
	switch {
	case tenant != "" && set.bySlug(tenant) != nil:
		return a.failThen(exitFailed, "already signed in to "+origin+" as tenant "+tenant+"; nothing was registered.",
			"Sign out of it first:", "logout", origin, "--tenant", tenant)
	case tenant == "" && len(set.devices()) > 0:
		return a.failThen(exitFailed, "another sign-in to "+origin+" finished while the approval was open; nothing was registered.",
			"To sign in for another tenant as well, name it:", "login", origin, "--tenant", "<slug>")
	}

	// b. The exchange, under those locks. No key and no record of the new device are on disk yet.
	ans, err := a.exchange(ctx, origin, code, pub, priv)
	if err == errApprovalRefused {
		return a.then(err, "Run login again:", loginArgs(origin, tenant)...)
	}
	if err == errSigninUnaccepted {
		return a.then(err, "Check this computer's clock, then run login again:", loginArgs(origin, tenant)...)
	}
	if err != nil {
		return err
	}
	d := device{Origin: origin, DeviceID: ans.DeviceID, Name: cleanDeviceName(ans.Name), Fingerprint: ans.Fingerprint,
		Alias: hostAlias(origin), Created: a.now().UTC()}
	fail := func(err error) error {
		a.compensate(d, priv)
		return err
	}

	// c. Check the answer.
	if want := fingerprintOf(sshKeyBlob("ssh-ed25519", pub)); ans.Fingerprint != want {
		return fail(failf(exitFailed, "the server registered a different key than ours; not storing it"))
	}
	lab, err := parseLabels(ans.MembershipID, ans.Tenant)
	if err != nil {
		return fail(err)
	}
	switch {
	case lab == nil && tenant != "":
		return fail(a.failThen(exitFailed, "this Agent Fleet does not name the tenant of a device, so --tenant cannot be honoured; the new device was removed.",
			"Update the server, or sign in without --tenant:", "login", origin))
	case lab != nil && tenant != "" && lab.tenant != tenant:
		return fail(failf(exitFailed, "the approval was for tenant %s, not %s; the new device was removed", lab.tenant, tenant))
	case lab != nil && set.byMembership(lab.membership) != nil:
		return fail(failf(exitFailed, "this computer is signed in to %s as that tenant already (under another name); the new device was removed", origin))
	case lab != nil && set.bySlug(lab.tenant) != nil:
		return fail(failf(exitFailed, "this computer already has a device for a tenant named %s at %s; the new device was removed", lab.tenant, origin))
	}

	// e. The slot: the first row that fits. known_hosts.lock is the last of the order, so a tenant's
	// slot lock is taken before it: the placement is made once under known_hosts.lock, that lock is
	// let go, the slot is locked, known_hosts.lock is taken again and the placement is checked to be
	// the same.
	placeUnderKnownHosts := func() (placement, func(), error) {
		kh, err := a.store.lockKnownHosts(5 * time.Second)
		if err != nil {
			return placement{}, nil, failf(exitFailed, "%v", err)
		}
		set.owners, set.ownersErr = a.store.readOwners()
		if set.ownersErr != nil {
			kh()
			return placement{}, nil, failf(exitFailed, "%v", set.ownersErr)
		}
		pl, err := a.placeDevice(ctx, &set, origin, lab, d, priv)
		if err != nil {
			kh()
			return placement{}, nil, err
		}
		return pl, kh, nil
	}
	pl, kh, err := placeUnderKnownHosts()
	if err != nil {
		return fail(err)
	}
	if !pl.sd.primary {
		kh()
		if err := a.store.ensureSlotDir(pl.sd); err != nil {
			return fail(failf(exitFailed, "%v", err))
		}
		rel, err := a.store.lockSlot(pl.sd, 0)
		if err != nil {
			return fail(failf(exitFailed, "%v", err))
		}
		ls.add(rel)
		again, kh2, err := placeUnderKnownHosts()
		if err != nil {
			return fail(err)
		}
		if again.sd.dir != pl.sd.dir || again.alias != pl.alias {
			kh2()
			return fail(a.failThen(exitFailed, "the helper's files changed while the device was being placed; the new device was removed.",
				"Run login again:", loginArgs(origin, tenant)...))
		}
		pl, kh = again, kh2
	}
	ls.add(kh)
	if lab != nil {
		d.Membership, d.Tenant, d.Slot = lab.membership, lab.tenant, lab.tenant
		d.Alias = pl.alias
	}

	// f. The write order: the key, the record, for the primary the claim, then the owner line.
	if err := a.writeDevice(&set, pl, d, priv, lab); err != nil {
		return fail(failf(exitFailed, "cannot store the device key: %v", err))
	}
	done := (&layout{}).gap().line("OK  Signed in").detail("Device: %s (%s)", visible(d.Name), visible(d.Fingerprint))
	if lab != nil {
		done.detail("Tenant: %s", lab.tenant)
	}
	done.show(a.stdout)
	ownerOK := !pl.ownerPending
	ls.release()
	d.dir = pl.sd.dir
	return a.afterLogin(ctx, d, priv, pl.sd, epoch, ownerOK)
}

// placement is where a new device goes and what is written with it.
type placement struct {
	sd           slotDir
	alias        string
	claim        bool // write origin.json
	owner        bool // write the alias's owner line
	ownerPending bool // the alias is pinned and its owner could not be confirmed: `trust` finishes it
}

// placeDevice is step e. The slot table, read under origin.lock and known_hosts.lock.
func (a *app) placeDevice(ctx context.Context, set *originSet, origin string, lab *labels, d device, priv ed25519.PrivateKey) (placement, error) {
	primary := a.store.primarySlot(origin)
	if lab == nil {
		// An older server: a single unlabelled device, no claim, no owner line (as 0.1.x).
		if set.claim != nil {
			return placement{}, failf(exitFailed, "the server did not name the tenant of this device, and this address has a claim; the new device was removed")
		}
		if _, has := set.owners[hostAlias(origin)]; has {
			return placement{}, failf(exitFailed, "the server did not name the tenant of this device, and the name %s has an owner in the helper's files; the new device was removed", hostAlias(origin))
		}
		return placement{sd: primary, alias: hostAlias(origin)}, nil
	}
	n := owner{origin: origin, membership: lab.membership}
	// The host-key answers about this device are checked against the binding the exchange gave.
	d.Membership = lab.membership
	prim := set.primary()
	originAlias := hostAlias(origin)
	ownerO, hasOwner := set.owners[originAlias]
	claim := set.claim
	_, pinKey, pinned, err := a.store.pinnedLines(originAlias)
	if err != nil {
		return placement{}, failf(exitFailed, "%v", err)
	}
	inTenants := func() (placement, error) { return a.placeTenant(set, origin, lab) }
	toPrimary := func(pl placement) placement {
		pl.sd, pl.alias, pl.claim = primary, originAlias, claim == nil
		return pl
	}

	switch {
	case prim != nil && (prim.hasRecord() || prim.recErr != nil):
		return inTenants()
	case claim != nil && hasOwner && (claim.PrimaryMembership != ownerO.membership || ownerO.origin != origin):
		return placement{}, failf(exitFailed, "the helper's store contradicts itself: the claim on %s names one tenant and the owner of %s another; the new device was removed. Only `uninstall` resets a claim", origin, originAlias)
	case claim != nil && claim.PrimaryMembership == lab.membership:
		pl := toPrimary(placement{})
		switch {
		case hasOwner:
		case !pinned:
			pl.owner = true
		default:
			// A pin with no owner (an interrupted migration): the signed host key decides.
			if ans, err := a.fetchHostKey(ctx, d, priv); err == nil && ans.state == "trusted" && ans.key == pinKey {
				pl.owner = true
			} else {
				pl.ownerPending = true
			}
		}
		return pl, nil
	case claim != nil:
		return inTenants()
	case hasOwner && ownerO == n:
		return toPrimary(placement{}), nil
	case hasOwner:
		return inTenants()
	case pinned:
		ans, err := a.fetchHostKey(ctx, d, priv)
		switch {
		case err != nil || ans.state != "trusted":
			return placement{}, a.failThen(exitFailed, "cannot tell whether the key pinned for "+origin+" is this tenant's (the server gave no host key); nothing is guessed, and the new device was removed.",
				"Run login again when the Workspace has started:", loginArgs(origin, lab.tenant)...)
		case ans.key == pinKey:
			pl := toPrimary(placement{})
			pl.owner = true
			return pl, nil
		}
		return inTenants()
	}
	pl := toPrimary(placement{})
	pl.owner = true
	return pl, nil
}

// placeTenant picks tenants/<slug32>-<h8> and checks that nothing there belongs to someone else.
func (a *app) placeTenant(set *originSet, origin string, lab *labels) (placement, error) {
	sd := a.store.tenantSlot(origin, lab.tenant, lab.membership)
	alias := tenantAlias(origin, lab.tenant, lab.membership)
	collide := func(why string) (placement, error) {
		return placement{}, failf(exitFailed, "%s; nothing was replaced and the new device was removed", why)
	}
	if a.store.checkChain(sd.dir) == nil {
		cur := a.store.inspectSlot(sd, set.claim, set.claimErr, set.owners, set.ownersErr)
		if cur.hasRecord() || cur.recErr != nil {
			return collide("the folder for this tenant holds another device")
		}
		if cur.problem != "" && cur.recErr == nil && !cur.hasRecord() {
			return collide("the folder for this tenant has a damaged slot.json")
		}
		if cur.meta != nil && (cur.meta.Origin != origin || cur.meta.Membership != lab.membership) {
			return collide("the folder for this tenant belongs to another tenant (" + cur.meta.Slug + ")")
		}
	}
	_, _, pinned, err := a.store.pinnedLines(alias)
	if err != nil {
		return placement{}, failf(exitFailed, "%v", err)
	}
	if o, has := set.owners[alias]; has && (o.origin != origin || o.membership != lab.membership) {
		return collide("the name " + alias + " belongs to another tenant")
	} else if !has && pinned {
		return collide("the name " + alias + " is pinned with no owner")
	}
	return placement{sd: sd, alias: alias, owner: true}, nil
}

// writeDevice is step f's writes; an error removes what was written, in the reverse order.
func (a *app) writeDevice(set *originSet, pl placement, d device, priv ed25519.PrivateKey, lab *labels) (err error) {
	var undo []func()
	defer func() {
		if err != nil {
			for i := len(undo) - 1; i >= 0; i-- {
				undo[i]()
			}
		}
	}()
	if err := a.store.ensureSlotDir(pl.sd); err != nil {
		return err
	}
	if !pl.sd.primary {
		// A slot.json of this very binding is the tenant's own and stays when a later write fails.
		if have, _ := a.store.readSlotMeta(pl.sd); have == nil {
			if err := a.store.writeSlotMeta(pl.sd, slotMeta{Origin: d.Origin, Membership: lab.membership, Slug: lab.tenant}); err != nil {
				return err
			}
			undo = append(undo, func() { _ = os.Remove(pl.sd.metaPath()) })
		}
	}
	if err := a.store.writeKey(pl.sd, priv); err != nil {
		return err
	}
	undo = append(undo, func() { _ = os.Remove(pl.sd.keyPath()) })
	if err := a.store.writeRecord(pl.sd, d); err != nil {
		return err
	}
	undo = append(undo, func() { _ = os.Remove(pl.sd.recordPath()) })
	if pl.claim {
		if err := a.store.writeClaim(d.Origin, originClaim{PrimaryMembership: lab.membership, PrimaryTenant: lab.tenant}); err != nil {
			return err
		}
		undo = append(undo, func() { _ = os.Remove(a.store.claimPath(d.Origin)) })
	}
	if pl.owner {
		if err := a.store.setOwnerLocked(pl.alias, owner{origin: d.Origin, membership: lab.membership}, "", nil); err != nil {
			return err
		}
	}
	return nil
}

// compensate revokes a device that was registered but cannot be stored, with its own key, in a
// separate short context that Ctrl-C does not cancel. When that cannot be confirmed, it says which
// device to remove in the Console, where an unused device expires after 30 days.
func (a *app) compensate(d device, priv ed25519.PrivateKey) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := a.revokeWithKey(ctx, d, priv); err == nil {
		(&layout{}).say("The device that was just registered was revoked again.").show(a.stdout)
		return
	}
	(&layout{}).say("The device %q (%s) was registered but could not be stored, and revoking it was not confirmed. Revoke it in the Console (Devices); an unused device expires in 30 days.", d.Name, d.Fingerprint).show(a.stdout)
}

// inRemoteShell reports whether this process was started from an SSH session: sshd sets
// SSH_CONNECTION (and SSH_TTY when it gave the session a terminal). Only a hint rests on it, so
// a false answer (a container or cloud desktop that sets neither) costs a missing line, and a
// stale variable inherited into a local shell costs one extra line; nothing else changes.
func (a *app) inRemoteShell() bool {
	getenv := a.getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	return getenv("SSH_CONNECTION") != "" || getenv("SSH_TTY") != ""
}

// remoteShellGuide says what a member in a remote shell cannot guess from the browser's "Unable to
// connect": the approval returns to 127.0.0.1 of this machine, and the one supported way to
// complete it from another computer is a tunnel to that port. The member's login name and the name
// they use for this host are not known here, hence the placeholders. The tunnel must listen on the
// member's own loopback only: the bind address is written out because a bare -L follows
// GatewayPorts, and a GatewayPorts yes in the member's ssh_config would open the callback port to
// the network. The guide says so too.
func remoteShellGuide(l *layout, page string, port int) {
	l.say("This looks like a remote shell (SSH_CONNECTION or SSH_TTY is set). The approval comes back to 127.0.0.1:%d on THIS machine, so a browser on another computer cannot finish it by itself.", port).gap()
	l.say("The simplest way is to run login on the computer you sit at instead. If you cannot, and nobody else logs in to this machine, forward the port:").gap()
	l.say("1. On your own computer, run this, keeping the 127.0.0.1: in front:")
	l.alone(fmt.Sprintf("ssh -L 127.0.0.1:%d:127.0.0.1:%d <user>@<this host>", port, port))
	l.say("2. Open this address in the browser on your own computer:").alone(page)
	l.say("3. Press \"Allow\" there only if you just ran af-ssh-helper login yourself. Then end that tunnel, and never add -g to it.").gap()
}

// afterLogin pins the host key when the server already knows it and nothing is pinned, and prints
// what to do next. It never changes an existing pin: only `trust --replace` does. The key is
// fetched without any lock; it is written only under the locks again, after the store's epoch, the
// device's record and the alias's owner line are found as they were when the key was asked for, so
// a stale answer can neither recreate known_hosts after an `uninstall` nor put this device's pin
// on an alias another one has taken since.
func (a *app) afterLogin(ctx context.Context, d device, priv ed25519.PrivateKey, sd slotDir, epoch string, ownerOK bool) error {
	pinned := false
	before, _ := a.store.readOwners()
	ans, err := a.fetchHostKey(ctx, d, priv)
	if a.afterFetch != nil {
		a.afterFetch()
	}
	if err == nil && ans.state == "trusted" && ownerOK {
		switch perr := a.pinFirst(d, sd, ans.key, epoch, before); {
		case perr == nil:
			(&layout{}).detail("Host key pinned: %s", ans.fingerprint).show(a.stdout)
			pinned = true
		case errors.Is(perr, errAlreadyPinned):
			pinned = true
		case errors.Is(perr, errStoreMoved):
			(&layout{}).gap().say("The helper's files changed while the host key was being fetched; nothing was pinned.").show(a.stdout)
		}
	}
	// An answer for another membership than the device's own is not "not ready": the device is
	// registered and kept, nothing is pinned, and login ends 1 with the reason.
	if errors.Is(err, errBindingMismatch) {
		(&layout{}).gap().say("The device is registered, but no host key was pinned: %s.", errBindingMismatch.Error()).show(a.stdout)
		return errBindingMismatch
	}
	// The sign-in itself worked, so login still ends 0; only the reason it did not pin is added.
	var ee *exitError
	if errors.As(err, &ee) && (ee.code == exitNotReady || errors.Is(err, errHostKeyInterrupted)) {
		// The reason alone: the command it carries is in the steps below.
		reason, _, _ := strings.Cut(ee.msg, "\n")
		(&layout{}).gap().say("%s", reason).show(a.stdout)
	}
	trust := a.command(deviceArgs("trust", d)...)
	config := a.command(deviceArgs("config", d, "--write")...)
	next := (&layout{}).gap()
	switch {
	case !ownerOK:
		next.line("Next:").gap()
		next.say("1. Record this device as the owner of the key pinned for %s:", d.Origin).alone(trust)
		next.say("2. Add it to OpenSSH:").alone(config)
	case !pinned:
		next.line("Next:").gap()
		next.say("1. Start your Workspace once if it has never run, then pin its host key:").alone(trust)
		next.say("2. Add it to OpenSSH:").alone(config)
	default:
		next.line("Next: add it to OpenSSH").alone(config)
	}
	next.show(a.stdout)
	return nil
}

// errStoreMoved: the files a pin depends on are not what they were when the key was fetched.
var errStoreMoved = errors.New("the store changed")

// pinFirst writes the first pin of a new device under the locks, after the checks above.
func (a *app) pinFirst(d device, sd slotDir, key, epoch string, before map[string]owner) error {
	ls, err := a.store.lockChain(d.Origin, &sd, true, 5*time.Second)
	if err != nil {
		return err
	}
	defer ls.release()
	if cur, err := a.store.readEpoch(); err != nil || cur != epoch {
		return errStoreMoved
	}
	rec, err := a.store.loadRecord(sd)
	if err != nil || rec.DeviceID != d.DeviceID || rec.Fingerprint != d.Fingerprint {
		return errStoreMoved
	}
	now, err := a.store.readOwners()
	if err != nil {
		return errStoreMoved
	}
	b, bHas := before[d.Alias]
	n, nHas := now[d.Alias]
	if bHas != nHas || b != n {
		return errStoreMoved
	}
	return a.store.pinLocked(d.Alias, key, nil)
}

// exchangeAnswer is the sign-in answer as it came, not yet vetted for its labels.
type exchangeAnswer struct {
	DeviceID     string `json:"device_id"`
	Name         string `json:"name"`
	Fingerprint  string `json:"fingerprint"`
	MembershipID string `json:"membership_id"`
	Tenant       string `json:"tenant"`
}

// exchange trades the approval code for a registered device, signing the request so the code
// alone is no use to anyone who saw it.
func (a *app) exchange(ctx context.Context, origin, code string, pub ed25519.PublicKey, priv ed25519.PrivateKey) (exchangeAnswer, error) {
	if err := checkOrigin(origin); err != nil {
		return exchangeAnswer{}, failf(exitUsage, "refusing to send the sign-in signature: %v", err)
	}
	sig := ed25519.Sign(priv, signinMessage(code, origin))
	body, _ := json.Marshal(map[string]string{
		"code":       code,
		"public_key": sshPublicLine(pub),
		"signature":  base64.StdEncoding.EncodeToString(sig),
	})
	res, err := a.send(ctx, http.MethodPost, origin+"/ssh/login/exchange", nil, body)
	if err != nil {
		var old *tooOldError
		if errors.As(err, &old) {
			return exchangeAnswer{}, failf(exitTooOld, "%v", err)
		}
		return exchangeAnswer{}, failf(exitNetwork, "cannot reach %s: %v", origin, err)
	}
	if res.status != http.StatusOK {
		switch res.code() {
		case "invalid_code", "invalid_request":
			return exchangeAnswer{}, errApprovalRefused
		}
		if res.status == http.StatusUnauthorized {
			return exchangeAnswer{}, errSigninUnaccepted
		}
		return exchangeAnswer{}, explainRefusal("sign-in", res)
	}
	var out exchangeAnswer
	if err := json.Unmarshal(res.body, &out); err != nil || !validDeviceID(out.DeviceID) {
		return exchangeAnswer{}, failf(exitFailed, "the server's sign-in answer is not understood")
	}
	return out, nil
}

// validDeviceID keeps an id that goes into a header and a file to a plain token.
func validDeviceID(id string) bool {
	return id != "" && len(id) <= 64 && strings.Trim(id, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789_-.") == ""
}

func cleanDeviceName(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > 64 {
		s = string(r[:64])
	}
	if s == "" {
		s = "device"
	}
	return s
}

func randomURLString(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// callbackHandler accepts exactly one valid GET /callback on this loopback port: the right host
// header (a DNS-rebinding page would send another), the state of this attempt, and a code.
// Anything else is refused and the wait goes on, so a stray request cannot cancel the sign-in.
func callbackHandler(state string, port int, out chan<- string) http.Handler {
	wantHost := "127.0.0.1:" + strconv.Itoa(port)
	var mu sync.Mutex
	received := false
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'none'")
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		q := r.URL.Query()
		if r.Method != http.MethodGet || r.URL.Path != "/callback" || r.Host != wantHost ||
			len(q["state"]) != 1 || len(q["code"]) != 1 ||
			subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(state)) != 1 ||
			!plausibleCode(q.Get("code")) {
			http.Error(w, "not a sign-in for this helper", http.StatusBadRequest)
			return
		}
		// The first valid callback moves the state once; every later one is refused, whatever
		// the channel is doing.
		mu.Lock()
		first := !received
		received = true
		mu.Unlock()
		if !first {
			http.Error(w, "already received", http.StatusConflict)
			return
		}
		fmt.Fprintln(w, "Signed in. You can close this tab and go back to the terminal.")
		out <- q.Get("code")
	})
}

func plausibleCode(c string) bool {
	return c != "" && len(c) <= 512 && strings.Trim(c, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789_-.~") == ""
}

// openBrowser starts the system's URL handler without a shell, so the address is one argument.
func openBrowser(target string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", target)
	case "darwin":
		cmd = exec.Command("open", target)
	default:
		cmd = exec.Command("xdg-open", target)
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}
