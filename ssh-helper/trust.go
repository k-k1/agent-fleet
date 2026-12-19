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
	hostKeyWaitBudget = 30 * time.Second // total waiting before giving up, not counting the requests
	hostKeyWaitMin    = time.Second
	hostKeyWaitMax    = 10 * time.Second
	hostKeyWaitSpare  = 5 * time.Second // when the server names no usable interval
)

// hostKeyAnswer is what GET /ssh/hostkey said, with the key validated.
type hostKeyAnswer struct {
	state       string // "trusted" or "held"
	key         string // canonical "type base64", only for trusted
	fingerprint string
}

var errNeverStarted = errors.New("the Workspace has never started, so it has no host key yet")

// fetchHostKey asks the Control Plane for the Workspace's recorded host key, signed by the device.
// While the server says the key is not checked yet, it waits and asks again (see above); after the
// budget it ends with exitNotReady.
func (a *app) fetchHostKey(ctx context.Context, d device, key ed25519.PrivateKey) (hostKeyAnswer, error) {
	var waited time.Duration
	for {
		ans, retryAfter, err := a.fetchHostKeyOnce(ctx, d, key)
		if retryAfter == 0 {
			return ans, err
		}
		if waited+retryAfter > a.hostKeyBudget() {
			return hostKeyAnswer{}, hostKeyNotReady(d.Origin)
		}
		if waited == 0 {
			fmt.Fprintf(a.stdout, "The Workspace is still starting and its host key is being checked; waiting up to %d seconds.\n", int(a.hostKeyBudget()/time.Second))
		}
		if err := a.pause(ctx, retryAfter); err != nil {
			return hostKeyAnswer{}, failf(exitFailed, "interrupted while waiting for the Workspace's host key to be checked")
		}
		waited += retryAfter
	}
}

// hostKeyNotReady is what ends the wait: the same explanation as while waiting, and the code for
// "not ready".
func hostKeyNotReady(origin string) error {
	return failf(exitNotReady, "the Workspace is still starting and its host key is being checked; wait a little, then run: af-ssh-helper trust %s", origin)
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

// retryAfterOf reads the interval of a Retry-After header in seconds, bounded; an HTTP date or
// anything else gives the default.
func retryAfterOf(h http.Header) time.Duration {
	n, err := strconv.Atoi(strings.TrimSpace(h.Get("Retry-After")))
	if err != nil {
		return hostKeyWaitSpare
	}
	return min(max(time.Duration(n)*time.Second, hostKeyWaitMin), hostKeyWaitMax)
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
		return hostKeyAnswer{}, 0, errNeverStarted
	}
	if res.status == http.StatusServiceUnavailable && res.code() == "host_key_unverified" {
		return hostKeyAnswer{}, retryAfterOf(res.header), nil
	}
	if res.status != http.StatusOK {
		return hostKeyAnswer{}, 0, explainRefusal("trust", res)
	}
	var w struct {
		State   string `json:"state"`
		HostKey string `json:"host_key"`
	}
	if json.Unmarshal(res.body, &w) != nil {
		return hostKeyAnswer{}, 0, failf(exitFailed, "the server's host key answer is not understood")
	}
	switch w.State {
	case "held":
		return hostKeyAnswer{state: "held"}, 0, nil
	case "trusted":
		canon, fp, err := parseHostKey(w.HostKey)
		if err != nil {
			return hostKeyAnswer{}, 0, failf(exitFailed, "the server sent a host key that cannot be used: %v", err)
		}
		return hostKeyAnswer{state: "trusted", key: canon, fingerprint: fp}, 0, nil
	}
	return hostKeyAnswer{}, 0, failf(exitFailed, "the server's host key state is not understood")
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
