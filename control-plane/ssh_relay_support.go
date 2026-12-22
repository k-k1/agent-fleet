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
	"sync"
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
// the last start is held at once. Recording marks the incarnation's key as verified; until then
// the store does not hand out the key carried over from the previous start. Only a record, a row
// closed or moved to another incarnation, or the budget ends it. An answer for another incarnation
// (an old task behind the same endpoint during a move) is asked again. One loop per incarnation.
func (m *manager) recordSSHHostKeyAfterStart(ws store.Workspace, rt runtime.Runtime, incarnation string) {
	m.sshHostKeyLoop(context.Background(), ws, rt, incarnation)
}

// sshHostKeyLoop returns true when nothing is owed for the incarnation any more, false when the
// budget or the parent context ended it first.
func (m *manager) sshHostKeyLoop(parent context.Context, ws store.Workspace, rt runtime.Runtime, incarnation string) bool {
	if incarnation == "" {
		return true
	}
	if _, running := m.sshKeyLoops.LoadOrStore(ws.ID+"/"+incarnation, struct{}{}); running {
		return true
	}
	defer m.sshKeyLoops.Delete(ws.ID + "/" + incarnation)
	ctx, cancel := context.WithTimeout(parent, sshHostKeyAfterStartBudget)
	defer cancel()
	t := time.NewTicker(sshHostKeyAfterStartEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return false
		case <-t.C:
		}
		if m.tryRecordSSHHostKey(ctx, ws, rt, incarnation) {
			return true
		}
	}
}

