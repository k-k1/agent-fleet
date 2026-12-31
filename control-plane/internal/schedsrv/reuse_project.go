package schedsrv

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/k-k1/agent-fleet/control-plane/internal/agentsession"
	"github.com/k-k1/agent-fleet/control-plane/internal/runtime"
)

// statusProjectPaused is the run status of a fire whose session belongs to a paused project (ADR
// 0158 decision 15). Only the Agent knows that, and it is asked again with each request of the run.
const statusProjectPaused = "skipped_project_paused"

var errProjectPaused = errors.New("the project of the session is paused")

// reuseRun is what the Agent says about the session before a run. The zero value is an Agent from
// before projects could be paused, or a schedule that has no session yet.
type reuseRun struct {
	// At is when the run began, by the Agent's clock. A pause that came since refuses the run's
	// requests, also one that is lifted again.
	At        string `json:"at"`
	Paused    bool   `json:"paused"`
	OfProject bool   `json:"of_project"`
}

// on names the run on the path of one of its requests.
func (r reuseRun) on(path string) string {
	if r.At == "" {
		return path
	}
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	return path + sep + "scheduled_run=" + url.QueryEscape(r.At)
}

// beginReuseRun asks the Agent about the session name, which may be archived or deleted.
func (f *WakeFirer) beginReuseRun(ctx context.Context, rt runtime.Runtime, name string) (reuseRun, error) {
	if name == "" {
		return reuseRun{}, nil
	}
	return f.askReuseRun(ctx, rt, name, reuseRun{})
}

// askReuseRun is beginReuseRun, and for a run that has begun it says Paused also when a pause has come
// and gone since.
func (f *WakeFirer) askReuseRun(ctx context.Context, rt runtime.Runtime, name string, begun reuseRun) (reuseRun, error) {
	var run reuseRun
	body, status, err := f.agentReq(ctx, rt, http.MethodGet, begun.on("/sessions/"+url.PathEscape(name)+"/scheduled-run"), nil)
	switch {
	case err != nil:
		return run, fmt.Errorf("begin run: %w", err)
	case status == http.StatusNotFound:
		return run, nil // the route is not there: it answers for a session that is gone too
	case status != http.StatusOK:
		code, message := agentError(body)
		return run, fmt.Errorf("begin run %d %s: %s", status, code, message)
	}
	if err := json.Unmarshal(body, &run); err != nil || run.At == "" {
		return reuseRun{}, errors.New("begin run: the answer could not be read")
	}
	return run, nil
}

func pausedAnswer(status int, body []byte) bool {
	code, _ := agentError(body)
	return status == http.StatusConflict && code == "project_paused"
}

func nameOf(s *agentsession.Session) string {
	if s == nil {
		return ""
	}
	return s.Name
}
