package grok

import (
	"encoding/json"
	"io"
	"log"
	"os"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/fstore"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
)

// HookSubcommand is the Agent command installed in the Grok hook groups.
const HookSubcommand = "grok-hook"

type terminalLaunch struct {
	Nonce     string    `json:"nonce"`
	PromptID  string    `json:"promptId,omitempty"`
	Active    bool      `json:"active,omitempty"`
	StartedAt time.Time `json:"startedAt,omitzero"`
}

var launches = fstore.JSON[terminalLaunch](paths.AgentStateDir, "grok-launch", ".json")

func withSlotLock(slot string, update func() error) error {
	return withLock(launches.Path(slot)+".lock", update)
}

type hookInput struct {
	SessionID        string `json:"session_id"`
	SessionIDCamel   string `json:"sessionId"`
	Reason           string `json:"reason"`
	PromptID         string `json:"promptId"`
	SubagentType     string `json:"subagentType"`
	NotificationType string `json:"notificationType"`
}

// RunHook observes Terminal state without rejecting or modifying the prompt.
func RunHook(args []string) {
	name, nonce := os.Getenv(agents.SessionNameEnvVar), os.Getenv(routeEnv)
	if len(args) != 1 || nonce == "" || !session.ValidName(name) {
		return
	}
	m, ok := session.ReadMeta(name)
	if !ok || m.Kind != Kind || m.DriverKind() == session.DriverManaged {
		return
	}
	var input hookInput
	if json.NewDecoder(io.LimitReader(os.Stdin, 1<<20)).Decode(&input) != nil {
		return
	}
	if input.SessionID == "" {
		input.SessionID = input.SessionIDCamel
	}
	now := time.Now()
	started, err := recordHook(session.UUID(m.Dir, m.Name), nonce, args[0], input, now)
	if err != nil {
		log.Printf("grok: could not record %s hook: %v", args[0], err)
		return
	}
	recordTerminalUsage(m, input.SessionID, started, now)
}

func recordHook(slot, nonce, event string, in hookInput, now time.Time) (time.Time, error) {
	if !validID(in.SessionID) || in.SubagentType != "" || nonce == "" {
		return time.Time{}, nil
	}
	var started time.Time
	err := withSlotLock(slot, func() error {
		launch, ok := launches.Read(slot)
		if !ok || launch.Nonce != nonce {
			return nil
		}
		// Write the pin under the launch lock. A nested CLI can inherit AF_GROK_ROUTE,
		// but a second conversation may never take over an already attributed slot.
		if sid := sids.Read(slot); sid == "" {
			if err := sids.Put(slot, in.SessionID); err != nil {
				return err
			}
		} else if sid != in.SessionID {
			return nil
		}

		switch event {
		case "UserPromptSubmit":
			if in.PromptID != "" && in.PromptID == launch.PromptID {
				return nil
			}
			if launch.Active && in.PromptID == "" && launch.PromptID != "" {
				return nil
			}
			launch.PromptID, launch.Active, launch.StartedAt = in.PromptID, true, now
			if err := launches.Write(slot, launch); err != nil {
				return err
			}
			status.PersistOpen(slot, "working", in.PromptID)
		case "Stop", "StopFailure", "StopCancelled", "Notification":
			settled, err := settleHook(slot, event, in, launch)
			if settled && event == "Stop" {
				started = launch.StartedAt
			}
			return err
		}
		return nil
	})
	return started, err
}

func settleHook(slot, event string, in hookInput, launch terminalLaunch) (bool, error) {
	if !launch.Active || (launch.PromptID != "" && in.PromptID != launch.PromptID) {
		return false, nil
	}
	var reason string
	switch event {
	case "Stop":
		if in.Reason != "end_turn" {
			return false, nil
		}
	case "Notification":
		// A delayed idle notification without a prompt id cannot close a newer turn.
		if in.NotificationType != "idle_prompt" || in.PromptID == "" || in.PromptID != launch.PromptID {
			return false, nil
		}
	case "StopFailure":
		reason = status.TurnEndReasonFailed
	case "StopCancelled":
		reason = status.TurnEndReasonAborted
	}
	launch.Active = false
	if launch.PromptID == "" {
		launch.PromptID = in.PromptID
	}
	if err := launches.Write(slot, launch); err != nil {
		return false, err
	}
	persist := status.PersistTurnEndFor
	if event == "Stop" {
		persist = status.PersistStopHookEnd
	}
	persist(slot, "idle", reason, launch.PromptID)
	return true, nil
}