// tryRecordSSHHostKey makes one attempt; true means there is nothing more to do for incarnation.
// Every call it makes has a deadline of its own.
func (m *manager) tryRecordSSHHostKey(ctx context.Context, ws store.Workspace, rt runtime.Runtime, incarnation string) bool {
	rctx, rcancel := context.WithTimeout(ctx, sshReauthTimeout)
	row, found, err := m.store.GetSSHWorkspace(rctx, ws.ID)
	rcancel()
	if err != nil {
		return false
	}
	if !found || row.Incarnation != incarnation || row.HostKeyVerified {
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

// The recovery of owed checks is bounded: at most sshRecoveryMaxLoops loops at once, at most
// sshRecoveryMaxChecks Workspaces looked at per pass, and a Workspace whose loop failed is left
// alone for twice as long each time (up to sshRecoveryBackoffMax). Variables for the tests.
var (
	sshHostKeyRecoveryEvery = 2 * time.Minute
	sshRecoveryMaxLoops     = 4
	sshRecoveryMaxChecks    = 16
	sshRecoveryBackoffBase  = 2 * time.Minute
	sshRecoveryBackoffMax   = time.Hour
	sshRecoveryStateTimeout = 10 * time.Second
)

type sshBackoff struct {
	fails int
	until time.Time
}

// sshRecoveryState is what the recovery remembers between passes, on one replica.
type sshRecoveryState struct {
	mu      sync.Mutex
	running int
	backoff map[string]sshBackoff
}

func (r *sshRecoveryState) ready(key string, now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return !now.Before(r.backoff[key].until)
}

func (r *sshRecoveryState) acquire() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.running >= sshRecoveryMaxLoops {
		return false
	}
	r.running++
	return true
}

func (r *sshRecoveryState) release() {
	r.mu.Lock()
	r.running--
	r.mu.Unlock()
}

// result clears the memory of a success and doubles the wait after a failure.
func (r *sshRecoveryState) result(key string, ok bool, now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if ok {
		delete(r.backoff, key)
		return
	}
	if r.backoff == nil {
		r.backoff = map[string]sshBackoff{}
	}
	b := r.backoff[key]
	wait := sshRecoveryBackoffBase << min(b.fails, 20)
	if wait > sshRecoveryBackoffMax || wait <= 0 {
		wait = sshRecoveryBackoffMax
	}
	r.backoff[key] = sshBackoff{fails: b.fails + 1, until: now.Add(wait)}
	for k, v := range r.backoff { // forget Workspaces that have not been seen for a long while
		if now.Sub(v.until) > 2*sshRecoveryBackoffMax {
			delete(r.backoff, k)
		}
	}
}

// runSSHHostKeyRecovery brings back a check a restart of the Control Plane cut short. It is a loop
// of its own, not part of the usage sampler or the idle reaper, because both can be switched off
// and this one must not depend on either. Its loops end with ctx.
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

// sweepSSHHostKeys starts a loop for each running Workspace whose open incarnation is not verified
// yet, within the bounds above. The candidates come from a partial index, so a pass with nothing
// owed is one cheap query.
func (m *manager) sweepSSHHostKeys(ctx context.Context) {
	if !m.sshSigninServed.Load() {
		return
	}
	rows, err := m.store.ListSSHWorkspacesUnverified(ctx)
	if err != nil || len(rows) == 0 {
		return
	}
	checks := 0
	for _, row := range rows {
		key := row.WorkspaceID + "/" + row.Incarnation
		if !m.sshRecovery.ready(key, time.Now()) {
			continue
		}
		if checks++; checks > sshRecoveryMaxChecks {
			return
		}
		ws, found, err := m.store.GetWorkspaceByMembership(ctx, row.MembershipID)
		if err != nil || !found || ws.ID != row.WorkspaceID {
			continue
		}
		rt := m.runtimeFor(ws, noSecretKeys)
		sctx, cancel := context.WithTimeout(ctx, sshRecoveryStateTimeout)
		st, err := runtime.StateWithError(sctx, rt)
		cancel()
		if err != nil || st != "running" {
			m.sshRecovery.result(key, false, time.Now())
			continue
		}
		if !m.sshRecovery.acquire() {
			return
		}
		go func(ws store.Workspace, inc, key string) {
			defer m.sshRecovery.release()
			m.sshRecovery.result(key, m.sshHostKeyLoop(ctx, ws, rt, inc), time.Now())
		}(ws, row.Incarnation, key)
	}
}

// sshCloseAttempts and sshCloseTimeout bound the writes that close admission: a stop waits for
// them, but not for long.
const (
	sshCloseAttempts = 3
	sshCloseTimeout  = 5 * time.Second
)

// closeSSHAdmission is called by the paths that stop or destroy a Workspace (the pool's own
// through closeSSHAdmissionOfPoolStop), before the runtime is stopped: once the write has
// committed the relay admits no stream for the incarnation that is ending, whatever becomes of
// the stop. If every attempt fails the stop goes on with the write undone, and what then ends
// admission is the Agent (below), not the database.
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
// new streams and ends the open ones (sshx.Drain). A stream admitted because the write failed
// ends with that signal. A stop that sends no signal takes the Agent with it.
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

// closeSSHAdmissionOfPoolStop is runtime.Config.OnWorkspaceStopping: closeSSHAdmission for the
// stops the ecs-ec2 pool issues from inside the runtime, which knows the Workspace only by the
// membership and the name on its home volume. The lookup is retried like the close and bounded
// apart from it, so the stop waits for twice sshCloseTimeout at most. A volume that names another
// Workspace than the membership has now is not a reason to close the current one.
func (m *manager) closeSSHAdmissionOfPoolStop(ctx context.Context, membershipID, workspace string) {
	var ws store.Workspace
	var found bool
	m.retrySSH(ctx, workspace, "", func(c context.Context) (err error) {
		ws, found, err = m.store.GetWorkspaceByMembership(c, membershipID)
		return err
	})
	if !found {
		return // the member is gone, or retrySSH has logged a lookup that kept failing
	}
	if ws.ContainerName != workspace {
		log.Printf("ssh: the pool is stopping %s, which is not the Workspace of its member now (ws=%s); its admission is left as it is", workspace, ws.ID)
		return
	}
	m.closeSSHAdmission(ctx, ws)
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
