package pi

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"log"
	"os"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/routepolicy"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/routes"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

const approvalPreviewEnv = "AF_PI_APPROVALS_PREVIEW"

//go:embed approval.ts
var approvalExtension []byte

func approvalPreviewEnabled() bool { return os.Getenv(approvalPreviewEnv) == "1" }

func (d driver) LiveInteractionHandle(m session.Meta) (agents.ThreadHandle, bool) {
	return d.LiveHandle(m)
}

func (c *piRuntime) checkApprovalExtension(ctx context.Context) error {
	var reply struct {
		Commands []struct{ Name, Source string }
	}
	if err := c.rpc.call(ctx, rpcCommand{Type: "get_commands"}, &reply); err != nil {
		return err
	}
	for _, command := range reply.Commands {
		if command.Name == "af-approval-ready" && command.Source == "extension" {
			return nil
		}
	}
	return errors.New("Pi's tool approval extension did not load")
}

type extensionUIRequest struct {
	ID      string `json:"id"`
	Method  string `json:"method"`
	Title   string `json:"title"`
	Message string `json:"message"`
}

type extensionUIResponse struct {
	Type      string `json:"type"`
	ID        string `json:"id"`
	Confirmed bool   `json:"confirmed"`
	Cancelled bool   `json:"cancelled,omitempty"`
}

func (u extensionUIRequest) approval() *agents.Interaction {
	if u.Method != "confirm" || u.Title != "AF tool approval" || u.ID == "" {
		return nil
	}
	var tool struct {
		Tool  string `json:"tool"`
		Input struct {
			Command string `json:"command"`
			Path    string `json:"path"`
		} `json:"input"`
	}
	if json.Unmarshal([]byte(u.Message), &tool) != nil || tool.Tool == "" {
		return nil
	}
	summary := tool.Tool
	if tool.Input.Path != "" {
		summary += " " + tool.Input.Path
	}
	if tool.Input.Command != "" {
		summary = tool.Input.Command
	}
	approval := &agents.ApprovalRequest{Tool: tool.Tool, Summary: summary, Command: tool.Input.Command}
	return &agents.Interaction{ID: u.ID, Kind: agents.InteractionApproval, Prompt: summary, Approval: approval}
}

func (h *threadHandle) activeApprovalLocked() *agents.Interaction {
	if h.state != agents.TurnWaitingInteraction || len(h.approvals) == 0 || !h.availableLocked() {
		return nil
	}
	return h.approvals[0]
}

func (h *threadHandle) showApprovalLocked() {
	h.state = agents.TurnWaitingInteraction
	select {
	case h.events <- agents.Event{Kind: "interaction", TurnState: h.state, Interaction: h.approvals[0]}:
	default:
	}
}

func (h *threadHandle) handleUIRequest(ctx context.Context, child *piRuntime, req extensionUIRequest) error {
	if req.ID == "" {
		return errors.New("Pi sent an extension UI request without an ID")
	}
	if inter := req.approval(); inter != nil {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.child != child {
			return agents.ErrInteractionNotPending
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		for _, pending := range h.approvals {
			if pending.ID == inter.ID {
				return nil
			}
		}
		h.approvalCtx = ctx
		h.approvals = append(h.approvals, inter)
		if len(h.approvals) == 1 {
			h.showApprovalLocked()
		}
		return nil
	}
	log.Print("pi: cancelled an unsupported extension UI request")
	writeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	return child.rpc.sendUIResponse(writeCtx, extensionUIResponse{Type: "extension_ui_response", ID: req.ID, Cancelled: true}, func(write func() (bool, error)) error {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.child != child || !h.availableLocked() {
			return agents.ErrInteractionNotPending
		}
		return h.guardUIResponseLocked(writeCtx, child, func() error {
			_, err := write()
			return err
		})
	})
}

func (h *threadHandle) Respond(reply agents.InteractionReply) error {
	allowed := reply.Decision == agents.DecisionAllow
	if !allowed && reply.Decision != agents.DecisionDeny && reply.Decision != agents.DecisionCancel {
		return errors.New("Pi tool approvals take allow, deny or cancel")
	}
	if reply.Scope != "" && reply.Scope != agents.ScopeOnce {
		return errors.New("Pi can approve only the current tool call")
	}
	h.mu.Lock()
	inter, child, turn := h.activeApprovalLocked(), h.child, h.approvalCtx
	h.mu.Unlock()
	if inter == nil || inter.ID != reply.ID {
		return agents.ErrInteractionNotPending
	}
	ctx, cancel := context.WithTimeout(turn, 3*time.Second)
	defer cancel()
	frame := extensionUIResponse{Type: "extension_ui_response", ID: reply.ID, Confirmed: allowed, Cancelled: reply.Decision == agents.DecisionCancel}
	return child.rpc.sendUIResponse(ctx, frame, func(write func() (bool, error)) error {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.child != child || h.activeApprovalLocked() != inter {
			return agents.ErrInteractionNotPending
		}
		send := func() error {
			attempted, err := write()
			if err != nil {
				if attempted {
					child.rpc.closeWithError(err)
				}
				return err
			}
			h.approvals[0] = nil
			h.approvals = h.approvals[1:]
			if len(h.approvals) == 0 {
				h.setState(agents.TurnRunning)
			} else {
				h.showApprovalLocked()
			}
			return nil
		}
		err := h.guardUIResponseLocked(ctx, child, send)
		// Any answer can resume the model after the tool call, including a
		// denial. Abort the turn when admission refused the continuation.
		if err != nil && !errors.Is(err, errChatGPTChanging) && h.cancel != nil {
			h.setState(agents.TurnInterrupting)
			h.cancel()
		}
		return err
	})
}

func (h *threadHandle) guardUIResponseLocked(ctx context.Context, child *piRuntime, send func() error) error {
	if child.route.Route == routes.RouteChatGPTSubscription {
		return routepolicy.Dispatch(ctx, child.route.Route, func() error {
			chatGPTCurrent.RLock()
			defer chatGPTCurrent.RUnlock()
			if chatGPTUnconfirmedLocked() {
				return errChatGPTChanging
			}
			if ref := registrationRefusalLocked(child.authFile, child.route, h.meta.Model); ref != nil {
				return ref
			}
			return send()
		})
	}
	return secrets.Inspect(ctx, func(data *secrets.Data) error {
		if err := checkPiRuntimeKey(data, child.route, h.meta.Model); err != nil {
			return err
		}
		return routepolicy.Dispatch(ctx, child.route.Route, send)
	})
}
