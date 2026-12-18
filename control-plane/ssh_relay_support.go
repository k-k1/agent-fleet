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

// initSSHServed settles whether the deployment serves SSH once, from the public URL, before any
// background worker runs: a start a reconciler makes right after a restart must see the same
// answer as one a member asks for.
func (m *manager) initSSHServed(publicBaseURL string) {
	_, httpsOK := sshOrigin(publicBaseURL)
	m.sshSigninServed.Store(sshSigninSwitchesFromEnv().on && httpsOK)
}

// openSSHIncarnation is called at a start, before the runtime is built with the env it returns:
// it records a new incarnation, which opens admission for it, and hands back the env var for the
// Agent and the incarnation itself. "" when the deployment does not serve SSH, or when the record
// could not be written (the Agent then refuses every stream, which is closed, not open).
func (m *manager) openSSHIncarnation(ctx context.Context, ws store.Workspace) (env, incarnation string) {
	if !m.sshRelayServed() {
		return "", ""
	}
	inc := newSSHIncarnation()
	if err := m.store.BeginSSHIncarnation(ctx, ws.ID, ws.MembershipID, ws.TenantID, inc, time.Now().Unix()); err != nil {
		log.Printf("ssh: record incarnation (ws=%s): %v", ws.ID, err)
		return "", ""
	}
	return sshIncarnationEnv + "=" + inc, inc
}

// The Agent is not up when a start returns, so its host key is read on a beat until it answers.
// Both are variables for the tests.
var (
	sshHostKeyAfterStartEvery  = 2 * time.Second
	sshHostKeyAfterStartBudget = 10 * time.Minute
)

// recordSSHHostKeyAfterStart reads the host key of the Agent a start has just brought up, over the
// authenticated channel, and hands it to RecordSSHHostKey, so `trust` can pin it before any stream
// has been opened (the helper refuses to connect with nothing pinned) and a key that changed since
// the last start is held at once, not at the first stream. A key on record from an earlier start
// does not end the loop: only a successful record, a record closed or moved to another incarnation,
// or the budget does. An answer for another incarnation (an old task behind the same endpoint
// during a move) is asked again. One loop per incarnation.
func (m *manager) recordSSHHostKeyAfterStart(ws store.Workspace, rt runtime.Runtime, incarnation string) {
	m.sshHostKeyLoop(ws, rt, incarnation, true)
}

func (m *manager) sshHostKeyLoop(ws store.Workspace, rt runtime.Runtime, incarnation string, verifyKnown bool) {
	if incarnation == "" {
		return
	}
	if _, running := m.sshKeyLoops.LoadOrStore(ws.ID+"/"+incarnation, struct{}{}); running {
		return
	}
	defer m.sshKeyLoops.Delete(ws.ID + "/" + incarnation)
	ctx, cancel := context.WithTimeout(context.Background(), sshHostKeyAfterStartBudget)
	defer cancel()
	t := time.NewTicker(sshHostKeyAfterStartEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if m.tryRecordSSHHostKey(ctx, ws, rt, incarnation, verifyKnown) {
			return
		}
	}
}

// tryRecordSSHHostKey makes one attempt; true means there is nothing more to do for incarnation.
// With verifyKnown false a key already on record ends it (the recovery of a first pin owed).
func (m *manager) tryRecordSSHHostKey(ctx context.Context, ws store.Workspace, rt runtime.Runtime, incarnation string, verifyKnown bool) bool {
	row, found, err := m.store.GetSSHWorkspace(ctx, ws.ID)
	if err != nil {
		return false
	}
	if !found || row.Incarnation != incarnation || (!verifyKnown && row.HostKey != "") {
		return true
	}
	actx, cancel := context.WithTimeout(ctx, sshReauthTimeout)
	defer cancel()
	id, err := m.fetchSSHIdentity(actx, rt)
	if err != nil || id.Incarnation != incarnation {
		return false
	}
	_, err = m.store.RecordSSHHostKey(actx, ws.ID, incarnation, id.HostKey, time.Now().Unix())
	return err == nil || errors.Is(err, store.ErrSSHStaleIncarnation)
}

// sshHostKeyRecoveryEvery is how often the Control Plane looks for first pins that are still owed.
var sshHostKeyRecoveryEvery = 2 * time.Minute

// runSSHHostKeyRecovery brings back a first pin that a restart of the Control Plane cut short. It
// is a loop of its own, not part of the usage sampler or the idle reaper, because both can be
// switched off and this one must not depend on either.
func (m *manager) runSSHHostKeyRecovery(ctx context.Context) {
	t := time.NewTicker(sshHostKeyRecoveryEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			m.sweepSSHHostKeys(ctx)
		}
	}
}

