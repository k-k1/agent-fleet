package main

import (
	"errors"
	"log"
	"net/http"
	"net/url"
	"strings"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
)

// Grafana, CloudWatch, the Agent Toolkit for AWS and Zabbix can each hold several connections
// (#5778, #6132).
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
	// awsConns lists the tool's AWS-profile connections for SyncOpsAWSConfigs, nil for a tool
	// that has none.
	awsConns func(*secrets.Data) []mcpx.OpsAWSConn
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
	synced := false // the sync ran, so the files may have changed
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
		synced = true
		if err := syncOpsAWS(k.tool, k.awsConns, s, k.meta(&stored).ID); err != nil {
			return err
		}
		status = k.status(s)
		status["id"] = k.meta(&stored).ID
		return nil
	})
	if err != nil && synced {
		resyncOpsAWS(k.tool, k.awsConns)
	}
	if writeOpsErr(w, err) {
		return
	}
	httpx.WriteJSON(w, http.StatusOK, status)
}

func (k opsEntryKind[T]) handleDelete(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var status map[string]any
	synced := false
	err := secrets.Update(func(s *secrets.Data) error {
		if !k.remove(s, id) {
			return secrets.ErrOpsConnNotFound
		}
		// Removing the first connection moves the next one into the file name the first rides.
		synced = true
		_ = syncOpsAWS(k.tool, k.awsConns, s, "")
		status = k.status(s)
		return nil
	})
	if err != nil && synced {
		resyncOpsAWS(k.tool, k.awsConns)
	}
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
		// An empty URL is left out (an edit keeps the stored one); anything else has to be an
		// http(s) URL with a host.
		raw := strings.TrimSpace(req.URL)
		u := strings.TrimRight(raw, "/")
		if raw != "" {
			p, err := url.Parse(u)
			if err != nil || (p.Scheme != "http" && p.Scheme != "https") || p.Hostname() == "" {
				httpx.WriteErr(w, http.StatusBadRequest, errCodeConnURLScheme, "URL must start with http(s):// and name a host")
				return secrets.GrafanaCreds{}, false
			}
		}
		return secrets.GrafanaCreds{
			OpsConnMeta: secrets.OpsConnMeta{Label: req.Label},
			URL:         u,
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
		c := secrets.CloudWatchConn{OpsConnMeta: secrets.OpsConnMeta{Label: req.Label}}
		if strings.TrimSpace(req.Profile) == "" {
			return c, true // a relabel, or a refusal in complete
		}
		ref, ok := req.awsProfileRef(w)
		c.AWSProfileRef = ref
		return c, ok
	},
	// An edit that names no profile is a relabel and keeps the stored profile: the Console never
	// sees a connection's SSO meta, so it could not send it back.
	complete: func(c, prev *secrets.CloudWatchConn) error {
		if c.Profile != "" {
			return nil
		}
		if prev == nil {
			return opsBadRequest(errCodeConnAWSProfileRequired, "specify an AWS profile")
		}
		c.AWSProfileRef = prev.AWSProfileRef
		return nil
	},
	awsConns: cloudwatchAWSConns,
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
		c := secrets.AWSConn{OpsConnMeta: secrets.OpsConnMeta{Label: req.Label}}
		if strings.TrimSpace(req.Profile) == "" {
			return c, true // a relabel, or a refusal in complete
		}
		ref, ok := req.awsProfileRef(w)
		c.AWSProfileRef = ref
		c.Endpoint = awsMCPEndpoint(req.Endpoint)
		c.Write = req.Write
		return c, ok
	},
	// An edit that names no profile is a relabel, as for CloudWatch: it keeps the stored profile,
	// endpoint and write setting, so renaming a connection never turns its write tools off.
	complete: func(c, prev *secrets.AWSConn) error {
		if c.Profile != "" {
			return nil
		}
		if prev == nil {
			return opsBadRequest(errCodeConnAWSProfileRequired, "specify an AWS profile")
		}
		c.AWSProfileRef, c.Endpoint, c.Write = prev.AWSProfileRef, prev.Endpoint, prev.Write
		return nil
	},
	awsConns: awsAWSConns,
}

