// Package relaypath holds the check every relay makes on a path before it joins it to a target
// URL, so that the Agent relay, the preview and the engine gateway cannot drift apart.
package relaypath

import "strings"

// Unsafe reports whether a decoded request path (or path suffix) contains a
// dot-dot / dot / interior-empty segment. The Agent target URL is built by string
// concatenation, and the mux does not normalize %2e%2e%2f, so such a segment would be
// re-interpreted on the Agent side and escape the CP's route allowlist.
func Unsafe(path string) bool {
	segs := strings.Split(path, "/")
	for i, seg := range segs {
		if seg == ".." || seg == "." {
			return true
		}
		if seg == "" && i > 0 && i < len(segs)-1 {
			return true // interior empty segment ("//")
		}
	}
	return false
}
