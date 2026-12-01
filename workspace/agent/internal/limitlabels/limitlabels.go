// Package limitlabels answers GET /usage/account-labels: the masked name of each provider account
// the Agent has recognised, by kind and login epoch (ADR 0148 decision 4).
//
// The CP never learns an account's identity (the epoch is an HMAC under a key that stays in this
// home), so the history chart cannot tell two of a member's accounts apart on its own. This map
// is how: the Agent writes a masked e-mail such as k1***@example.com where it recognises an
// account (limitepoch), and the CP's owner-only route relays it. An account whose kind gives no
// e-mail has no entry, and the chart then names it by its epoch's order alone.
package limitlabels

import (
	"net/http"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/limitepoch"
)

// Response is the route's body: kind -> epoch -> masked label.
type Response struct {
	Labels map[string]map[string]string `json:"labels"`
}

// Handle serves GET /usage/account-labels. Not registered in routes.go yet: it is registered in
// the part that adds the CP's owner-only relay, behind memberorigin.Require, because it names
// accounts and only the CP's member-origin mark may ask for it.
func Handle(w http.ResponseWriter, _ *http.Request) {
	httpx.WriteJSON(w, http.StatusOK, Response{Labels: limitepoch.Labels()})
}
