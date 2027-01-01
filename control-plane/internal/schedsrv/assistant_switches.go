package schedsrv

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/runtime"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// The member's side of the start for the daily summary: the pause switch and the permission, held
// here so that both can be changed while the workspace is stopped. Every change of them goes through
// these handlers, and the Agent takes the switch over by GET /internal/assistant-switches.

var errAssistantWakeBusy = errors.New("the Assistant's switches kept changing")

const (
	maxSwitchRequest = 4 << 10
	maxVoiceAnswer   = 64 << 10
	switchAgentWait  = 20 * time.Second
)

// AssistantSwitches answers those requests. The caller has checked who asks and from where.
type AssistantSwitches struct {
	Store store.Store
	// Available reports whether this deployment can start a workspace by the clock.
	Available func() bool
	Client    *http.Client
	Now       func() time.Time
}

// AssistantAgent is the member's workspace for one request: its runtime, nil when there is none, and
// the header that marks a body of /assistant/voice as the member's ("" mark: none).
type AssistantAgent struct {
	RT   runtime.Runtime
	Sign func(body []byte) (header, mark string)
}

// switchesReply is what GET /internal/assistant-switches answers.
type switchesReply struct {
	Held    bool  `json:"held"`
	Version int64 `json:"version"`
	Wake    bool  `json:"wake"`
	Paused  bool  `json:"paused"`
}

// voiceOff is the change of the pause switch, as the Agent's /assistant/voice takes it.
type voiceOff struct {
	Off bool `json:"off"`
}

type assistantWakeView struct {
	// Available: a workspace can be started by the clock here. Held: the Control Plane holds the
	// switches of this member, so they can be changed while the workspace is stopped.
	Available bool `json:"available"`
	Held      bool `json:"held"`
	Wake      bool `json:"wake"`
	Paused    bool `json:"paused"`
}

// agentVoice is what is read of the Agent's /assistant/voice.
type agentVoice struct {
	Off      bool   `json:"off"`
	Shown    int    `json:"shown"`
	Hour     *int   `json:"hour"`
	Zone     string `json:"zone"`
	CanStart bool   `json:"canStart"`
}

func (s AssistantSwitches) view(ctx context.Context, membershipID string) (assistantWakeView, error) {
	w, found, err := s.Store.AssistantWakeOf(ctx, membershipID)
	return assistantWakeView{Available: s.Available(), Held: found, Wake: w.Wake, Paused: w.Paused}, err
}

// Get is GET /api/assistant/wake.
func (s AssistantSwitches) Get(w http.ResponseWriter, r *http.Request, mv store.MembershipView) {
	v, err := s.view(r.Context(), mv.MembershipID)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	writeJSON(w, http.StatusOK, v)
}

