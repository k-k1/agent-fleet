package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"net/http"
	"strconv"
	"time"
)

// Purpose strings. Each purpose signs a different message, so a signature made for one route is
// worthless for another (ADR 0152, "One signed request per connection").
const (
	purposeSignin  = "af-ssh-signin/v1"
	purposeConnect = "af-ssh-connect/v1"
	purposeLogout  = "af-ssh-logout/v1"
	purposeTrust   = "af-ssh-trust/v1"

	// requestTTL is how far ahead a request's expiry is set; the server accepts up to 60 s.
	requestTTL = 20 * time.Second
)

// signinMessage is what the device key signs to exchange a sign-in code.
func signinMessage(code, origin string) []byte {
	return []byte(purposeSignin + "\n" + code + "\n" + origin)
}

// requestMessage is what the device key signs for a per-request route: purpose, origin,
// "METHOD path", device, nonce and expiry, one per line.
func requestMessage(purpose, origin, method, path, device, nonce string, expires int64) []byte {
	return []byte(purpose + "\n" + origin + "\n" + method + " " + path + "\n" + device + "\n" + nonce + "\n" + strconv.FormatInt(expires, 10))
}

// newNonce is 128 random bits in URL-safe base64 (22 characters).
func newNonce() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b[:]), nil
}

// signHeaders builds the four X-AF-SSH-* headers for one request, with a fresh nonce and an
// expiry requestTTL ahead of the server's clock as best known (offset corrects ours).
func signHeaders(key ed25519.PrivateKey, purpose, origin, method, path, device string, now time.Time, offset time.Duration) (http.Header, error) {
	nonce, err := newNonce()
	if err != nil {
		return nil, err
	}
	expires := now.Add(offset).Add(requestTTL).Unix()
	sig := ed25519.Sign(key, requestMessage(purpose, origin, method, path, device, nonce, expires))
	h := http.Header{}
	h.Set("X-AF-SSH-Device", device)
	h.Set("X-AF-SSH-Nonce", nonce)
	h.Set("X-AF-SSH-Expires", strconv.FormatInt(expires, 10))
	h.Set("X-AF-SSH-Signature", base64.StdEncoding.EncodeToString(sig))
	return h, nil
}

// sshPublicLine renders a key as the "ssh-ed25519 AAAA…" line the Control Plane expects.
func sshPublicLine(pub ed25519.PublicKey) string {
	return "ssh-ed25519 " + base64.StdEncoding.EncodeToString(sshKeyBlob("ssh-ed25519", pub))
}

func sshKeyBlob(kind string, key []byte) []byte {
	b := binary.BigEndian.AppendUint32(nil, uint32(len(kind)))
	b = append(b, kind...)
	b = binary.BigEndian.AppendUint32(b, uint32(len(key)))
	return append(b, key...)
}

// fingerprintOf is OpenSSH's SHA256 fingerprint of a base64 key blob.
func fingerprintOf(blob []byte) string {
	sum := sha256.Sum256(blob)
	return "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:])
}
