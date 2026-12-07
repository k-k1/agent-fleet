package main

import (
	"errors"
	"net/http"
	"strings"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
)

// Grafana, CloudWatch and the Agent Toolkit for AWS can each hold several connections (#5778).
// The one-connection card routes (PUT / DELETE /connections/<tool>) keep editing the first one;
// these address one connection by its id:
//
//	POST   /connections/<tool>/entries       add one; the answer carries its id
//	PUT    /connections/<tool>/entries/{id}  replace one, keeping its id
//	DELETE /connections/<tool>/entries/{id}  remove one, leaving the others running
//
// Every connection needs a label once a tool has two or more: the label is what tells the
// model `grafana-prod` from `grafana-stg`, and an unlabelled one among several could only be
// named after its opaque id.

// opsReqError is a refusal decided inside the store update, carried out to the handler.
type opsReqError struct {
	status    int
	code, msg string
}

func (e *opsReqError) Error() string { return e.msg }

func opsBadRequest(code, msg string) error {
	return &opsReqError{http.StatusBadRequest, code, msg}
}

// opsEntryKind is what the shared handlers need to know about one tool.
type opsEntryKind[T any] struct {
	tool   string
	list   func(*secrets.Data) []T
	put    func(*secrets.Data, T) (T, error)
	remove func(*secrets.Data, string) bool
	meta   func(*T) *secrets.OpsConnMeta
	status func(*secrets.Data) map[string]any
	// decode reads the request body into a connection without id. It writes the error response
	// itself and reports ok=false.
	decode func(w http.ResponseWriter, r *http.Request) (c T, ok bool)
	// complete fills in what an edit may leave out from the stored connection (prev, nil when
	// adding) and refuses what is still missing.
	complete func(c, prev *T) error
	// awsRef is the connection's AWS profile, nil for a tool that has none.
	awsRef func(*T) *secrets.AWSProfileRef
}

func (k opsEntryKind[T]) handleAdd(w http.ResponseWriter, r *http.Request) {
	k.write(w, r, "")
}

func (k opsEntryKind[T]) handlePut(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !secrets.ValidOpsConnID(id) && id != secrets.PrimaryOpsConnID {
		httpx.WriteErr(w, http.StatusNotFound, errCodeConnOpsNotFound, "no connection with that id")
		return
	}
	k.write(w, r, id)
}

// write adds a connection (id "") or replaces the one with id, then answers with the tool's
// status and the id of the connection written.
func (k opsEntryKind[T]) write(w http.ResponseWriter, r *http.Request, id string) {
	c, ok := k.decode(w, r)
	if !ok {
		return
	}
	var status map[string]any
	err := secrets.Update(func(s *secrets.Data) error {
		var prev *T
		if id != "" {
			all := k.list(s)
			for i := range all {
				if k.meta(&all[i]).ID == id {
					prev = &all[i]
					break
				}
			}
			if prev == nil {
				return secrets.ErrOpsConnNotFound
			}
		}
		if err := k.complete(&c, prev); err != nil {
			return err
		}
		k.meta(&c).ID = id
		stored, err := k.put(s, c)
		if err != nil {
			return err
		}
		all := k.list(s)
		if len(all) > 1 {
			for i := range all {
				if k.meta(&all[i]).Label == "" {
					return opsBadRequest(errCodeConnOpsLabelRequired, "every connection needs a label once there are two or more")
				}
			}
		}
		// The durable aws config is written under the store lock, so a refusal here leaves the
		// connection unstored rather than stored without the config its login needs. The
		// position decides the file name, and a write can only add at the end or replace in place.
		if ref := k.awsRef(&stored); ref != nil && ref.StartURL != "" {
			sid := k.meta(&stored).ID
			first := k.meta(&all[0]).ID == sid
			if err := mcpx.WriteOpsConnAWSConfig(k.tool, sid, first, *ref); err != nil {
				return &opsReqError{http.StatusInternalServerError, "config_failed", err.Error()}
			}
		}
		status = k.status(s)
		status["id"] = k.meta(&stored).ID
		return nil
	})
	if writeOpsErr(w, err) {
		return
	}
	httpx.WriteJSON(w, http.StatusOK, status)
}

func (k opsEntryKind[T]) handleDelete(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var status map[string]any
	err := secrets.Update(func(s *secrets.Data) error {
		if !k.remove(s, id) {
			return secrets.ErrOpsConnNotFound
		}
		status = k.status(s)
		return nil
	})
	if writeOpsErr(w, err) {
		return
	}
	httpx.WriteJSON(w, http.StatusOK, status)
}

