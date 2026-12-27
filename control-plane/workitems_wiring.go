package main

// workitems_wiring.go — the seam onto the work item inbox (internal/workitemsrv). No product logic
// belongs here.

import (
	"net/http"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/workitemsrv"
)

// workItemsAPI is the inbox behind this CP's checks of who is asking.
type workItemsAPI struct {
	memberAuth
	workitemsrv.API
}

func newWorkItemsAPI(m *manager) workItemsAPI {
	return workItemsAPI{memberAuth{m}, workitemsrv.New(m.store, m.store, agentHTTPClient, workItemsCP{m})}
}

// onWorkspace is withResolved for the inbox's handlers.
func (a workItemsAPI) onWorkspace(h func(http.ResponseWriter, *http.Request, *workitemsrv.Resolved)) http.HandlerFunc {
	return a.withResolved(func(w http.ResponseWriter, r *http.Request, res *resolved) {
		h(w, r, workItemsResolved(res))
	})
}

func workItemsResolved(res *resolved) *workitemsrv.Resolved {
	return &workitemsrv.Resolved{RT: res.rt, WS: res.ws, Ident: res.ident, MV: res.mv}
}

type workItemsCP struct{ m *manager }

func (c workItemsCP) MemberRequestCheck(r *http.Request) *workitemsrv.APIError {
	return workItemsErr(memberOriginRequestCheck(r))
}

func (c workItemsCP) SignMember(res *workitemsrv.Resolved, method, path string, body []byte) (string, string, *workitemsrv.APIError) {
	mark, aerr := c.m.memberOriginSign(&resolved{rt: res.RT, ws: res.WS, ident: res.Ident, mv: res.MV}, method, path, "", body, time.Now())
	return memberOriginHeader, mark, workItemsErr(aerr)
}

func workItemsErr(e *apiError) *workitemsrv.APIError {
	if e == nil {
		return nil
	}
	return &workitemsrv.APIError{Status: e.status, Code: e.code, Message: e.message}
}
