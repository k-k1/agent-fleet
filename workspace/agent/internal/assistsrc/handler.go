package assistsrc

import (
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpreg"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/memberorigin"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/memoryx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/uiprefs"
)

// MaxRequest bounds the body of a signed request.
const MaxRequest = 32 << 10

var agent = &Service{
	Dir:     filepath.Join(paths.AgentStateDir(), "assistant-sources"),
	Now:     time.Now,
	Allowed: mcpreg.AssistantSourcesAllowed,
	Servers: mcpreg.SourceServers,
	Problem: memoryx.ReviewTextProblem,
	Zone:    memberZone,
}

// Default is the Agent's own sources: what Refresh and the daily run read.
func Default() *Service { return agent }

func memberZone() *time.Location {
	if name := uiprefs.EffectiveTimeZone(); name != "" {
		if l, err := time.LoadLocation(name); err == nil {
			return l
		}
	}
	return time.Local
}

// listWire is the answer of GET /assistant/sources. Enabled is the tenant switch, Servers what a
// new source may name: null, with ServersUnread, when the server definitions could not be read.
type listWire struct {
	Sources       []View       `json:"sources"`
	Servers       []ServerView `json:"servers"`
	ServersUnread bool         `json:"serversUnread,omitempty"`
	Enabled       bool         `json:"enabled"`
}

// toolsWire is the answer of POST /assistant/sources/tools.
type toolsWire struct {
	Tools []ToolView `json:"tools"`
}

// HandleList is GET /assistant/sources.
func HandleList(w http.ResponseWriter, r *http.Request) { agent.handleList(w, r) }

// HandleTools is POST /assistant/sources/tools {"serverId"}: it starts the server, so it is signed.
func HandleTools(w http.ResponseWriter, r *http.Request) { agent.handleTools(w, r) }

// HandleRun is POST /assistant/sources/run: the member's run by hand.
func HandleRun(w http.ResponseWriter, r *http.Request) { agent.handleRun(w, r) }

// HandleSave is POST /assistant/sources/save: the member's press on Save.
func HandleSave(w http.ResponseWriter, r *http.Request) { agent.handleSave(w, r) }

// HandleDelete is POST /assistant/sources/delete {"id"}.
func HandleDelete(w http.ResponseWriter, r *http.Request) { agent.handleDelete(w, r) }

// handleList shows what is saved even when the server definitions cannot be read: the member can
// still see and delete it. Both halves of the answer come from one reading of the definitions.
func (s *Service) handleList(w http.ResponseWriter, _ *http.Request) {
	// The arguments can hold what the member would not want kept by a cache.
	w.Header().Set("Cache-Control", "no-store")
	servers, serr := s.Servers()
	list, err := s.shown(servers)
	if err != nil {
		s.fail(w, err)
		return
	}
	out := listWire{Sources: list, Enabled: s.allowed()}
	if serr != nil {
		s.logf("the servers could not be read: %v", serr)
		out.ServersUnread = true
	} else {
		out.Servers = offered(servers)
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

// signed decodes the body of a request that carries the member's mark.
func signed(w http.ResponseWriter, r *http.Request, into any) bool {
	if !memberorigin.RefuseUnverified(w, r) {
		return false
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, MaxRequest)).Decode(into); err != nil {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return false
	}
	return true
}

func (s *Service) handleTools(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ServerID string `json:"serverId"`
		Listed   string `json:"listed"`
	}
	if !signed(w, r, &in) {
		return
	}
	tools, err := s.Tools(r.Context(), in.ServerID, in.Listed)
	if err != nil {
		s.fail(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, toolsWire{Tools: tools})
}

func (s *Service) handleRun(w http.ResponseWriter, r *http.Request) {
	var in Call
	if !signed(w, r, &in) {
		return
	}
	res, err := s.Run(r.Context(), in)
	if err != nil {
		s.fail(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, res)
}

func (s *Service) handleSave(w http.ResponseWriter, r *http.Request) {
	var in struct {
		RunID string `json:"runId"`
		Call
	}
	if !signed(w, r, &in) {
		return
	}
	v, err := s.Save(in.RunID, in.Call)
	if err != nil {
		s.fail(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, v)
}

func (s *Service) handleDelete(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ID string `json:"id"`
	}
	if !signed(w, r, &in) {
		return
	}
	if err := s.Delete(in.ID); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// fail answers an error. A reason becomes the code assistant_source_<reason>; anything else that
// is not the member's own mistake is logged and answered without its text.
func (s *Service) fail(w http.ResponseWriter, err error) {
	var f Failure
	switch {
	case errors.As(err, &f):
		status := http.StatusConflict
		if f == ReasonTenantOff {
			status = http.StatusForbidden
		}
		httpx.WriteErr(w, status, "assistant_source_"+string(f), "the call was not made or its answer not taken: "+string(f))
	case errors.Is(err, ErrNotFound):
		httpx.WriteErr(w, http.StatusNotFound, "assistant_source_not_found", err.Error())
	case errors.Is(err, ErrRun):
		httpx.WriteErr(w, http.StatusConflict, "assistant_source_run_stale", err.Error())
	case errors.Is(err, ErrSecret):
		httpx.WriteErr(w, http.StatusBadRequest, "assistant_source_secret_args", err.Error())
	case errors.Is(err, ErrFull):
		httpx.WriteErr(w, http.StatusConflict, "assistant_source_full", err.Error())
	case errors.Is(err, ErrRequest), errors.Is(err, errArgs), errors.Is(err, errPlaceholder), errors.Is(err, errNoDay):
		httpx.WriteErr(w, http.StatusBadRequest, "bad_request", err.Error())
	default:
		s.logf("request failed: %v", err)
		httpx.WriteErr(w, http.StatusInternalServerError, "assistant_source_failed", "the sources could not be read or saved")
	}
}