// writeOpsErr answers err and reports whether there was one.
func writeOpsErr(w http.ResponseWriter, err error) bool {
	var re *opsReqError
	switch {
	case err == nil:
		return false
	case errors.As(err, &re):
		httpx.WriteErr(w, re.status, re.code, re.msg)
	case errors.Is(err, secrets.ErrOpsConnNotFound):
		httpx.WriteErr(w, http.StatusNotFound, errCodeConnOpsNotFound, err.Error())
	case errors.Is(err, secrets.ErrOpsLabelInvalid):
		httpx.WriteErr(w, http.StatusBadRequest, errCodeConnOpsLabelInvalid, err.Error())
	case errors.Is(err, secrets.ErrOpsLabelTaken):
		httpx.WriteErr(w, http.StatusConflict, errCodeConnOpsLabelTaken, err.Error())
	default:
		httpx.WriteErr(w, http.StatusInternalServerError, "store_failed", err.Error())
	}
	return true
}

var grafanaEntries = opsEntryKind[secrets.GrafanaCreds]{
	tool:   "grafana",
	list:   (*secrets.Data).GrafanaConns,
	put:    (*secrets.Data).PutGrafanaConn,
	remove: (*secrets.Data).RemoveGrafanaConn,
	meta:   func(c *secrets.GrafanaCreds) *secrets.OpsConnMeta { return &c.OpsConnMeta },
	status: grafanaStatus,
	decode: func(w http.ResponseWriter, r *http.Request) (secrets.GrafanaCreds, bool) {
		var req struct {
			grafanaConnReq
			Label string `json:"label"`
		}
		if !httpx.DecodeJSON(w, r, &req) {
			return secrets.GrafanaCreds{}, false
		}
		url := strings.TrimRight(strings.TrimSpace(req.URL), "/")
		if url != "" && !strings.HasPrefix(url, "http://") && !strings.HasPrefix(url, "https://") {
			httpx.WriteErr(w, http.StatusBadRequest, errCodeConnURLScheme, "URL must start with http(s)://")
			return secrets.GrafanaCreds{}, false
		}
		return secrets.GrafanaCreds{
			OpsConnMeta: secrets.OpsConnMeta{Label: req.Label},
			URL:         url,
			Token:       strings.TrimSpace(req.Token),
		}, true
	},
	// An edit may leave the URL and token out (a relabel) and keeps the stored ones. A new URL
	// takes a token with it: the stored token is never sent to an address it was not entered for.
	complete: func(c, prev *secrets.GrafanaCreds) error {
		if prev != nil {
			if c.URL == "" {
				c.URL = prev.URL
			}
			if c.Token == "" && c.URL == prev.URL {
				c.Token = prev.Token
			}
		}
		if c.URL == "" || c.Token == "" {
			return opsBadRequest(errCodeConnGrafanaFields, "enter the Grafana URL and service account token")
		}
		return nil
	},
	awsRef: func(*secrets.GrafanaCreds) *secrets.AWSProfileRef { return nil },
}

var cloudwatchEntries = opsEntryKind[secrets.CloudWatchConn]{
	tool:   "cloudwatch",
	list:   (*secrets.Data).CloudWatchConns,
	put:    (*secrets.Data).PutCloudWatchConn,
	remove: (*secrets.Data).RemoveCloudWatchConn,
	meta:   func(c *secrets.CloudWatchConn) *secrets.OpsConnMeta { return &c.OpsConnMeta },
	status: cloudwatchStatus,
	decode: func(w http.ResponseWriter, r *http.Request) (secrets.CloudWatchConn, bool) {
		var req struct {
			awsProfileConnReq
			Label string `json:"label"`
		}
		if !httpx.DecodeJSON(w, r, &req) {
			return secrets.CloudWatchConn{}, false
		}
		ref, ok := req.awsProfileRef(w)
		return secrets.CloudWatchConn{OpsConnMeta: secrets.OpsConnMeta{Label: req.Label}, AWSProfileRef: ref}, ok
	},
	complete: func(c, prev *secrets.CloudWatchConn) error { return nil },
	awsRef:   func(c *secrets.CloudWatchConn) *secrets.AWSProfileRef { return &c.AWSProfileRef },
}

var awsEntries = opsEntryKind[secrets.AWSConn]{
	tool:   "aws",
	list:   (*secrets.Data).AWSConns,
	put:    (*secrets.Data).PutAWSConn,
	remove: (*secrets.Data).RemoveAWSConn,
	meta:   func(c *secrets.AWSConn) *secrets.OpsConnMeta { return &c.OpsConnMeta },
	status: awsMCPStatus,
	decode: func(w http.ResponseWriter, r *http.Request) (secrets.AWSConn, bool) {
		var req struct {
			awsMCPConnReq
			Label string `json:"label"`
		}
		if !httpx.DecodeJSON(w, r, &req) {
			return secrets.AWSConn{}, false
		}
		ref, ok := req.awsProfileRef(w)
		return secrets.AWSConn{
			OpsConnMeta:   secrets.OpsConnMeta{Label: req.Label},
			AWSProfileRef: ref,
			Endpoint:      awsMCPEndpoint(req.Endpoint),
			Write:         req.Write,
		}, ok
	},
	complete: func(c, prev *secrets.AWSConn) error { return nil },
	awsRef:   func(c *secrets.AWSConn) *secrets.AWSProfileRef { return &c.AWSProfileRef },
}
