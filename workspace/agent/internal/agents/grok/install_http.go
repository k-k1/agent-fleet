package grok

import (
	"net/http"
	"sync"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
)

// HandleInstall serves the settings card's install and progress requests.
var HandleInstall = newInstallHandler(installed, Install)

type installStatus struct {
	State     string `json:"state"`
	Error     string `json:"error,omitempty"`
	Installed *bool  `json:"installed,omitempty"`
}

// The download outlives a request or settings tab so the next GET can resume polling it.
func newInstallHandler(installed func() bool, install func() error) http.HandlerFunc {
	var mu sync.Mutex
	state, failure := "idle", ""
	return func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		if r.Method != http.MethodPost {
			body := installStatus{State: state, Error: failure}
			if state != "installing" {
				present := installed()
				body.Installed = &present
			}
			mu.Unlock()
			httpx.WriteJSON(w, http.StatusOK, body)
			return
		}
		if state == "installing" {
			mu.Unlock()
			httpx.WriteJSON(w, http.StatusOK, installStatus{State: "installing"})
			return
		}
		if installed() {
			mu.Unlock()
			httpx.WriteJSON(w, http.StatusOK, installStatus{State: "done"})
			return
		}
		state, failure = "installing", ""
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
		httpx.WriteJSON(w, http.StatusOK, installStatus{State: "installing"})
	}
}