// sweepSSHHostKeys starts the loop for each running Workspace whose open incarnation has no key.
// It reads one query when nothing is owed.
func (m *manager) sweepSSHHostKeys(ctx context.Context) {
	if !m.sshSigninServed.Load() {
		return
	}
	rows, err := m.store.ListSSHWorkspacesAwaitingKey(ctx)
	if err != nil || len(rows) == 0 {
		return
	}
	byTenant := map[string][]store.Workspace{}
	for _, row := range rows {
		wss, ok := byTenant[row.TenantID]
		if !ok {
			if wss, err = m.store.ListWorkspaces(ctx, row.TenantID); err != nil {
				continue
			}
			byTenant[row.TenantID] = wss
		}
		for _, ws := range wss {
			if ws.ID != row.WorkspaceID {
				continue
			}
			rt := m.runtimeFor(ws, noSecretKeys)
			if st, err := runtime.StateWithError(ctx, rt); err == nil && st == "running" {
				go m.sshHostKeyLoop(ws, rt, row.Incarnation, false)
			}
		}
	}
}

// sshCloseAttempts and sshCloseTimeout bound the writes that close admission: a stop waits for
// them, but not for long.
const (
	sshCloseAttempts = 3
	sshCloseTimeout  = 5 * time.Second
)

// closeSSHAdmission is called by the paths the Control Plane stops or destroys a Workspace by,
// before it stops the runtime: once the write has committed the relay admits no stream for the
// incarnation that is ending, whatever becomes of the stop. If every attempt fails the stop goes
// on with the write undone, and what then ends admission is the Agent (below), not the database.
//
// It does not depend on the deployment switch (a replica that serves no SSH may be the one that
// stops a Workspace another one started), runs on a context of its own (the stop may be what is
// being cancelled), retries a failed write briefly and then lets the stop go on. A stop that
// then fails leaves admission closed: an error from a stop does not say it did not begin (ECS can
// lose the answer to a request that went through, Kubernetes can fail waiting for one that
// did), so the failure that is safe is the one that costs the Workspace its SSH until its next
// start, not the one that opens it again while the old Agent is on its way down.
//
// What guarantees that no stream outlives the stop is not this write but the Agent: told to stop
// (SIGTERM, which a container stop, an ECS task stop and a scale to zero send first) it refuses
// new streams and ends the open ones (sshx.Drain). A stream admitted between the request to stop
// and that signal ends with it. A stop that sends no signal takes the Agent with it.
func (m *manager) closeSSHAdmission(ctx context.Context, ws store.Workspace) {
	// This replica's streams to the Workspace end now; other replicas' end at their next re-check.
	// Twice: once so that nothing waits on the database, and once after the close has committed
	// (or every attempt failed), because a stream that registered between the first sweep and the
	// commit has been admitted and would otherwise outlive the stop. A stream that registers
	// after the commit is refused at admission.
	m.sshStreams.closeWorkspace(ws.ID)
	m.retrySSH(ctx, ws.ID, "", func(c context.Context) error { return m.store.CloseSSHIncarnation(c, ws.ID) })
	m.sshStreams.closeWorkspace(ws.ID)
}

// closeSSHIncarnationIf takes back the incarnation a failed start opened, and only that one: a
// later start's is left alone.
func (m *manager) closeSSHIncarnationIf(ctx context.Context, ws store.Workspace, incarnation string) {
	if incarnation == "" {
		return
	}
	m.retrySSH(ctx, ws.ID, incarnation, func(c context.Context) error { return m.store.CloseSSHIncarnationIf(c, ws.ID, incarnation) })
}

func (m *manager) retrySSH(ctx context.Context, wsID, incarnation string, do func(context.Context) error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sshCloseTimeout)
	defer cancel()
	var err error
	for attempt, wait := 0, 100*time.Millisecond; attempt < sshCloseAttempts; attempt, wait = attempt+1, wait*3 {
		if err = do(ctx); err == nil {
			return
		}
		if attempt == sshCloseAttempts-1 {
			break // nothing left to wait for
		}
		select {
		case <-ctx.Done():
		case <-time.After(wait):
		}
	}
	log.Printf("ssh: could not update admission (ws=%s incarnation=%s): %v; the Agent's own drain is what is left", wsID, incarnation, err)
}

// sshAgentIdentity is what the Agent's GET /ssh/identity answers.
type sshAgentIdentity struct {
	BootID  string `json:"bootId"`
	HostKey string `json:"hostKey"`
	// Incarnation is the one this Agent process was started with (empty from an Agent that
	// predates it). The relay refuses a Workspace whose Agent reports another than the one the
	// Control Plane issued.
	Incarnation string `json:"incarnation"`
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
	// The host key is stored, pinned and compared as text, so it has to be a key: a corrupt public
	// half must not become what is trusted first.
	_, canonical, _, ok := parseSSHEd25519(id.HostKey)
	if id.BootID == "" || !ok {
		return sshAgentIdentity{}, errors.New("ssh identity: the Agent reported no boot id or no usable host key")
	}
	id.HostKey = canonical
	return id, nil
}
