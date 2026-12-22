package grok

import (
	"net/http"
	"sync"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
)

// HandleInstall serves the settings card's install, update and progress requests.
var HandleInstall = newInstallHandler(check, Install)

// installStatus carries no version facts while a first install runs. While an
// update runs it repeats the ones read before the download started, so a
// remounted card still calls it an update.
type installStatus struct {
	State           string `json:"state"`
	Error           string `json:"error,omitempty"`
	Installed       *bool  `json:"installed,omitempty"`
	Version         string `json:"version,omitempty"`
	Pin             string `json:"pin,omitempty"`
	UpdateAvailable bool   `json:"updateAvailable,omitempty"`
}

func (c cliState) status(state, failure string) installStatus {
	return installStatus{
		State: state, Error: failure, Installed: &c.installed,
		Version: c.version, Pin: c.pin, UpdateAvailable: c.updateAvailable,
	}
}

// The download outlives a request or settings tab so the next GET can resume polling it.
func newInstallHandler(check func() cliState, install func() error) http.HandlerFunc {
	var mu sync.Mutex
	state, failure := "idle", ""
	running := installStatus{State: "installing"}
	return func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		if state == "installing" {
			body := running
			mu.Unlock()
			httpx.WriteJSON(w, http.StatusOK, body)
			return
		}
		body := installStatus{State: state, Error: failure}
		mu.Unlock()
		// check runs the CLI, so it stays outside the lock that progress polls take.
		found := check()
		if r.Method != http.MethodPost {
			httpx.WriteJSON(w, http.StatusOK, found.status(body.State, body.Error))
			return
		}
		if found.installed && !found.updateAvailable {
			httpx.WriteJSON(w, http.StatusOK, installStatus{State: "done"})
			return
		}
		mu.Lock()
		if state == "installing" {
			body = running
			mu.Unlock()
			httpx.WriteJSON(w, http.StatusOK, body)
			return
		}
		state, failure = "installing", ""
		running = installStatus{State: "installing"}
		if found.installed {
			running = found.status("installing", "")
		}
		body = running
		mu.Unlock()
		go func() {
			err := install()
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				state, failure = "error", err.Error()
				return
			}
			state = "done"
		}()
		httpx.WriteJSON(w, http.StatusOK, body)
	}
}
