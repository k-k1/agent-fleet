package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
)

// revokeOutcome says what the server told us about revoking this device.
type revokeOutcome int

const (
	revokeConfirmed   revokeOutcome = iota // 200 {"revoked":true}
	revokeUnconfirmed                      // no answer, or an answer that does not say revoked
)

// revoke asks the server to revoke this device. It returns the reason when it could not confirm,
// and never claims a revocation the server did not state.
func (a *app) revoke(ctx context.Context, d device) (revokeOutcome, string) {
	key, err := a.store.loadKey(d)
	if err != nil {
		return revokeUnconfirmed, "the device key cannot be used: " + err.Error()
	}
	res, err := a.signedCall(ctx, d, key, purposeLogout, http.MethodPost, "/ssh/logout")
	if err != nil {
		var old *tooOldError
		if errors.As(err, &old) {
			return revokeUnconfirmed, err.Error()
		}
		return revokeUnconfirmed, "cannot reach " + d.Origin + ": " + err.Error()
	}
	if res.status == http.StatusOK {
		var w struct {
			Revoked bool `json:"revoked"`
		}
		if json.Unmarshal(res.body, &w) == nil && w.Revoked {
			return revokeConfirmed, ""
		}
		return revokeUnconfirmed, "the server's answer did not confirm the revocation"
	}
	return revokeUnconfirmed, explainRefusal("logout", res).Error()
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
		if err := a.store.removeDevice(origin); err != nil {
			return err
		}
		fmt.Fprintf(a.stdout, "Deleted the device key for %s from this machine. The server was not asked: the device stays valid until it is revoked in the Console.\n", origin)
		return nil
	}
	out, why := a.revoke(ctx, d)
	if out != revokeConfirmed {
		fmt.Fprintf(a.stdout, "Could not confirm the revocation: %s\n%s\nThe key is still on this machine. To delete it anyway: af-ssh-helper logout %s --local\n", why, unconfirmedHint, origin)
		return failf(exitNetwork, "logout not confirmed")
	}
	if err := a.store.removeDevice(origin); err != nil {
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
		if out, why := a.revoke(ctx, d); out == revokeConfirmed {
			fmt.Fprintf(a.stdout, "Revoked the device for %s.\n", origin)
		} else {
			unconfirmed = append(unconfirmed, origin)
			fmt.Fprintf(a.stdout, "Could not confirm the revocation for %s: %s\n", origin, why)
		}
	}
	if len(unconfirmed) > 0 {
		fmt.Fprintf(a.stdout, "%s Revoke it in the Console: %s\n", unconfirmedHint, strings.Join(unconfirmed, ", "))
	}
	if err := os.RemoveAll(dirJoin(a.store.root, "origins")); err != nil {
		return err
	}
	if !keepKnown {
		if err := os.Remove(a.store.knownHostsPath()); err != nil && !os.IsNotExist(err) {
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
			fmt.Fprintf(a.stdout, "Deleted %s.\n", a.exe)
		}
	}
	return nil
}
