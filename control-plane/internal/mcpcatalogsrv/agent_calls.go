package mcpcatalogsrv

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/runtime"
)

// AgentWorkspace is the workspace one of the catalog's Agent calls goes to, with what only the
// Control Plane can answer about the member it is made for.
type AgentWorkspace struct {
	RT runtime.Runtime
	ID string
	// Owner is the membership the workspace belongs to, Membership the caller's. The calls refuse
	// a workspace that is not the caller's own.
	Owner, Membership string
	// Recheck says whether the caller may still act: the membership stands and meets its tenant's
	// rules now.
	Recheck func(ctx context.Context) *APIError
	Signer  MemberSigner
}

// MemberSigner marks a request as the member's own (ADR 0113): the header and its value, which is
// "" when signing is off. The list of signed routes finds the signing handlers by the method's name.
type MemberSigner interface {
	SignMember(method, path string, body []byte) (header, mark string, aerr *APIError)
}

// AddAnswerMax is the most of the Agent's catalog add answer the CP reads: the Agent
// keeps its answer within the same bound (mcpx.CatalogAddMaxAnswer; TestCatalogAnswerBoundMatchesTheCP
// in workspace/agent holds the two equal).
const AddAnswerMax = 512 << 10

// addBudget bounds the Agent's catalog add: its connection test, the OAuth metadata lookup and the
// store. Within the Agent client's own timeout.
const addBudget = 90 * time.Second

// CallAgent is AddToWorkspace (probe false) or ProbeInWorkspace (probe true) for the workspace ws.
// client has to be the Control Plane's Agent client. ctx ends with the request, kept only with the
// membership's removal (or the call's return).
func CallAgent(w http.ResponseWriter, ctx, kept context.Context, client *http.Client, ws AgentWorkspace, probe bool,
	judge func(context.Context) ([]byte, bool), answered func(context.Context, AgentAnswer)) bool {
	// Read after the call was filed under the membership (kept), so a removal committed before it is
	// seen here and one committed after it cancels kept.
	if aerr := ws.Recheck(ctx); aerr != nil {
		writeAPIErr(w, aerr)
		return false
	}
	if ws.Owner == "" || ws.Owner != ws.Membership {
		writeAPIErr(w, &APIError{Status: http.StatusForbidden, Code: "forbidden", Message: "only the workspace's own member can add a server to it"})
		return false
	}
	if ws.RT.State(ctx) != "running" {
		writeAPIErr(w, &APIError{Status: http.StatusConflict, Code: "workspace_not_running",
			Message: "start the workspace to add the server: its connection test runs there"})
		return false
	}
	body, ok := judge(ctx)
	if !ok {
		return false
	}
	agentPath := "/mcp-servers/catalog"
	if probe {
		agentPath = "/mcp-servers/catalog/probe"
	}
	header, mark, aerr := ws.Signer.SignMember(http.MethodPost, agentPath, body)
	if aerr != nil {
		writeAPIErr(w, aerr)
		return false
	}
	actx, cancel := context.WithTimeout(kept, addBudget)
	defer cancel()
	req, err := http.NewRequestWithContext(actx, http.MethodPost, ws.RT.Endpoint()+agentPath, bytes.NewReader(body))
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return false
	}
	req.Header.Set("Content-Type", "application/json")
	if mark != "" {
		req.Header.Set(header, mark)
	}
	if tok := ws.RT.Token(); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	hr, err := client.Do(req)
	if err != nil {
		// The error names the workspace's internal address: it goes to the log, not the member.
		log.Printf("mcp catalog: add in workspace %s: %v", ws.ID, err)
		writeAPIErr(w, &APIError{Status: http.StatusBadGateway, Code: "agent_unreachable", Message: "the workspace could not be reached"})
		return false
	}
	defer hr.Body.Close()
	b, err := io.ReadAll(io.LimitReader(hr.Body, AddAnswerMax+1))
	complete := err == nil && len(b) <= AddAnswerMax
	if len(b) > AddAnswerMax {
		b = b[:AddAnswerMax]
	}
	answered(kept, AgentAnswer{Status: hr.StatusCode, Body: b, Complete: complete})
	return true
}

// refsBudget bounds the Agent's list read for the catalog status, RefsAnswerMax its size: the whole
// list, every definition with its masked fields, read to find the references.
const (
	refsBudget    = 15 * time.Second
	RefsAnswerMax = 4 << 20
)

// agentList is the part of the Agent's GET /mcp-servers answer the status reads.
type agentList struct {
	Servers []struct {
		ID         string `json:"id"`
		Origin     string `json:"origin"`
		CatalogRef *struct {
			Registry    string `json:"registry"`
			Name        string `json:"name"`
			Version     string `json:"version"`
			RemoteIndex int    `json:"remoteIndex"`
			URL         string `json:"url"`
			Issuer      string `json:"issuer"`
			NoOAuth     bool   `json:"noOAuth"`
			Lost        bool   `json:"lost"`
		} `json:"catalogRef"`
	} `json:"servers"`
}

// ReadAgentRefs is CatalogRefs for the workspace ws: the member's own user definitions with a
// catalog reference the Agent still holds whole (a lost one is neither signed in to nor checked).
// client is as for CallAgent.
func ReadAgentRefs(w http.ResponseWriter, ctx context.Context, client *http.Client, ws AgentWorkspace) ([]CatalogRef, bool) {
	if ws.Owner == "" || ws.Owner != ws.Membership {
		writeAPIErr(w, &APIError{Status: http.StatusForbidden, Code: "forbidden", Message: "only the workspace's own member can read its definitions"})
		return nil, false
	}
	if ws.RT.State(ctx) != "running" {
		writeAPIErr(w, &APIError{Status: http.StatusConflict, Code: "workspace_not_running",
			Message: "start the workspace to see its definitions' catalog status: they are kept there"})
		return nil, false
	}
	actx, cancel := context.WithTimeout(ctx, refsBudget)
	defer cancel()
	req, err := http.NewRequestWithContext(actx, http.MethodGet, ws.RT.Endpoint()+"/mcp-servers", nil)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return nil, false
	}
	if tok := ws.RT.Token(); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	hr, err := client.Do(req)
	if err != nil {
		// The error names the workspace's internal address: it goes to the log, not the member.
		log.Printf("mcp catalog: list in workspace %s: %v", ws.ID, err)
		writeAPIErr(w, &APIError{Status: http.StatusBadGateway, Code: "agent_unreachable", Message: "the workspace could not be reached"})
		return nil, false
	}
	defer hr.Body.Close()
	b, err := io.ReadAll(io.LimitReader(hr.Body, RefsAnswerMax+1))
	var list agentList
	if err != nil || hr.StatusCode != http.StatusOK || len(b) > RefsAnswerMax || json.Unmarshal(b, &list) != nil {
		log.Printf("mcp catalog: list in workspace %s: status %d, %d bytes", ws.ID, hr.StatusCode, len(b))
		writeAPIErr(w, &APIError{Status: http.StatusBadGateway, Code: "agent_unreachable", Message: "the workspace's answer could not be read"})
		return nil, false
	}
	out := []CatalogRef{}
	for _, s := range list.Servers {
		ref := s.CatalogRef
		if s.Origin != "user" || ref == nil || ref.Lost || ref.Name == "" || ref.Version == "" {
			continue
		}
		out = append(out, CatalogRef{ID: s.ID, Registry: ref.Registry, Name: ref.Name, Version: ref.Version,
			RemoteIndex: ref.RemoteIndex, URL: ref.URL, Issuer: ref.Issuer, NoOAuth: ref.NoOAuth})
	}
	return out, true
}
