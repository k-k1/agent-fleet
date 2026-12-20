package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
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

// cmdLogout revokes this device on the server and only then deletes the key. When the server
// cannot confirm, it says so and leaves the key; --local deletes it anyway.
func (a *app) cmdLogout(ctx context.Context, args []string) error {
	var local bool
	pos, err := parseFlags(args, map[string]*bool{"local": &local}, nil)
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
	dir := a.store.originDir(origin)
	if err := a.store.checkChain(dir); errors.Is(err, fs.ErrNotExist) {
		return failf(exitNotReady, "not signed in to %s", origin)
	} else if err != nil {
		return err
	}
	// The origin's lock is held from reading the device to deleting it: a login or a second logout
	// cannot swap the device while the server is being asked about the old one.
	release, err := a.store.lockOrigin(dir, 2*time.Second, true)
	if err != nil {
		return failf(exitFailed, "%v", err)
	}
	defer release()
	d, err := a.store.loadDevice(origin)
	if errors.Is(err, errNotSignedIn) {
		return failf(exitNotReady, "not signed in to %s", origin)
	}
	if err != nil {
		if !local {
			return failf(exitNotReady, "%v; run logout --local to remove it", err)
		}
		d = device{Origin: origin}
	}
	if local {
		if err := a.store.removeOwned(dir); err != nil {
			return err
		}
		fmt.Fprintf(a.stdout, "Deleted the device key for %s from this machine. The server was not asked: the device stays valid until it is revoked in the Console.\n", origin)
		return nil
	}
	if err := a.revoke(ctx, d); err != nil {
		fmt.Fprintf(a.stdout, "Could not confirm the revocation: %s\n%s\nThe key is still on this machine. To delete it anyway: af-ssh-helper logout %s --local\n", err, unconfirmedHint, origin)
		return failf(exitCodeOf(err), "logout not confirmed")
	}
	if err := a.store.removeOwned(dir); err != nil {
		return err
	}
	fmt.Fprintf(a.stdout, "Signed out: the server revoked this device and its key was deleted. The pinned host key was kept.\n")
	return nil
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
		return failf(exitUsage, "usage: af-ssh-helper uninstall [--keep-known-hosts]")
	}
	dirs, err := a.store.originDirs()
	if err != nil {
		return err
	}
	var unconfirmed, busy []string
	for _, dir := range dirs {
		// Each origin is handled under its own lock from reading the device to deleting it, so a
		// login that finishes meanwhile is neither skipped nor deleted without being revoked.
		release, err := a.store.lockOrigin(dir, 2*time.Second, true)
		if err != nil {
			busy = append(busy, filepath.Base(dir))
			fmt.Fprintf(a.stdout, "Skipped %s: %v\n", filepath.Base(dir), err)
			continue
		}
		// The lock held is this folder's. A record whose origin maps to another folder (a restored
		// backup, a copied folder) is damaged: acting on it would revoke and read that other
		// origin's key without its lock.
		origin, readErr := a.store.originOfDir(dir)
		if errors.Is(readErr, fs.ErrNotExist) {
			// Logout leaves the lock file behind. A remaining key can belong to a device
			// registered before its record was saved, so still report that folder.
			if _, err := os.Lstat(filepath.Join(dir, "key")); !errors.Is(err, fs.ErrNotExist) {
				unconfirmed = append(unconfirmed, filepath.Base(dir))
			}
		} else if readErr != nil || origin == "" || !strings.Contains(origin, "://") || a.store.originDir(origin) != dir {
			unconfirmed = append(unconfirmed, filepath.Base(dir))
		} else if d, err := a.store.loadDevice(origin); err != nil {
			unconfirmed = append(unconfirmed, origin)
		} else if err := a.revoke(ctx, d); err == nil {
			fmt.Fprintf(a.stdout, "Revoked the device for %s.\n", origin)
		} else {
			unconfirmed = append(unconfirmed, origin)
			fmt.Fprintf(a.stdout, "Could not confirm the revocation for %s: %s\n", origin, err)
		}
		err = a.store.removeOwned(dir)
		release()
		if err != nil {
			return err
		}
	}
	if len(unconfirmed) > 0 {
		fmt.Fprintf(a.stdout, "%s Revoke it in the Console: %s\n", unconfirmedHint, strings.Join(unconfirmed, ", "))
	}
	if len(busy) > 0 {
		return failf(exitFailed, "uninstall stopped: a login or logout is running for %s; finish it and run uninstall again", strings.Join(busy, ", "))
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
	fmt.Fprintln(a.stdout, "Removed the helper's keys and settings.")
	if a.goos == "windows" {
		fmt.Fprintf(a.stdout, "Windows cannot delete a running program. Delete it yourself: %s\n", a.exe)
		return nil
	}
	if a.exe != "" {
		// Under the update lock, so an update that has just checked the program cannot put it
		// back; the lock file stays, as every lock file does.
		release, err := lockPath(updateLockPath(a.exe), 5*time.Second, true)
		if err != nil {
			fmt.Fprintf(a.stdout, "Could not delete %s: an update is running (%v)\n", a.exe, err)
			return nil
		}
		defer release()
		if err := os.Remove(a.exe); err != nil {
			fmt.Fprintf(a.stdout, "Could not delete %s: %v\n", a.exe, err)
		} else {
			fmt.Fprintf(a.stdout, "Deleted %s.\n", a.exe)
		}
	}
	return nil
}
