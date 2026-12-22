package opencode

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

var _ agents.LaunchDiscarder = agentImpl{}

// The discard runs inside the request that reports the failed launch, so both ways of deleting are
// bounded; vars for tests. discardAPITimeout is how long a server that hangs may delay that answer
// (serveClient alone allows 10 s). offlineDeleteTimeout covers a CLI that boots a private server of
// its own first: measured at 3 to 4 s on opencode 2.6.6, idle host.
var (
	discardAPITimeout    = 3 * time.Second
	offlineDeleteTimeout = 20 * time.Second
)

// DiscardUnpublishedLaunch implements agents.LaunchDiscarder: it deletes the conversation a launch
// that was never published created (a new one, or a fork's copy of its source) and forgets the
// slot's pointer to it. The slot is new and its name is random, so nothing would use the
// conversation again, and opencode keeps it in its database for good.
//
// The conversation is the one the slot's pointer names, which only this launch wrote: the slot is
// new, and a fork's source is never in it. A fork copy still carries its source's tags when the
// launch failed before it was named for its shell, so the tags say nothing here.
//
// A routed Managed session's own server is normally stopped by now, so its conversation is deleted
// through the CLI. A --standalone Terminal slot keeps both the conversation and the pointer: the
// pointer is what a later cleanup would find it by. A delete that fails keeps them too.
func (agentImpl) DiscardUnpublishedLaunch(m session.Meta) error {
	sid := session.UUID(m.Dir, m.Name)
	ses := sids.Read(sid)
	if ses == "" {
		return nil
	}
	if ses == m.ForkFrom {
		sids.Remove(sid) // never the source of a fork
		return nil
	}
	t := v2TargetFor(m)
	switch {
	case !t.offline:
		ctx, cancel := context.WithTimeout(context.Background(), discardAPITimeout)
		defer cancel()
		if err := apiJSONCtx(ctx, serveClient, http.MethodDelete, sessionPathURL(t.Addr, ses), nil, nil); err != nil &&
			!errors.Is(err, statusError(http.StatusNotFound)) {
			return fmt.Errorf("delete the conversation %s: %w", ses, err)
		}
	case m.DriverKind() == session.DriverManaged && m.Route != nil:
		if err := deleteConversationOffline(ses); err != nil {
			return fmt.Errorf("delete the conversation %s without its server: %w", ses, err)
		}
	default:
		// The expected end of such a launch, so not reported as a failed discard.
		log.Printf("opencode: session %s: conversation %s stays in the database, its --standalone server is out of reach", m.Name, ses)
		return nil
	}
	sids.Remove(sid)
	// The fork's exclusive record of the copy (claimSessionFor) names a conversation that is gone.
	_ = os.Remove(filepath.Join(paths.AgentStateDir(), "opencode-claim", url.PathEscape(ses)))
	return nil
}

// deleteConversationOffline deletes ses through `opencode session delete --standalone`, which runs
// a private server over the same database: opencode owns that schema, and af only reads it. The
// command loads no plugin and starts no MCP server (measured on 2.6.6), so nothing from the
// session's folder runs in it. A conversation that is gone already counts as deleted.
func deleteConversationOffline(ses string) error {
	spec := CurrentLaunch()
	if err := PrepareStart(spec); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), offlineDeleteTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, spec.Bin, "session", "delete", ses, "--standalone")
	cmd.Env = offlineDeleteEnv(os.Environ())
	cmd.Dir = paths.HomeDir()
	// A group of its own, so a timeout ends whatever the CLI started too.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 2 * time.Second
	out, err := cmd.CombinedOutput()
	if err == nil || strings.Contains(string(out), "Session not found: "+ses) {
		return nil
	}
	if ctx.Err() != nil {
		return fmt.Errorf("opencode session delete did not finish within %v%s", offlineDeleteTimeout, firstLine(string(out)))
	}
	return fmt.Errorf("opencode session delete: %w%s", err, firstLine(string(out)))
}

// offlineDeleteEnv is the environment of a session's private server without its route, which a
// delete does not need: it calls no model.
func offlineDeleteEnv(base []string) []string {
	drop := append([]string{"AF_SESSION_SID", "AF_SESSION_NAME", "AF_WORK_DIR", sharedServeEnv,
		"OPENCODE_SERVER_USERNAME", "OPENCODE_SERVER_PASSWORD"}, routeUnset...)
	return withoutEnv(base, append(drop, routeServeSecretEnv()...)...)
}
