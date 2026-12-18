package main

// The CP side of what the Agent's SSH endpoint expects (ADR 0152): an incarnation for every
// start, the signature that tells the Agent a stream came from here and not from a session that
// holds AGENT_TOKEN, and the identity the Agent reports (its boot ID and host key). The relay
// itself, which uses these, is a separate change.

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/runtime"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

const (
	// sshIncarnationEnv is the env var the Agent reads the incarnation from.
	sshIncarnationEnv = "AF_WS_INCARNATION"
	// sshStreamSignPrefix separates this signature from a member-origin mark made with the same
	// key: neither can be presented as the other.
	sshStreamSignPrefix = "af-ssh-stream/v1\n"
	// sshStreamTTL is how long a signed stream request is good for: the Agent refuses one that
	// claims more than this plus the clock skew it allows.
	sshStreamTTL = 30 * time.Second
	// sshIdentityMaxBody bounds what is read of the Agent's /ssh/identity answer.
	sshIdentityMaxBody = 4 << 10
)

// sshStreamClaims is what the CP signs for one stream. The field names are the Agent's
// (workspace/agent/internal/sshx/admission.go streamClaims) and a fixture both sides test against
// keeps them equal.
type sshStreamClaims struct {
	Method      string `json:"m"`
	Path        string `json:"p"`
	Key         string `json:"k"` // the device's public key, the only one that connection accepts
	Workspace   string `json:"ws"`
	Membership  string `json:"mb"`
	Device      string `json:"dv"`
	Incarnation string `json:"inc"`
	BootID      string `json:"boot"`
	Stream      string `json:"sid"`
	Expires     int64  `json:"exp"`
	Nonce       string `json:"n"`
}

// signSSHStream encodes and signs claims into the X-AF-SSH-Stream header value.
func signSSHStream(priv ed25519.PrivateKey, kid string, c sshStreamClaims) string {
	payload, _ := json.Marshal(c)
	sig := ed25519.Sign(priv, append([]byte(sshStreamSignPrefix), payload...))
	return kid + "." + base64.RawURLEncoding.EncodeToString(payload) + "." + base64.RawURLEncoding.EncodeToString(sig)
}

// sshStreamHeader signs one stream request to the Agent of ws, for the device that connected.
// The error is "signing is off" (the key version is 0): the Agent would refuse the stream.
func (m *manager) sshStreamHeader(ws store.Workspace, deviceID, deviceKey, incarnation, bootID, streamID string, now time.Time) (string, error) {
	v := memberOriginKeyVersion()
	if v <= 0 {
		return "", errors.New("member-origin signing is off")
	}
	nonce := make([]byte, 16)
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	return signSSHStream(memberOriginKey(m.tokenSignMaster(), v), memberOriginKID(v), sshStreamClaims{
		Method: http.MethodGet, Path: "/ws/ssh", Key: deviceKey, Workspace: ws.ID, Membership: ws.MembershipID,
		Device: deviceID, Incarnation: incarnation, BootID: bootID, Stream: streamID,
		Expires: now.Add(sshStreamTTL).Unix(), Nonce: base64.RawURLEncoding.EncodeToString(nonce),
	}), nil
}

// newSSHIncarnation is the id of one start of one Workspace.
func newSSHIncarnation() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err) // crypto/rand does not fail on a supported platform
	}
	return hex.EncodeToString(b[:])
}

// sshRelayServed: the deployment serves Workspace SSH (AF_SSH=1 and an https public URL).
func (m *manager) sshRelayServed() bool { return m.sshSigninServed.Load() }

// openSSHIncarnation is called at a start, before the runtime is built with the env it returns:
// it records a new incarnation, which opens admission for it, and hands back the env var for the
// Agent. "" when the deployment does not serve SSH, or when the record could not be written (the
// Agent then refuses every stream, which is closed, not open).
func (m *manager) openSSHIncarnation(ctx context.Context, ws store.Workspace) string {
	if !m.sshRelayServed() {
		return ""
	}
	inc := newSSHIncarnation()
	if err := m.store.BeginSSHIncarnation(ctx, ws.ID, ws.MembershipID, ws.TenantID, inc, time.Now().Unix()); err != nil {
		log.Printf("ssh: record incarnation (ws=%s): %v", ws.ID, err)
		return ""
	}
	return sshIncarnationEnv + "=" + inc
}

// closeSSHAdmission is called by every path that stops or destroys a Workspace, before it stops
// the runtime: from then on no stream is admitted for the incarnation that is ending. It never
// blocks the stop: if the write fails the stop goes on, and the relay refuses a stream to a
// Workspace whose Agent does not answer.
func (m *manager) closeSSHAdmission(ctx context.Context, ws store.Workspace) {
	if !m.sshRelayServed() {
		return
	}
	if err := m.store.CloseSSHIncarnation(ctx, ws.ID); err != nil {
		log.Printf("ssh: close admission (ws=%s): %v", ws.ID, err)
	}
}

// sshAgentIdentity is what the Agent's GET /ssh/identity answers.
type sshAgentIdentity struct {
	BootID  string `json:"bootId"`
	HostKey string `json:"hostKey"`
}

// fetchSSHIdentity asks the Workspace's Agent which process it is and which host key it presents.
func (m *manager) fetchSSHIdentity(ctx context.Context, rt runtime.Runtime) (sshAgentIdentity, error) {
	var id sshAgentIdentity
	if rt.Endpoint() == "" {
		return id, errors.New("ssh identity: no endpoint")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rt.Endpoint()+"/ssh/identity", nil)
	if err != nil {
		return id, err
	}
	if rt.Token() != "" {
		req.Header.Set("Authorization", "Bearer "+rt.Token())
	}
	resp, err := agentStatsClient.Do(req)
	if err != nil {
		return id, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return id, fmt.Errorf("ssh identity: %s", resp.Status)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, sshIdentityMaxBody)).Decode(&id); err != nil {
		return sshAgentIdentity{}, fmt.Errorf("ssh identity: %w", err)
	}
	if id.BootID == "" || id.HostKey == "" {
		return sshAgentIdentity{}, errors.New("ssh identity: the Agent reported no boot id or host key")
	}
	return id, nil
}
