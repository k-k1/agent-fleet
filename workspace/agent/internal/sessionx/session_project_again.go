package sessionx

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"strconv"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/claude"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/fstore"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/projectx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// InstallProjectBlock lets the drivers present a coordinator's block after a compaction. Called once
// at boot.
func InstallProjectBlock() {
	agents.ProjectBlock = blockAfterCompaction
	agents.ResetBlock = blockForNewThread
	claude.NoteOwed = noteOwed
	agents.TurnStarted = func(m session.Meta, conversation string) {
		if a, ok := AgentOf(m.Kind).(agents.ConversationLeaver); ok {
			noteTurnStarted(m.Name, a.LastLeft(m), conversation)
		}
	}
}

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
	if resetTook(m, p) {
		p.Block = p.Reset.Block
	}
	// A Managed thread that replaced a lost one before anything was said in it still owes the note.
	note := ""
	if a, ok := AgentOf(m.Kind).(agents.ManagedResetter); ok && m.DriverKind() == session.DriverManaged && a.Unstarted(m) {
		note = noteForReplaced(m, lastLeftOf(m))
	}
	if p.Block == "" {
		return "", nil
	}
	// A coordinator started before the role existed gets it here.
	return projectx.WithRole(p.Block) + note, nil
}

// resetTook: what a reset composed counts once the session has left, by a reset, the conversation it
// was composed over. A thread replaced for another reason is not that.
func resetTook(m session.Meta, p projectPrompt) bool {
	if p.Reset == nil {
		return false
	}
	a, ok := AgentOf(m.Kind).(agents.ManagedResetter)
	return ok && a.HasLeft(m, p.Reset.From)
}

// blockForNewThread composes the block for the thread that takes from's place, and stores it beside
// the one from has: a reset that fails leaves from's as it was, and one that stops right after it took
// still presents the new one.
func blockForNewThread(name, from string) (string, error) {
	block, err := blockAfterReset(name, false)
	if block == "" || err != nil {
		return "", err
	}
	p, found, err := projectPrompts.Load(name)
	if !found || err != nil {
		return block + noteSection(name, from), err
	}
	m, ok := session.ReadMeta(name)
	// An earlier reset that took is the block from has.
	if ok && resetTook(m, p) {
		p.Block = p.Reset.Block
	}
	p.Reset = &resetPromptBlock{From: from, Block: block}
	// The note goes with this once; what is stored is what a compaction presents again.
	return block + noteSection(name, from), projectPrompts.Write(name, p)
}

// sessionStartOutput is what claude reads from a SessionStart hook.
type sessionStartOutput struct {
	HookSpecificOutput sessionStartContext `json:"hookSpecificOutput"`
}

type sessionStartContext struct {
	HookEventName     string `json:"hookEventName"`
	AdditionalContext string `json:"additionalContext"`
}

// blockAfterReset is the block for a conversation that starts empty in the same session (/clear):
// whoever has one after a compaction gets one here, a coordinator's composed from what the project
// says now. keep stores it, so that a later compaction presents the same one.
func blockAfterReset(name string, keep bool) (string, error) {
	stored, err := blockAfterCompaction(name)
	if stored == "" || err != nil {
		return "", err
	}
	m, ok := session.ReadMeta(name)
	if !ok {
		return "", nil
	}
	if is, err := isCoordinator(m); !is || err != nil {
		return stored, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, block, err := projectx.ForCoordinator(ctx, m.ProjectID)
	if err != nil {
		log.Printf("compose the project again for %s, presenting the one it started with: %v", name, err)
		return stored, nil
	}
	if keep {
		if p, found := projectPrompts.Read(name); found && p.Block != block {
			p.Block = block
			if err := projectPrompts.Write(name, p); err != nil {
				log.Printf("keep the project block of %s: %v", name, err)
			}
		}
	}
	return block, nil
}

// RunProjectBlockHook is `workspace-agent session-project-block <n>`, claude's SessionStart hook of a
// coordinator: after a compaction or a reset it prints part n of the block. It prints nothing it is not sure
// about, and never fails: a hook's error is shown to the member.
func RunProjectBlockHook(args []string) {
	in := decodeHookStdin()
	// "startup" and "resume" are hooked only to the launch of a conversation that a reset started and
	// that does not hold the block yet.
	if len(args) != 1 || (in.source != "compact" && in.source != "clear" && in.source != "startup" && in.source != "resume") {
		return
	}
	n, err := strconv.Atoi(args[0])
	sid := claude.NormalizeHookStartSID(in.sessionID, in.source)
	if err != nil || n < 0 || sid == "" {
		return
	}
	for _, m := range session.ListMetas() {
		if session.UUID(m.Dir, m.Name) != sid {
			continue
		}
		var block string
		switch {
		case in.source == "compact":
			block, err = blockAfterCompaction(m.Name)
		case in.source == "clear" || claude.NeedsBlock(sid, in.sessionID):
			block, err = blockAfterReset(m.Name, n == 0)
			if block != "" {
				block += noteForConversation(m.Name, claude.ComingFrom(sid, in.sessionID), in.sessionID)
			}
		}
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
