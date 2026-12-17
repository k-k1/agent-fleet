package sshx

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/memberorigin"
)

// testCP stands in for the Control Plane's side of admission.
type testCP struct {
	priv   ed25519.PrivateKey
	device string // the device key it signs into each stream
}

func newTestCP(t *testing.T) *testCP {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(memberorigin.EnvKeys, "k1:"+base64.RawURLEncoding.EncodeToString(pub))
	t.Setenv(memberorigin.EnvWorkspace, "ws-1")
	t.Setenv(memberorigin.EnvMembership, "mb-1")
	t.Setenv(EnvIncarnation, "inc-1")
	memberorigin.Reload()
	t.Cleanup(memberorigin.Reload)
	return &testCP{priv: priv, device: testDeviceKey()}
}

func testDeviceKey() string {
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		panic(err)
	}
	var blob []byte
	for _, part := range [][]byte{[]byte("ssh-ed25519"), pub} {
		blob = binary.BigEndian.AppendUint32(blob, uint32(len(part)))
		blob = append(blob, part...)
	}
	return "ssh-ed25519 " + base64.StdEncoding.EncodeToString(blob)
}

func (cp *testCP) claims() streamClaims {
	return streamClaims{
		Method: http.MethodGet, Path: "/", Key: cp.device, Workspace: "ws-1", Membership: "mb-1",
		Device: "dv-1", Incarnation: "inc-1", BootID: bootID, Stream: "st-1",
		Expires: time.Now().Add(maxStreamLifetime).Unix(), Nonce: randomHex(16),
	}
}

func (cp *testCP) sign(prefix string, cl streamClaims) string {
	payload, err := json.Marshal(cl)
	if err != nil {
		panic(err)
	}
	sig := ed25519.Sign(cp.priv, append([]byte(prefix), payload...))
	return "k1." + base64.RawURLEncoding.EncodeToString(payload) + "." + base64.RawURLEncoding.EncodeToString(sig)
}

// header is what the relay would attach to one new connection.
func (cp *testCP) header() http.Header {
	h := http.Header{}
	h.Set(StreamHeader, cp.sign(streamSignPrefix, cp.claims()))
	return h
}
