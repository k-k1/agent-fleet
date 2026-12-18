package main

import (
	"strconv"
	"strings"
)

// Injected at release time with -ldflags "-X main.version=… -X main.releaseKey=… -X main.updateURL=…".
// A plain `go build` works and gives a development binary that cannot update itself.
var (
	version    = "dev"
	releaseKey = "" // base64 of the ed25519 public key that signs release manifests
	updateURL  = "" // https URL of the channel's manifest.json
)

// semver is a semantic version without build metadata, which takes no part in precedence.
type semver struct {
	major, minor, patch uint64
	pre                 []string
}

// parseSemver accepts MAJOR.MINOR.PATCH[-PRERELEASE][+BUILD], no leading "v" and no leading zeros.
func parseSemver(s string) (semver, bool) {
	s, build, hasBuild := strings.Cut(s, "+")
	if hasBuild {
		// Build metadata takes no part in precedence but ends up in a file name: each
		// dot-separated identifier must be non-empty and made of letters, digits and hyphens.
		for _, id := range strings.Split(build, ".") {
			if id == "" || strings.Trim(id, "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz-") != "" {
				return semver{}, false
			}
		}
	}
	core, pre, hasPre := strings.Cut(s, "-")
	parts := strings.Split(core, ".")
	if len(parts) != 3 {
		return semver{}, false
	}
	var n [3]uint64
	for i, p := range parts {
		v, ok := parseNumeric(p)
		if !ok {
			return semver{}, false
		}
		n[i] = v
	}
	v := semver{major: n[0], minor: n[1], patch: n[2]}
	if hasPre {
		v.pre = strings.Split(pre, ".")
		for _, id := range v.pre {
			if id == "" || strings.Trim(id, "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz-") != "" {
				return semver{}, false
			}
			if isDigits(id) {
				if _, ok := parseNumeric(id); !ok {
					return semver{}, false
				}
			}
		}
	}
	return v, true
}

func isDigits(s string) bool {
	return s != "" && strings.Trim(s, "0123456789") == ""
}

func parseNumeric(s string) (uint64, bool) {
	if !isDigits(s) || len(s) > 1 && s[0] == '0' {
		return 0, false
	}
	v, err := strconv.ParseUint(s, 10, 32)
	return v, err == nil
}

// compare returns -1, 0 or 1 by semver precedence.
func (a semver) compare(b semver) int {
	for _, p := range [][2]uint64{{a.major, b.major}, {a.minor, b.minor}, {a.patch, b.patch}} {
		if p[0] != p[1] {
			if p[0] < p[1] {
				return -1
			}
			return 1
		}
	}
	switch {
	case len(a.pre) == 0 && len(b.pre) == 0:
		return 0
	case len(a.pre) == 0:
		return 1 // a release is newer than its own prerelease
	case len(b.pre) == 0:
		return -1
	}
	for i := 0; i < len(a.pre) && i < len(b.pre); i++ {
		x, y := a.pre[i], b.pre[i]
		if x == y {
			continue
		}
		xd, yd := isDigits(x), isDigits(y)
		switch {
		case xd && yd:
			xn, _ := strconv.ParseUint(x, 10, 64)
			yn, _ := strconv.ParseUint(y, 10, 64)
			if xn < yn {
				return -1
			}
			return 1
		case xd:
			return -1
		case yd:
			return 1
		case x < y:
			return -1
		default:
			return 1
		}
	}
	switch {
	case len(a.pre) < len(b.pre):
		return -1
	case len(a.pre) > len(b.pre):
		return 1
	}
	return 0
}

// newerThan reports whether candidate is a valid version that is strictly newer than current.
// A current that is not a version (a development build) is never updated.
func newerThan(candidate, current string) bool {
	c, ok1 := parseSemver(candidate)
	cur, ok2 := parseSemver(current)
	return ok1 && ok2 && c.compare(cur) > 0
}
