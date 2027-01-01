package sessionx

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"strconv"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/claude"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/fstore"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/projectx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// InstallProjectBlock lets the drivers present a coordinator's block after a compaction. Called once
// at boot.
func InstallProjectBlock() { agents.ProjectBlock = blockAfterCompaction }

// blockAfterCompaction is the block name was started with, its role included: what the project says
// now is for new sessions (ADR 0158 decision 7). Only the current coordinator and a repository
// session have one; a former coordinator, a fork and a worker have none.
func blockAfterCompaction(name string) (string, error) {
	m, st := session.ReadMetaState(name)
	if st == session.MetaUnreadable {
		return "", fmt.Errorf("the record of session %s could not be read", name)
	}
	is, err := isCoordinator(m)
	if err != nil {
		return "", err
	}
	if !is {
		if repositorySessionOf(m) == "" {
			return "", nil
		}
		r, _, err := repositoryBlocks.Load(name)
		if errors.Is(err, fstore.ErrDamaged) || r.Project != m.ProjectID {
			return "", nil
		}
		if err != nil {
			return "", err
		}
		// The value of this moment, not the one the session started with.
		return projectx.WithMergePermission(r.Block, mayMergeNow(m)), nil
	}
	p, _, err := projectPrompts.Load(name)
	if errors.Is(err, fstore.ErrDamaged) {
		return "", nil // it stays so, and there is nothing to present
	}
	if err != nil || p.Project != m.ProjectID {
		return "", err
	}
	if p.Block == "" {
		return "", nil
	}
	// A coordinator started before the role existed gets it here.
	return projectx.WithRole(p.Block), nil
}

// sessionStartOutput is what claude reads from a SessionStart hook.
type sessionStartOutput struct {
	HookSpecificOutput sessionStartContext `json:"hookSpecificOutput"`
}

type sessionStartContext struct {
	HookEventName     string `json:"hookEventName"`
	AdditionalContext string `json:"additionalContext"`
}

// RunProjectBlockHook is `workspace-agent session-project-block <n>`, claude's SessionStart hook of a
// coordinator: after a compaction it prints part n of the block. It prints nothing it is not sure
// about, and never fails: a hook's error is shown to the member.
func RunProjectBlockHook(args []string) {
	in := decodeHookStdin()
	if len(args) != 1 || in.source != "compact" {
		return
	}
	n, err := strconv.Atoi(args[0])
	sid := claude.NormalizeHookSID(in.sessionID)
	if err != nil || n < 0 || sid == "" {
		return
	}
	for _, m := range session.ListMetas() {
		if session.UUID(m.Dir, m.Name) != sid {
			continue
		}
		block, err := blockAfterCompaction(m.Name)
		if err != nil {
			log.Printf("present the project again to %s: %v", m.Name, err)
			return
		}
		if parts := projectx.Again(block, claude.ProjectPartSize); n < len(parts) {
			_ = json.NewEncoder(os.Stdout).Encode(sessionStartOutput{sessionStartContext{"SessionStart", parts[n]}})
		}
		return
	}
}
