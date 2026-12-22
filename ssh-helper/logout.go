package main

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// revoke asks the server to revoke this device. It returns nil only when the server said
// {"revoked":true}; every other result is an *exitError whose code says why, so a failure is never
// reported as a revocation.
func (a *app) revoke(ctx context.Context, d device) error {
	key, err := a.store.loadKeyLocked(d)
	if err != nil {
		return failf(exitNotReady, "the device key cannot be used: %v", err)
	}
	return a.revokeWithKey(ctx, d, key)
}

// revokeWithKey is revoke for a caller that holds the key already (the sign-in's own compensation).
func (a *app) revokeWithKey(ctx context.Context, d device, key ed25519.PrivateKey) error {
	res, err := a.signedCall(ctx, d, key, purposeLogout, http.MethodPost, "/ssh/logout")
	if err != nil {
		var old *tooOldError
		var ne *netError
		switch {
		case errors.As(err, &old):
			return failf(exitTooOld, "%v", err)
		case errors.As(err, &ne):
			return failf(exitNetwork, "cannot reach %s: %v", d.Origin, err)
		}
		return failf(exitFailed, "%v", err)
	}
	if res.status == http.StatusOK {
		var w struct {
			Revoked bool `json:"revoked"`
		}
		if json.Unmarshal(res.body, &w) == nil && w.Revoked {
			return nil
		}
		return failf(exitRefused, "the server's answer did not confirm the revocation")
	}
	return explainRefusal("logout", res)
}

func exitCodeOf(err error) int {
	var ee *exitError
	if errors.As(err, &ee) {
		return ee.code
	}
	return exitFailed
}

const unconfirmedHint = "The device was NOT confirmed revoked. It stays valid until it is revoked in the Console (Devices)."

// cmdLogout revokes a device on the server and only then deletes its key. When the server cannot
// confirm, it says so and leaves the key; --local deletes it anyway. A device that this machine
// holds no usable label for, and a key with no record, are named with --fingerprint.
func (a *app) cmdLogout(ctx context.Context, args []string) error {
	var local bool
	var tenant, fp string
	pos, err := parseFlags(args, map[string]*bool{"local": &local}, map[string]*string{"tenant": &tenant, "fingerprint": &fp})
	if err != nil {
		return err
	}
	arg, err := oneOrigin(pos)
	if err != nil {
		return err
	}
	c, err := a.pick(arg, pickOpts{tenant: tenant, fingerprint: fp, manage: true})
	if err != nil {
		return err
	}
	origin := c.origin()
	if origin == "" {
		return a.failThen(exitUsage, "the address of this key cannot be told from its folder ("+visible(c.v.slot.dir)+").",
			"Name it:", "logout", "<address>", "--fingerprint", c.fp())
	}
	sd := c.v.slot
	// The locks are held from reading the device to deleting it: a login or a second logout cannot
	// swap the device while the server is being asked about the old one.
	ls, err := a.store.lockChain(origin, &sd, false, 2*time.Second)
	if err != nil {
		return failf(exitFailed, "%v", err)
	}
	defer ls.release()
	cur, err := a.recheck(c)
	if err != nil {
		return err
	}
	v := cur.v
	// Whatever was chosen, a fingerprint that shows in two slots of the address is not removed on
	// the helper's guess which one is meant.
	if dup := a.sameFingerprintElsewhere(cur); dup != "" {
		return failf(exitFailed, "the fingerprint %s is also in %s; nothing is removed automatically. Remove the one you mean by its folder", visible(c.fp()), visible(dup))
	}
	d := v.rec
	switch {
	case v.state == stOrphan:
		if err := a.store.removeOwned(sd.dir); err != nil {
			return err
		}
		done := (&layout{}).line("OK  Deleted a key with no record from this machine")
		done.detail("Server: %s", origin).detail("Key:    %s", v.keyFP).show(a.stdout)
		return nil
	case v.recErr != nil:
		if !local {
			err := failf(exitNotReady, "%v", v.recErr)
			if sel := cur.selector(true); sel != nil {
				return a.then(err, "To remove it from this computer:", append(append([]string{"logout"}, sel...), "--local")...)
			}
			return err
		}
		d = device{Origin: origin}
	}
	if local {
		if err := a.store.removeOwned(sd.dir); err != nil {
			return err
		}
		done := (&layout{}).line("OK  Deleted the device key from this machine").detail("Server: %s", origin)
		done.gap().say("The server was not asked: the device stays valid until it is revoked in the Console.").show(a.stdout)
		return nil
	}
	if err := a.revoke(ctx, d); err != nil {
		l := (&layout{}).line("Could not confirm the revocation: " + err.Error()).gap()
		l.say("%s", unconfirmedHint).say("The key is still on this machine.")
		if sel := cur.selector(true); sel != nil {
			l.say("To delete it anyway:").alone(a.command(append(append([]string{"logout"}, sel...), "--local")...))
		}
		l.show(a.stdout)
		return failf(exitCodeOf(err), "logout not confirmed")
	}
	if err := a.store.removeOwned(sd.dir); err != nil {
		return err
	}
	(&layout{}).line("OK  Signed out").say("The server revoked this device and its key was deleted. The pinned host key was kept.").show(a.stdout)
	return nil
}

