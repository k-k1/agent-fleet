package sshx

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/memberorigin"
)

// StreamHeader carries the Control Plane's signature over one SSH stream (ADR 0152).
// AGENT_TOKEN cannot vouch for it: every session's shell holds that token.
const StreamHeader = "X-AF-SSH-Stream"

// EnvIncarnation is the Workspace incarnation the Control Plane issued for this start.
const EnvIncarnation = "AF_WS_INCARNATION"

const (
	// streamSignPrefix keeps this signature from being usable as a member mark, and the reverse.
	streamSignPrefix = "af-ssh-stream/v1\n"
	// maxStreamLifetime is how far ahead the Control Plane may set the expiry, and clockSkew how
	// far its clock may be ahead of the Agent's. Together they bound how long a nonce is kept.
	maxStreamLifetime = 30 * time.Second
	clockSkew         = 30 * time.Second
	// nonceCap bounds this endpoint's own nonce cache. It is separate from the member marks' so
	// that connection attempts cannot exhaust what Console writes need.
	nonceCap = 1024
)

// streamClaims is what the Control Plane signs for one stream.
type streamClaims struct {
	Method      string `json:"m"`
	Path        string `json:"p"`
	Key         string `json:"k"` // the device's public key, the only one this connection accepts
	Workspace   string `json:"ws"`
	Membership  string `json:"mb"`
	Device      string `json:"dv"`
	Incarnation string `json:"inc"`
	BootID      string `json:"boot"`
	Stream      string `json:"sid"`
	Expires     int64  `json:"exp"`
	Nonce       string `json:"n"`
}

// bootID tells one Agent process from the next. The nonce cache does not survive a restart, so a
// signature made for the previous process is refused by this value instead, without comparing
// clocks and without a blackout after the start.
var bootID = randomHex(16)

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand does not fail on a supported platform
	}
	return hex.EncodeToString(b)
}

type nonceCache struct {
	mu   sync.Mutex
	seen map[string]int64 // nonce -> exp (unix)
}

var (
	errReplayed  = errors.New("replayed")
	errCacheFull = errors.New("too many SSH connection attempts")
	errExpired   = errors.New("expired")
)

// record refuses a nonce seen before, and refuses rather than forgets when the cache is full.
// The clock is read under the lock: with a time taken earlier, a caller that waited could be
// admitted again after its entry had been dropped as expired.
func (c *nonceCache) record(nonce string, exp int64) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	if now.Unix() >= exp {
		return errExpired
	}
	if c.seen == nil {
		c.seen = map[string]int64{}
	}
	if _, ok := c.seen[nonce]; ok {
		return errReplayed
	}
	if len(c.seen) >= nonceCap {
		for n, e := range c.seen {
			// Kept a clock skew past its expiry: a clock stepped back by less than that must not
			// make a dropped nonce's signature valid again.
			if e+int64(clockSkew/time.Second) <= now.Unix() {
				delete(c.seen, n)
			}
		}
		if len(c.seen) >= nonceCap {
			return errCacheFull
		}
	}
	c.seen[nonce] = exp
	return nil
}

// admit verifies the stream header of r and records its nonce. The error text is for the Control
// Plane's log; it never quotes the header.
// verifyStreamSignature checks a stream header's signature against the Control Plane's keys and
// decodes its claims, strictly: a field this side does not know is a refusal, so the two sides'
// claim names cannot drift apart unnoticed (a fixture in scripts/fixtures keeps them equal).
func verifyStreamSignature(header string, keys map[string]ed25519.PublicKey) (streamClaims, error) {
	var cl streamClaims
	parts := strings.Split(strings.TrimSpace(header), ".")
	if len(parts) != 3 {
		return cl, errors.New("no Control Plane signature")
	}
	pub, ok := keys[parts[0]]
	if !ok {
		return cl, errors.New("unknown signing key")
	}
	payload, err1 := base64.RawURLEncoding.DecodeString(parts[1])
	sig, err2 := base64.RawURLEncoding.DecodeString(parts[2])
	if err1 != nil || err2 != nil || !ed25519.Verify(pub, append([]byte(streamSignPrefix), payload...), sig) {
		return cl, errors.New("bad signature")
	}
	dec := json.NewDecoder(bytes.NewReader(payload))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cl); err != nil {
		return streamClaims{}, errors.New("malformed claims")
	}
	return cl, nil
}

func (s *Server) admit(r *http.Request, now time.Time) (streamClaims, int, error) {
	keys, workspace, membership := memberorigin.Trust()
	incarnation := strings.TrimSpace(os.Getenv(EnvIncarnation))
	if len(keys) == 0 || workspace == "" || membership == "" || incarnation == "" {
		return streamClaims{}, http.StatusServiceUnavailable, errors.New("this Workspace was started without what SSH admission needs")
	}
	refuse := func(msg string) (streamClaims, int, error) {
		return streamClaims{}, http.StatusForbidden, errors.New(msg)
	}
	cl, err := verifyStreamSignature(r.Header.Get(StreamHeader), keys)
	if err != nil {
		return refuse(err.Error())
	}
	switch {
	case cl.Method != r.Method || cl.Path != r.URL.Path || r.URL.RawQuery != "":
		return refuse("signed for another request")
	case cl.Workspace != workspace || cl.Membership != membership:
		return refuse("signed for another Workspace")
	case cl.Incarnation != incarnation || cl.BootID != bootID:
		return refuse("signed for an earlier start of this Workspace")
	case cl.Device == "" || cl.Stream == "" || len(cl.Nonce) < 16:
		return refuse("missing device, stream or nonce")
	case !validDeviceKey(cl.Key):
		return refuse("not an ed25519 public key")
	case now.Unix() >= cl.Expires || cl.Expires > now.Add(maxStreamLifetime+clockSkew).Unix():
		return refuse("expired or valid too long")
	}
	if err := s.nonces.record(cl.Nonce, cl.Expires); err != nil {
		if errors.Is(err, errCacheFull) {
			return streamClaims{}, http.StatusServiceUnavailable, err
		}
		return refuse(err.Error())
	}
	return cl, http.StatusOK, nil
}

// validDeviceKey accepts exactly "ssh-ed25519 <blob>". The line goes into an authorized_keys
// file, where options before the key or a second line would widen what it grants.
func validDeviceKey(line string) bool {
	const kind = "ssh-ed25519"
	enc, ok := strings.CutPrefix(line, kind+" ")
	if !ok {
		return false
	}
	blob, err := base64.StdEncoding.Strict().DecodeString(enc)
	// The blob is two length-prefixed strings: the type, then the 32 key bytes.
	want := 4 + len(kind) + 4 + ed25519.PublicKeySize
	if err != nil || len(blob) != want || strings.ContainsAny(enc, "\r\n") {
		return false
	}
	return binary.BigEndian.Uint32(blob) == uint32(len(kind)) &&
		string(blob[4:4+len(kind)]) == kind &&
		binary.BigEndian.Uint32(blob[4+len(kind):]) == ed25519.PublicKeySize
}