// Set is POST /api/assistant/wake with one of {"wake": …} and {"paused": …}.
func (s AssistantSwitches) Set(w http.ResponseWriter, r *http.Request, mv store.MembershipView, agent AssistantAgent) {
	var in struct {
		Wake   *bool `json:"wake"`
		Paused *bool `json:"paused"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxSwitchRequest)).Decode(&in); err != nil || (in.Wake == nil) == (in.Paused == nil) {
		writeAPIErr(w, &APIError{http.StatusBadRequest, "bad_request", "one of wake and paused is required"})
		return
	}
	var aerr *APIError
	if in.Wake != nil {
		aerr = s.setWake(r.Context(), mv.MembershipID, *in.Wake, agent)
	} else {
		aerr = s.setPaused(r.Context(), mv.MembershipID, *in.Paused, agent)
	}
	if aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	s.Get(w, r, mv)
}

func running(ctx context.Context, rt runtime.Runtime) bool {
	return rt != nil && rt.State(ctx) == "running"
}

func (s AssistantSwitches) setWake(ctx context.Context, membershipID string, wake bool, agent AssistantAgent) *APIError {
	old, found, err := s.Store.AssistantWakeOf(ctx, membershipID)
	if err != nil {
		return internalErr(err)
	}
	if !wake {
		_, _, err := changeAssistantWake(ctx, s.Store, membershipID, s.Now(), false, func(x *store.AssistantWake) { x.Wake = false })
		if err != nil {
			return internalErr(err)
		}
		return nil
	}
	if !s.Available() {
		return &APIError{http.StatusConflict, "assistant_wake_unavailable", "this deployment does not start workspaces by the clock"}
	}
	var voice *agentVoice
	if running(ctx, agent.RT) {
		status, raw, err := s.askAgent(ctx, agent, http.MethodGet, "/assistant/voice", nil)
		var v agentVoice
		if err != nil || status != http.StatusOK || json.Unmarshal(raw, &v) != nil {
			return &APIError{http.StatusBadGateway, "agent_unavailable", "the workspace's settings could not be read"}
		}
		if !v.CanStart || v.Hour == nil || v.Zone == "" {
			return &APIError{http.StatusConflict, "assistant_wake_unsupported", "the workspace must be updated before it can be started for this"}
		}
		if v.Shown == 0 {
			return &APIError{http.StatusConflict, "assistant_wake_not_told", "open the Assistant first: nothing is written before its first message was shown"}
		}
		voice = &v
	} else if !found || old.Zone == "" {
		return &APIError{http.StatusConflict, "assistant_wake_workspace", "the workspace must be running to allow this the first time"}
	}
	_, _, err = changeAssistantWake(ctx, s.Store, membershipID, s.Now(), true, func(x *store.AssistantWake) {
		x.Wake = true
		if voice != nil {
			x.Hour, x.Zone = *voice.Hour, voice.Zone
			if !found {
				x.Paused = voice.Off
			}
		}
	})
	if err != nil {
		return internalErr(err)
	}
	return nil
}

func (s AssistantSwitches) setPaused(ctx context.Context, membershipID string, paused bool, agent AssistantAgent) *APIError {
	if _, found, err := s.Store.AssistantWakeOf(ctx, membershipID); err != nil {
		return internalErr(err)
	} else if !found {
		return &APIError{http.StatusConflict, "assistant_wake_not_held", "change this while the workspace is running"}
	}
	// A running Agent takes it at once. One that is not asked takes it over when it starts.
	if running(ctx, agent.RT) {
		body, _ := json.Marshal(voiceOff{paused})
		if status, _, err := s.askAgent(ctx, agent, http.MethodPost, "/assistant/voice", body); err != nil || status != http.StatusOK {
			return &APIError{http.StatusBadGateway, "agent_unavailable", "the workspace did not take the change"}
		}
	}
	if _, _, err := changeAssistantWake(ctx, s.Store, membershipID, s.Now(), false, func(x *store.AssistantWake) { x.Paused = paused }); err != nil {
		return internalErr(err)
	}
	return nil
}

// Voice is POST /api/assistant/voice: the change goes to the Agent, and what it set of the switch and
// the hour is recorded here. Only what the request names is taken from the answer: the rest of the
// Agent's can be older than a change made while it was stopped.
func (s AssistantSwitches) Voice(w http.ResponseWriter, r *http.Request, mv store.MembershipView, agent AssistantAgent) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxSwitchRequest))
	var change struct {
		Off  *bool `json:"off"`
		Hour *int  `json:"hour"`
	}
	if err != nil || json.Unmarshal(body, &change) != nil {
		writeAPIErr(w, &APIError{http.StatusBadRequest, "bad_request", "invalid JSON body"})
		return
	}
	if !running(r.Context(), agent.RT) {
		writeAPIErr(w, &APIError{http.StatusConflict, "workspace_starting", "the workspace must be running"})
		return
	}
	status, raw, err := s.askAgent(r.Context(), agent, http.MethodPost, "/assistant/voice", body)
	if err != nil {
		log.Printf("assistant: the change of the voice: %v", err)
		writeAPIErr(w, &APIError{http.StatusBadGateway, "agent_unavailable", "the workspace did not answer"})
		return
	}
	if status == http.StatusOK {
		var v agentVoice
		if json.Unmarshal(raw, &v) == nil {
			if _, _, err := changeAssistantWake(r.Context(), s.Store, mv.MembershipID, s.Now(), false, func(x *store.AssistantWake) {
				if change.Off != nil {
					x.Paused = v.Off
				}
				if change.Hour != nil && v.Hour != nil {
					x.Hour = *v.Hour
				}
				if v.Zone != "" {
					x.Zone = v.Zone
				}
			}); err != nil {
				// Said to have failed, so that it is pressed again: a switch that is only half held would
				// start a workspace that the member paused.
				writeAPIErr(w, internalErr(err))
				return
			}
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}

func (s AssistantSwitches) askAgent(ctx context.Context, agent AssistantAgent, method, path string, body []byte) (int, []byte, error) {
	ctx, cancel := context.WithTimeout(ctx, switchAgentWait)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, agent.RT.Endpoint()+path, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	if method != http.MethodGet {
		req.Header.Set("Content-Type", "application/json")
		if header, mark := agent.Sign(body); mark != "" {
			req.Header.Set(header, mark)
		}
	}
	if tok := agent.RT.Token(); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := s.Client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxVoiceAnswer))
	return resp.StatusCode, raw, err
}

// Internal is GET /internal/assistant-switches for the member's Agent, which takes the pause switch over
// when its version is one it has not applied.
func (s AssistantSwitches) Internal(w http.ResponseWriter, r *http.Request, membershipID string) {
	x, found, err := s.Store.AssistantWakeOf(r.Context(), membershipID)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	writeJSON(w, http.StatusOK, switchesReply{found, x.Version, x.Wake, x.Paused})
}
