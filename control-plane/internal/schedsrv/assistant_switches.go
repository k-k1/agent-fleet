package schedsrv

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/runtime"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// The member's side of the start for the daily summary: the pause switch and the permission, held
// here so that both can be changed while the workspace is stopped. Every change of them goes through
// these handlers. Where the Control Plane holds a member's switches it is the one place a change is
// decided: it is recorded here before the Agent hears of it, and the Agent takes the pause switch and the
// hour over by GET /internal/assistant-switches, so that a failure half way leaves no start that the
// member stopped.

var errAssistantWakeBusy = errors.New("the Assistant's switches kept changing")

const (
	maxSwitchRequest = 4 << 10
	// zoneWriteHold is longer than a relayed change of the settings may take to reach the Agent.
	zoneWriteHold   = 3 * time.Minute
	maxVoiceAnswer  = 64 << 10
	switchAgentWait = 20 * time.Second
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
	Hour    int   `json:"hour"`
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
		aerr = s.setPaused(r.Context(), mv.MembershipID, *in.Paused)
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
	} else if !found || old.Zone == "" || old.ZoneSeq != old.ZoneRead {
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
	if voice != nil {
		s.FollowZone(ctx, membershipID, agent)
	}
	return nil
}

func (s AssistantSwitches) setPaused(ctx context.Context, membershipID string, paused bool) *APIError {
	_, found, err := changeAssistantWake(ctx, s.Store, membershipID, s.Now(), false, func(x *store.AssistantWake) { x.Paused = paused })
	if err != nil {
		return internalErr(err)
	}
	if !found {
		return &APIError{http.StatusConflict, "assistant_wake_not_held", "change this while the workspace is running"}
	}
	// The Agent asks before it speaks, so nothing has to reach it from here.
	return nil
}

// voiceSwitches reads the pause switch and the hour out of a change of the voice. They come alone: the
// Agent refuses some of what can stand beside them, and recording one of a request that is then refused
// would change the booking by an invalid request. Keys are matched as encoding/json matches them.
func voiceSwitches(body []byte) (off *bool, hour *int, ok bool) {
	var keys map[string]json.RawMessage
	if json.Unmarshal(body, &keys) != nil {
		return nil, nil, false
	}
	for key, raw := range keys {
		var target any
		switch {
		case strings.EqualFold(key, "off"):
			target = &off
		case strings.EqualFold(key, "hour"):
			target = &hour
		default:
			continue
		}
		if len(keys) != 1 || json.Unmarshal(raw, target) != nil {
			return nil, nil, false
		}
	}
	return off, hour, hour == nil || *hour >= 0 && *hour <= 23
}

// Voice is POST /api/assistant/voice. What it sets of the pause switch and the hour is recorded here
// first and then passed on.
func (s AssistantSwitches) Voice(w http.ResponseWriter, r *http.Request, mv store.MembershipView, agent AssistantAgent) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxSwitchRequest))
	off, hour, ok := voiceSwitches(body)
	if err != nil || !ok {
		writeAPIErr(w, &APIError{http.StatusBadRequest, "bad_request", "invalid request: off and hour are each sent alone"})
		return
	}
	if !running(r.Context(), agent.RT) {
		writeAPIErr(w, &APIError{http.StatusConflict, "workspace_starting", "the workspace must be running"})
		return
	}
	if off != nil || hour != nil {
		if _, _, err := changeAssistantWake(r.Context(), s.Store, mv.MembershipID, s.Now(), false, func(x *store.AssistantWake) {
			if off != nil {
				x.Paused = *off
			}
			if hour != nil {
				x.Hour = *hour
			}
		}); err != nil {
			writeAPIErr(w, internalErr(err))
			return
		}
	}
	status, raw, err := s.askAgent(r.Context(), agent, http.MethodPost, "/assistant/voice", body)
	if err != nil {
		log.Printf("assistant: the change of the voice: %v", err)
		writeAPIErr(w, &APIError{http.StatusBadGateway, "agent_unavailable", "the workspace did not answer"})
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}

// MarkZone holds back the booked start before a change of the member's time zone is sent to the Agent,
// so that one that is saved and not followed starts nothing in the zone the member left.
func (s AssistantSwitches) MarkZone(ctx context.Context, membershipID string) error {
	_, _, err := s.Store.MarkAssistantZone(ctx, membershipID, s.Now().Add(zoneWriteHold).UTC().Format(time.RFC3339))
	return err
}

// FollowZone reads the member's time zone from the Agent that holds it and books anew. The mark it sets
// first voids any reading that began before, so that an older answer that arrives late changes nothing.
// A failure leaves the start held back, and the scheduler reads again. false: nothing was settled.
//
// The hold that MarkZone set stays: the scheduler reads once more after it, for a change that reached the
// Agent after this reading.
func (s AssistantSwitches) FollowZone(ctx context.Context, membershipID string, agent AssistantAgent) bool {
	if !running(ctx, agent.RT) {
		return false
	}
	seq, found, err := s.Store.MarkAssistantZone(ctx, membershipID, "")
	if err != nil || !found {
		if err != nil {
			log.Printf("assistant: the time zone of %s: %v", membershipID, err)
		}
		return false
	}
	status, raw, err := s.askAgent(ctx, agent, http.MethodGet, "/assistant/voice", nil)
	var v agentVoice
	if err != nil || status != http.StatusOK || json.Unmarshal(raw, &v) != nil || v.Zone == "" {
		log.Printf("assistant: the time zone of %s was not read: status %d, %v", membershipID, status, err)
		return false
	}
	row, _, err := changeAssistantWake(ctx, s.Store, membershipID, s.Now(), false, func(x *store.AssistantWake) {
		if x.ZoneSeq == seq {
			x.Zone = v.Zone
		}
	})
	if err == nil && row.ZoneSeq == seq {
		err = s.Store.SettleAssistantZone(ctx, membershipID, seq)
	}
	if err != nil {
		log.Printf("assistant: book %s anew for its time zone: %v", membershipID, err)
	}
	return err == nil && row.ZoneSeq == seq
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

// Internal is GET /internal/assistant-switches for the member's Agent.
func (s AssistantSwitches) Internal(w http.ResponseWriter, r *http.Request, membershipID string) {
	x, found, err := s.Store.AssistantWakeOf(r.Context(), membershipID)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	writeJSON(w, http.StatusOK, switchesReply{found, x.Version, x.Wake, x.Paused, x.Hour})
}
