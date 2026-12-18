package main

import (
	"crypto/ed25519"
	"errors"
	"fmt"
	"strings"
)

// Placeholders in the committed installers. The repository carries neither the release key
// nor the channel URL (both belong to the deployment that publishes), so the release
// workflow stamps them into the copies it uploads.
const (
	placeholderKey     = "@@AF_SSH_HELPER_PUBKEY@@"
	placeholderChannel = "@@AF_SSH_HELPER_CHANNEL@@"
)

// Stamp fills both placeholders of an installer. It fails when one is absent or when
// anything of the form @@AF_ is left, so a renamed placeholder cannot ship unstamped.
func Stamp(script string, pub ed25519.PublicKey, channel string) (string, error) {
	channel = strings.TrimRight(channel, "/")
	if !strings.HasPrefix(channel, "https://") || strings.ContainsAny(channel, " '\"`$\\\n") {
		return "", fmt.Errorf("channel %q is not a plain https URL", channel)
	}
	for _, p := range []string{placeholderKey, placeholderChannel} {
		if strings.Count(script, p) != 1 {
			return "", fmt.Errorf("installer must contain %s exactly once", p)
		}
	}
	script = strings.Replace(script, placeholderKey, SSHPublicBlob(pub), 1)
	script = strings.Replace(script, placeholderChannel, channel, 1)
	if strings.Contains(script, "@@AF_") {
		return "", errors.New("installer still has an unfilled @@AF_ placeholder")
	}
	return script, nil
}