var zabbixEntries = opsEntryKind[secrets.ZabbixConn]{
	tool:   "zabbix",
	list:   (*secrets.Data).ZabbixConns,
	put:    (*secrets.Data).PutZabbixConn,
	remove: (*secrets.Data).RemoveZabbixConn,
	meta:   func(c *secrets.ZabbixConn) *secrets.OpsConnMeta { return &c.OpsConnMeta },
	status: zabbixStatus,
	decode: func(w http.ResponseWriter, r *http.Request) (secrets.ZabbixConn, bool) {
		var req struct {
			zabbixConnReq
			Label string `json:"label"`
		}
		if !httpx.DecodeJSON(w, r, &req) {
			return secrets.ZabbixConn{}, false
		}
		c, ok := zabbixConnOf(w, req.zabbixConnReq)
		c.Label = req.Label
		return c, ok
	},
	// An edit may leave everything but the label out (a relabel) and keeps the stored fields.
	// The password goes only with the URL and user it was entered for: a new URL or user without
	// a password is refused rather than sent the stored one.
	complete: func(c, prev *secrets.ZabbixConn) error {
		if prev != nil {
			if c.URL == "" {
				c.URL = prev.URL
			}
			if c.User == "" {
				c.User = prev.User
			}
			if c.Password == "" && c.URL == prev.URL && c.User == prev.User {
				c.Password = prev.Password
			}
		}
		if c.URL == "" || c.User == "" || c.Password == "" {
			return opsBadRequest(errCodeConnZabbixFields, "enter the Zabbix URL, user and password")
		}
		return nil
	},
}

func cloudwatchAWSConns(s *secrets.Data) []mcpx.OpsAWSConn {
	var out []mcpx.OpsAWSConn
	for _, c := range s.CloudWatchConns() {
		out = append(out, mcpx.OpsAWSConn{ID: c.ID, Ref: c.AWSProfileRef})
	}
	return out
}

func awsAWSConns(s *secrets.Data) []mcpx.OpsAWSConn {
	var out []mcpx.OpsAWSConn
	for _, c := range s.AWSConns() {
		out = append(out, mcpx.OpsAWSConn{ID: c.ID, Ref: c.AWSProfileRef})
	}
	return out
}

// syncOpsAWS brings a tool's login files in line with s inside the store update, so two writers
// cannot leave the files of one and the store of the other. A login file that cannot be written
// refuses the change only when it is the one of saveID, the SSO-linked connection being saved
// ("" for none): a disconnect, a save without SSO and another connection's file are only
// logged, as is a stale file that cannot be removed; the next sync tries again.
func syncOpsAWS(tool string, conns func(*secrets.Data) []mcpx.OpsAWSConn, s *secrets.Data, saveID string) error {
	if conns == nil {
		return nil
	}
	werrs, cerr := mcpx.SyncOpsAWSConfigs(tool, conns(s))
	if cerr != nil {
		log.Printf("connections: %s: aws config files: %v", tool, cerr)
	}
	for id, err := range werrs {
		if id == saveID {
			return &opsReqError{http.StatusInternalServerError, "config_failed", err.Error()}
		}
		log.Printf("connections: %s: write aws config of %s: %v", tool, id, err)
	}
	return nil
}

// resyncOpsAWS puts the login files back in line with the store after an update that failed
// once its sync had run: the store may have refused to save after the files changed. Best
// effort.
func resyncOpsAWS(tool string, conns func(*secrets.Data) []mcpx.OpsAWSConn) {
	if conns == nil {
		return
	}
	_ = secrets.Update(func(s *secrets.Data) error {
		_ = syncOpsAWS(tool, conns, s, "")
		return errSkipSave
	})
}

// syncOpsAWSAtStart rewrites the login files from the store when the Agent starts: a stop
// between a sync and the save it belonged to leaves files the store does not hold, and a clean
// home leaves none.
func syncOpsAWSAtStart() {
	resyncOpsAWS("cloudwatch", cloudwatchAWSConns)
	resyncOpsAWS("aws", awsAWSConns)
}

// errSkipSave ends a secrets.Update that only needed the lock and the stored state.
var errSkipSave = errors.New("nothing to save")
