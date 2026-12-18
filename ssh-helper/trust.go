package main

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
)

// hostKeyAnswer is what GET /ssh/hostkey said, with the key validated.
type hostKeyAnswer struct {
	state       string // "trusted" or "held"
	key         string // canonical "type base64", only for trusted
	fingerprint string
}

var errNeverStarted = errors.New("the Workspace has never started, so it has no host key yet")

// fetchHostKey asks the Control Plane for the Workspace's recorded host key, signed by the device.
func (a *app) fetchHostKey(ctx context.Context, d device, key ed25519.PrivateKey) (hostKeyAnswer, error) {
	res, err := a.signedCall(ctx, d, key, purposeTrust, http.MethodGet, "/ssh/hostkey")
	if err != nil {
		var old *tooOldError
		var ne *netError
		switch {
		case errors.As(err, &old):
			return hostKeyAnswer{}, failf(exitTooOld, "%v", err)
		case errors.As(err, &ne):
			return hostKeyAnswer{}, failf(exitNetwork, "cannot reach %s: %v", d.Origin, err)
		}
		return hostKeyAnswer{}, err
	}
	if res.status == http.StatusConflict && res.code() == "workspace_never_started" {
		return hostKeyAnswer{}, errNeverStarted
	}
	if res.status != http.StatusOK {
		return hostKeyAnswer{}, explainRefusal("trust", res)
	}
	var w struct {
		State   string `json:"state"`
		HostKey string `json:"host_key"`
	}
	if json.Unmarshal(res.body, &w) != nil {
		return hostKeyAnswer{}, failf(exitFailed, "the server's host key answer is not understood")
	}
	switch w.State {
	case "held":
		return hostKeyAnswer{state: "held"}, nil
	case "trusted":
		canon, fp, err := parseHostKey(w.HostKey)
		if err != nil {
			return hostKeyAnswer{}, failf(exitFailed, "the server sent a host key that cannot be used: %v", err)
		}
		return hostKeyAnswer{state: "trusted", key: canon, fingerprint: fp}, nil
	}
	return hostKeyAnswer{}, failf(exitFailed, "the server's host key state is not understood")
}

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

// cmdTrust pins the Workspace's host key in the helper's own known_hosts. An existing pin is
// replaced only by `--replace <fingerprint>` naming the fingerprint the member read from this
// command's own output, and only while the pin and the server's key are still the ones shown.
func (a *app) cmdTrust(ctx context.Context, args []string) error {
	var replaceFP string
	pos, err := parseFlags(args, nil, map[string]*string{"replace": &replaceFP})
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
	d, key, err := a.signedIn(origin)
	if err != nil {
		return err
	}
	ans, err := a.fetchHostKey(ctx, d, key)
	if errors.Is(err, errNeverStarted) {
		return failf(exitRefused, "the Workspace has never started, so there is no host key to pin; start it once from the Console, then run: af-ssh-helper trust %s", origin)
	}
	if err != nil {
		return err
	}
	if ans.state == "held" {
		return failf(exitRefused, "the Workspace's host key has changed and is held: it has to be approved in the Console (an administrator, or you there) before it can be pinned; nothing was changed")
	}
	existing, has, err := a.store.pinned(d.Alias)
	if err != nil {
		return failf(exitNotReady, "%v", err)
	}
	switch decidePin(existing, has, ans.key, replaceFP != "") {
	case pinSame:
		fmt.Fprintf(a.stdout, "Already pinned: %s. Nothing to do.\n", ans.fingerprint)
	case pinNew:
		if err := a.store.pin(d.Alias, ans.key, nil); err != nil {
			return pinFailure(err)
		}
		fmt.Fprintf(a.stdout, "Pinned the Workspace's host key: %s\n", ans.fingerprint)
	case pinConflict:
		fmt.Fprintf(a.stdout, "A different host key is already pinned.\n  pinned:  %s\n  offered: %s\n", fingerprintOfLine(existing), ans.fingerprint)
		return failf(exitRefused, "not changed. If you know the Workspace's key was rotated, check the fingerprints above and run: af-ssh-helper trust %s --replace %s", origin, ans.fingerprint)
	case pinReplace:
		fmt.Fprintf(a.stdout, "  pinned:  %s\n  offered: %s\n", fingerprintOfLine(existing), ans.fingerprint)
		if replaceFP != ans.fingerprint {
			return failf(exitRefused, "not changed: --replace must name the offered fingerprint %s, the one shown above; you gave %s", ans.fingerprint, safeVersion(replaceFP))
		}
		if err := a.store.pin(d.Alias, ans.key, &existing); err != nil {
			return pinFailure(err)
		}
		fmt.Fprintln(a.stdout, "Replaced the pinned host key.")
	}
	return nil
}

func pinFailure(err error) error {
	switch {
	case errors.Is(err, errAlreadyPinned), errors.Is(err, errPinChanged):
		return failf(exitRefused, "%v; nothing was changed. Run trust again to see the current state", err)
	}
	return err
}
