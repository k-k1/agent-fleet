package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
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

// CheckNewestStable decides whether version may become the channel's: only a stable version
// that is newer than every other published stable version. The decision rests on the list of
// published releases, not on the channel's own files, so a half-replaced channel (a signature
// deleted before its replacement was uploaded), an unreadable channel or a channel signed by an
// earlier key neither blocks a re-run nor lets an older tag roll the channel back. others are
// the versions of the other published releases; ones that are not stable semantic versions are
// ignored.
func CheckNewestStable(version string, others []string) error {
	if !semverRE.MatchString(version) {
		return fmt.Errorf("version %q is not a semantic version", version)
	}
	if strings.Contains(version, "-") {
		return fmt.Errorf("%w: %s is a pre-release; the channel only carries stable versions", errNotNewer, version)
	}
	for _, o := range others {
		o = strings.TrimSpace(o)
		if o == "" || strings.Contains(o, "-") || !semverRE.MatchString(o) {
			continue
		}
		if compareVersions(version, o) < 0 {
			return fmt.Errorf("%w: %s is published and newer than %s", errNotNewer, o, version)
		}
	}
	return nil
}

// buildInfo is what `af-ssh-helper version --json` prints (the contract with the helper's own
// commands, ADR 0152 "Helper releases and installers"): the three values the release
// workflow bakes in with -X.
type buildInfo struct {
	Version    string `json:"version"`
	ReleaseKey string `json:"releaseKey"`
	UpdateURL  string `json:"updateURL"`
}

// CheckEmbedded runs the build made for this machine and compares what it reports with what
// was passed to the linker. The linker accepts a -X for a variable that does not exist, so
// without this a helper without `releaseKey` or `updateURL` would ship and fail in members'
// hands. Only the native build can be run; the other five come from the same loop in build.sh.
func CheckEmbedded(dir string, m *Manifest, pubB64, updateURL string) error {
	name := FileName(m.Version, runtime.GOOS, runtime.GOARCH)
	var found bool
	for _, f := range m.Files {
		found = found || f.Name == name
	}
	if !found {
		return fmt.Errorf("no build for %s/%s to run", runtime.GOOS, runtime.GOARCH)
	}
	bin := filepath.Join(dir, name)
	if err := os.Chmod(bin, 0o755); err != nil {
		return err
	}
	out, err := exec.Command(bin, "version", "--json").Output()
	if err != nil {
		return fmt.Errorf("%s version --json: %w", name, err)
	}
	var got buildInfo
	if err := json.Unmarshal(out, &got); err != nil {
		return fmt.Errorf("%s version --json did not print JSON: %w", name, err)
	}
	want := buildInfo{Version: m.Version, ReleaseKey: pubB64, UpdateURL: updateURL}
	if got != want {
		return fmt.Errorf("%s reports %+v, the release passed %+v: is a -X variable missing from package main?", name, got, want)
	}
	return nil
}
