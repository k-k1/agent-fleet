package main

import (
	"bytes"
	"crypto/ed25519"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// errNotNewer marks the refusals that are a normal outcome (a re-run, an old tag, a release
// candidate): the workflow skips the channel and succeeds. Any other error stops it.
var errNotNewer = errors.New("channel not moved")

// compareVersions orders two semantic versions: -1, 0 or 1. A pre-release sorts below its
// release; two pre-releases are compared identifier by identifier, numbers numerically.
func compareVersions(a, b string) int {
	core := func(v string) ([3]int, string) {
		pre := ""
		if i := strings.IndexByte(v, '-'); i >= 0 {
			v, pre = v[:i], v[i+1:]
		}
		var n [3]int
		for i, p := range strings.Split(v, ".") {
			if i < 3 {
				n[i], _ = strconv.Atoi(p)
			}
		}
		return n, pre
	}
	an, ap := core(a)
	bn, bp := core(b)
	for i := range an {
		if an[i] != bn[i] {
			if an[i] < bn[i] {
				return -1
			}
			return 1
		}
	}
	switch {
	case ap == bp:
		return 0
	case ap == "":
		return 1
	case bp == "":
		return -1
	}
	as, bs := strings.Split(ap, "."), strings.Split(bp, ".")
	for i := 0; i < len(as) && i < len(bs); i++ {
		x, xe := strconv.Atoi(as[i])
		y, ye := strconv.Atoi(bs[i])
		switch {
		case xe == nil && ye == nil && x != y:
			if x < y {
				return -1
			}
			return 1
		case xe == nil && ye != nil:
			return -1
		case xe != nil && ye == nil:
			return 1
		case xe != nil && ye != nil && as[i] != bs[i]:
			if as[i] < bs[i] {
				return -1
			}
			return 1
		}
	}
	switch {
	case len(as) < len(bs):
		return -1
	case len(as) > len(bs):
		return 1
	}
	return 0
}

// CheckChannelUpdate decides whether the release in newDir may replace the one published in
// curDir (the fixed channel). The channel only moves to a stable version that is strictly
// newer than a signed version already there; otherwise publishing an old tag later, or a
// release candidate, would roll every member's `update` and first install back. curDir may
// be empty (a first release). The current files must verify with the same key: a channel
// that does not is a problem to look at, not one to overwrite silently.
func CheckChannelUpdate(pub ed25519.PublicKey, newDir, curDir string) error {
	nb, err := os.ReadFile(filepath.Join(newDir, "manifest.json"))
	if err != nil {
		return err
	}
	nm, err := ParseManifest(nb)
	if err != nil {
		return err
	}
	if strings.Contains(nm.Version, "-") {
		return fmt.Errorf("%w: %s is a pre-release; the channel only carries stable versions", errNotNewer, nm.Version)
	}
	if curDir == "" {
		return nil
	}
	cb, err := os.ReadFile(filepath.Join(curDir, "manifest.json"))
	if err != nil {
		return err
	}
	sig, err := os.ReadFile(filepath.Join(curDir, "manifest.json.sig"))
	if err != nil {
		return err
	}
	// A run that stopped half-way (some channel files replaced, some not) leaves the channel
	// holding either this very manifest or this manifest's signature. Finishing that is not a
	// rollback and must not be refused.
	if bytes.Equal(cb, nb) || VerifyManifest(pub, nb, string(sig)) == nil {
		return nil
	}
	if err := VerifyManifest(pub, cb, string(sig)); err != nil {
		return fmt.Errorf("the channel's current manifest: %w", err)
	}
	cm, err := ParseManifest(cb)
	if err != nil {
		return err
	}
	if compareVersions(nm.Version, cm.Version) <= 0 {
		return fmt.Errorf("%w: %s is not newer than %s, which the channel already serves", errNotNewer, nm.Version, cm.Version)
	}
	return nil
}

// CheckEmbedded confirms that every build carries the values the release workflow passed
// with -X. The linker succeeds when a -X names a variable that does not exist, so a helper
// without `releaseKey` or `updateURL` would otherwise ship and fail only in a member's hands.
func CheckEmbedded(dir string, m *Manifest, pubB64, updateURL string) error {
	for _, f := range m.Files {
		b, err := os.ReadFile(filepath.Join(dir, f.Name))
		if err != nil {
			return err
		}
		for what, want := range map[string]string{"release key": pubB64, "update URL": updateURL, "version": m.Version} {
			if !bytes.Contains(b, []byte(want)) {
				return fmt.Errorf("%s does not contain its %s %q: is the -X variable still in package main?", f.Name, what, want)
			}
		}
	}
	return nil
}
