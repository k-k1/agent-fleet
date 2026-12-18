package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"strings"
	"time"
)

// revoke asks the server to revoke this device. It returns nil only when the server said
// {"revoked":true}; every other result is an *exitError whose code says why, so a failure is never
// reported as a revocation.
func (a *app) revoke(ctx context.Context, d device) error {
	key, err := a.store.loadKey(d)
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
		if err := a.removeDeviceLocked(origin); err != nil {
			return err
		}
		fmt.Fprintf(a.stdout, "Deleted the device key for %s from this machine. The server was not asked: the device stays valid until it is revoked in the Console.\n", origin)
		return nil
	}
	if err := a.revoke(ctx, d); err != nil {
		fmt.Fprintf(a.stdout, "Could not confirm the revocation: %s\n%s\nThe key is still on this machine. To delete it anyway: af-ssh-helper logout %s --local\n", err, unconfirmedHint, origin)
		return failf(exitCodeOf(err), "logout not confirmed")
	}
	if err := a.removeDeviceLocked(origin); err != nil {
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
	origins, err := a.store.origins()
	if err != nil {
		return err
	}
	var unconfirmed []string
	for _, origin := range origins {
		d, err := a.store.loadDevice(origin)
		if err != nil {
			unconfirmed = append(unconfirmed, origin)
			continue
		}
		if err := a.revoke(ctx, d); err == nil {
			fmt.Fprintf(a.stdout, "Revoked the device for %s.\n", origin)
		} else {
			unconfirmed = append(unconfirmed, origin)
			fmt.Fprintf(a.stdout, "Could not confirm the revocation for %s: %s\n", origin, err)
		}
	}
	if len(unconfirmed) > 0 {
		fmt.Fprintf(a.stdout, "%s Revoke it in the Console: %s\n", unconfirmedHint, strings.Join(unconfirmed, ", "))
	}
	// Only the files the helper made are removed, never a folder's whole content.
	dirs, err := a.store.originDirs()
	if err != nil {
		return err
	}
	for _, d := range dirs {
		if err := a.removeOwnedLocked(d); err != nil {
			return err
		}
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
		if err := os.Remove(a.exe); err != nil {
			fmt.Fprintf(a.stdout, "Could not delete %s: %v\n", a.exe, err)
		} else {
			_ = os.Remove(updateLockPath(a.exe)) // nothing is left to update, so nothing to exclude
			fmt.Fprintf(a.stdout, "Deleted %s.\n", a.exe)
		}
	}
	return nil
}

// removeDeviceLocked deletes an origin's files under the origin's login lock, so a login that is
// waiting for the browser cannot store a key after the files were deleted, and a deletion cannot
// take the temporary file a login is writing.
func (a *app) removeDeviceLocked(origin string) error {
	return a.removeOwnedLocked(a.store.originDir(origin))
}

func (a *app) removeOwnedLocked(dir string) error {
	release, err := a.store.lockOrigin(dir, 2*time.Second, false)
	if errors.Is(err, fs.ErrNotExist) {
		return a.store.removeOwned(dir) // no lock file: no login ever started here
	}
	if err != nil {
		return err
	}
	defer release()
	return a.store.removeOwned(dir)
}