// recheck reads the selected slot again under the locks and stops when it is not what was listed:
// the record's device id and fingerprint, and for a key with no record or a quarantined device the
// fingerprint of the key file and whether a record exists.
func (a *app) recheck(c candidate) (candidate, error) {
	changed := failf(exitFailed, "changed while you were choosing; run it again")
	set := a.store.inspectOrigin(c.origin())
	for i := range set.views {
		v := &set.views[i]
		if v.slot.dir != c.v.slot.dir {
			continue
		}
		if v.state != c.v.state || v.keyFP != c.v.keyFP || v.rec.DeviceID != c.v.rec.DeviceID || v.rec.Fingerprint != c.v.rec.Fingerprint {
			return candidate{}, changed
		}
		return candidate{set: &set, v: v}, nil
	}
	return candidate{}, changed
}

// sameFingerprintElsewhere names the folder of another slot of the address that shows the same
// fingerprint.
func (a *app) sameFingerprintElsewhere(c candidate) string {
	for _, v := range c.set.views {
		if v.slot.dir == c.v.slot.dir {
			continue
		}
		for _, mine := range c.fps() {
			if v.keyFP == mine || v.rec.Fingerprint == mine {
				return v.slot.dir
			}
		}
	}
	return ""
}

// cmdUninstall revokes every device it can reach, then removes the helper's files. A revocation
// it cannot confirm is reported and does not stop the removal: the member asked for it gone.
func (a *app) cmdUninstall(ctx context.Context, args []string) error {
	var keepKnown bool
	pos, err := parseFlags(args, map[string]*bool{"keep-known-hosts": &keepKnown}, nil)
	if err != nil {
		return err
	}
	if len(pos) != 0 {
		return a.usageError("uninstall [--keep-known-hosts]")
	}
	// store.lock is held for the whole run. The epoch is replaced before anything is removed, so a
	// login that is waiting in a browser fails closed when it comes back; if that cannot be done,
	// nothing is touched.
	// Also when the store does not exist yet: a first login may be waiting in its browser having
	// read no epoch, and it must find one that is not its own. lockStore creates the store's root.
	rel, err := a.store.lockStore(5 * time.Second)
	if err != nil {
		return failf(exitFailed, "uninstall stopped: %v", err)
	}
	defer rel()
	token, err := newEpochToken()
	if err == nil {
		err = a.store.writeEpoch(token)
	}
	if err != nil {
		return failf(exitFailed, "uninstall stopped before removing anything: the store's epoch could not be replaced: %v", err)
	}
	dirs, err := a.store.originDirs()
	if err != nil {
		return err
	}
	sort.Strings(dirs)
	var unconfirmed, busy []string
	for _, dir := range dirs {
		name := filepath.Base(dir)
		origin := a.store.originOfFolder(dir)
		// Each address is handled under origin.lock and every slot's lock, in sorted order, from
		// reading a device to deleting it, so a login that finishes meanwhile is neither skipped nor
		// deleted without being revoked.
		ls := &lockSet{}
		var lockErr error
		if rel, err := a.store.lock(dir, "origin.lock", 2*time.Second); err != nil {
			lockErr = err
		} else {
			ls.add(rel)
		}
		set := a.store.inspectDir(origin, dir)
		for _, v := range set.views {
			if lockErr != nil {
				break
			}
			if a.store.checkChain(v.slot.dir) != nil {
				continue
			}
			rel, err := a.store.lock(v.slot.dir, "login.lock", 2*time.Second)
			if err != nil {
				lockErr = err
				break
			}
			ls.add(rel)
		}
		if lockErr != nil {
			ls.release()
			busy = append(busy, name)
			fmt.Fprintf(a.stdout, "Skipped %s: %v\n", name, busyMsg(lockErr, name))
			continue
		}
		// Read again under the locks: what was listed before them may have changed.
		set = a.store.inspectDir(origin, dir)
		for _, v := range set.views {
			switch {
			case v.state == stOrphan:
				unconfirmed = append(unconfirmed, name+" (a key with no record, "+v.keyFP+")")
			case v.recErr != nil:
				unconfirmed = append(unconfirmed, name)
			case v.hasRecord():
				who := v.rec.Origin
				if v.rec.Membership != "" {
					who += " tenant " + v.rec.Tenant
				}
				if err := a.revoke(ctx, v.rec); err == nil {
					fmt.Fprintf(a.stdout, "Revoked the device for %s.\n", who)
				} else {
					unconfirmed = append(unconfirmed, who+" "+visible(v.rec.Fingerprint))
					// The reason alone: what it may suggest to run is being removed.
					reason, _, _ := strings.Cut(err.Error(), "\n")
					fmt.Fprintf(a.stdout, "Could not confirm the revocation for %s: %s\n", who, reason)
				}
			}
		}
		var rmErr error
		for i := len(set.views) - 1; i >= 0; i-- {
			if err := a.store.removeSlotFiles(set.views[i].slot, true); err != nil && rmErr == nil {
				rmErr = err
			}
		}
		if err := a.store.removeOwnedFile(filepath.Join(dir, "origin.json")); err != nil && rmErr == nil {
			rmErr = err
		}
		_ = os.Remove(filepath.Join(dir, "tenants")) // only when empty: lock files stay
		ls.release()
		if rmErr != nil {
			return rmErr
		}
	}
	if len(unconfirmed) > 0 {
		l := (&layout{}).say("%s Revoke it in the Console:", unconfirmedHint)
		for _, who := range unconfirmed {
			l.detail("%s", who)
		}
		l.show(a.stdout)
	}
	if len(busy) > 0 {
		return a.failThen(exitFailed, "uninstall stopped: a login or logout is running for "+strings.Join(busy, ", ")+".",
			"Finish it, then run uninstall again:", a.args...)
	}
	_ = os.Remove(dirJoin(a.store.root, "origins"))
	if !keepKnown {
		// Under the pin lock, so a pin being written is not cut in half. The lock files themselves
		// stay: deleting a held lock file would let the next process lock a different one.
		if release, err := a.store.lockOpt(a.store.root, "known_hosts.lock", 5*time.Second, false); err == nil {
			err := os.Remove(a.store.knownHostsPath())
			release()
			if err != nil && !os.IsNotExist(err) {
				return err
			}
		} else if errors.Is(err, fs.ErrNotExist) {
			if err := os.Remove(a.store.knownHostsPath()); err != nil && !os.IsNotExist(err) {
				return err
			}
		} else {
			return err
		}
	}
	if path, err := a.sshConfigPath(); err == nil {
		if removed, err := removeSSHBlocks(path); err != nil {
			fmt.Fprintf(a.stdout, "Could not clean %s: %v\n", path, err)
		} else if removed > 0 {
			fmt.Fprintf(a.stdout, "Removed %d af-ssh-helper block(s) from %s.\n", removed, path)
		}
	}
	_ = os.Remove(a.store.root) // only when empty: a kept known_hosts keeps its folder
	fmt.Fprintln(a.stdout, "OK  Removed the helper's keys and settings.")
	if a.goos == "windows" {
		(&layout{}).say("Windows cannot delete a running program. Delete this file yourself:").alone(visible(a.exe)).show(a.stdout)
		return nil
	}
	if a.exe != "" {
		// Under the update lock, so an update that has just checked the program cannot put it
		// back; the lock file stays, as every lock file does.
		release, err := lockPath(updateLockPath(a.exe), 5*time.Second, true)
		if err != nil {
			fmt.Fprintf(a.stdout, "Could not delete %s: an update is running (%v)\n", visible(a.exe), err)
			return nil
		}
		defer release()
		if err := os.Remove(a.exe); err != nil {
			fmt.Fprintf(a.stdout, "Could not delete %s: %v\n", visible(a.exe), err)
		} else {
			fmt.Fprintf(a.stdout, "Deleted %s.\n", visible(a.exe))
		}
	}
	return nil
}
