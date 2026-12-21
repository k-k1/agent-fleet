package opencode

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

var _ agents.LaunchDiscarder = agentImpl{}

// DiscardUnpublishedLaunch implements agents.LaunchDiscarder: it deletes the conversation a launch
// that was never published created on the serve (a new one, or a fork's copy of its source) and
// forgets the slot's pointer to it. The slot is new and its name is random, so nothing would use
// the conversation again, and opencode keeps it in its database for good.
//
// The conversation is the one the slot's pointer names, which only this launch wrote: the slot is
// new, and a fork's source is never in it. A fork copy still carries its source's tags when the
// launch failed before it was named for its shell, so the tags say nothing here. A server that is
// not running leaves both: the conversation cannot be reached, and the pointer is what a later
// cleanup would find it by.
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
	if t.offline {
		return fmt.Errorf("the server of %s is not running, so its conversation %s was kept", m.Name, ses)
	}
	if err := apiJSON("DELETE", sessionPathURL(t.Addr, ses), nil, nil); err != nil &&
		!errors.Is(err, statusError(http.StatusNotFound)) {
		return fmt.Errorf("delete the conversation %s: %w", ses, err)
	}
	sids.Remove(sid)
	// The fork's exclusive record of the copy (claimSessionFor) names a conversation that is gone.
	_ = os.Remove(filepath.Join(paths.AgentStateDir(), "opencode-claim", url.PathEscape(ses)))
	return nil
}
