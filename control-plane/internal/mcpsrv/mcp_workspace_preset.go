package mcpsrv

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

const googleWorkspaceIssuer = "https://accounts.google.com"

// googleWorkspaceGroupLabel names the sign-in the preset's definitions share; the Console shows it
// as the group card's heading. Display only.
const googleWorkspaceGroupLabel = "Google Workspace"

// codeNoPublicBaseURL is the code the sign-in start answers with when PUBLIC_BASE_URL is unset
// (control-plane/oauth_mcp_client.go); the Console already translates it.
const codeNoPublicBaseURL = "no_public_base_url"

type workspaceMCPService struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Label   string `json:"label"`
	Host    string `json:"host"`
	URL     string `json:"url"`
	Preview bool   `json:"preview,omitempty"`
	// API is the product API to enable in the Cloud project besides the MCP service named by Host
	// (Google's setup guide lists both). Empty where the guide names none.
	API      string   `json:"api,omitempty"`
	ReadOnly []string `json:"read_only"`
	Standard []string `json:"standard"`
}

// People and Classroom only serve v1. The other preset URLs use Google's toolset for hosts
// without form elicitation. Keep the scope union within the Agent's sign-in limit.
var workspaceMCPServices = []workspaceMCPService{
	workspaceService("gmail", "Gmail", "gmailmcp.googleapis.com", "v1self", false, "gmail.readonly", "gmail.compose"),
	workspaceService("drive", "Google Drive", "drivemcp.googleapis.com", "v1self", false, "drive.readonly", "drive.file"),
	workspaceService("docs", "Google Docs", "docsmcp.googleapis.com", "v1self", false, "documents.readonly drive.readonly", "documents drive.file"),
	workspaceService("sheets", "Google Sheets", "sheetsmcp.googleapis.com", "v1self", false, "spreadsheets.readonly drive.readonly", "spreadsheets drive.file"),
	workspaceService("slides", "Google Slides", "slidesmcp.googleapis.com", "v1self", false, "presentations.readonly drive.readonly", "presentations drive.file"),
	workspaceService("calendar", "Google Calendar", "calendarmcp.googleapis.com", "v1self", false, "calendar.events.readonly calendar.readonly", "calendar.events"),
	workspaceService("chat", "Google Chat", "chatmcp.googleapis.com", "v1self", false, "chat.messages.readonly chat.spaces.readonly chat.memberships.readonly", "chat.messages.create"),
	workspaceService("tasks", "Google Tasks", "tasksmcp.googleapis.com", "v1self", false, "tasks.readonly", ""),
	workspaceService("people", "People API", "people.googleapis.com", "v1", true, "contacts.readonly", ""),
	workspaceService("classroom", "Google Classroom", "classroommcp.googleapis.com", "v1", true, "classroom.courses.readonly", ""),
	workspaceService("search", "Universal Search", "workspacemcp.googleapis.com", "v1self", true,
		"gmail.readonly drive.readonly calendar.readonly chat.messages.readonly chat.spaces.readonly chat.memberships.readonly", ""),
}

// workspaceProductAPI are the product APIs Google's setup guide has a project enable next to the MCP
// services (checked 2026-11-29): the guide names none for Tasks; People is its own API (the host);
// Classroom's own guide enables the Classroom API and the Classroom MCP service separately, and
// Universal Search has only its MCP service. In a live run Slides failed inside the tool result
// until slides.googleapis.com was on, while Docs, Sheets, Chat and Tasks worked with the MCP service
// alone; the others are listed because the guide lists them.
var workspaceProductAPI = map[string]string{
	"gmail": "gmail.googleapis.com", "drive": "drive.googleapis.com", "docs": "docs.googleapis.com",
	"sheets": "sheets.googleapis.com", "slides": "slides.googleapis.com", "calendar": "calendar-json.googleapis.com",
	"chat": "chat.googleapis.com", "classroom": "classroom.googleapis.com",
}

func workspaceService(id, label, host, version string, preview bool, read, write string) workspaceMCPService {
	scopes := strings.Fields(strings.TrimSpace(read + " " + write))
	for i := range scopes {
		scopes[i] = "https://www.googleapis.com/auth/" + scopes[i]
	}
	return workspaceMCPService{
		ID: id, Name: "google-" + id, Label: label, Host: host, URL: "https://" + host + "/mcp/" + version, Preview: preview,
		API:      workspaceProductAPI[id],
		ReadOnly: scopes[:len(strings.Fields(read))], Standard: scopes,
	}
}

type workspaceMCPPreset struct {
	RedirectURI string                `json:"redirect_uri,omitempty"`
	Services    []workspaceMCPService `json:"services"`
}

func workspacePreset(publicBase string) workspaceMCPPreset {
	p := workspaceMCPPreset{Services: workspaceMCPServices}
	// Trim before the emptiness test: "/" is as unset as "" for sign-in, and the create handler
	// refuses it, so the list must not advertise a relative redirect URI.
	if base := strings.TrimRight(publicBase, "/"); base != "" {
		p.RedirectURI = base + "/oauth2/mcp/callback"
	}
	return p
}

type workspaceMCPRequest struct {
	TenantSlug   string   `json:"tenant_slug"`
	ClientID     string   `json:"client_id"`
	ClientSecret string   `json:"client_secret"`
	Services     []string `json:"services"`
	Bundle       string   `json:"bundle"`
}

func (b workspaceMCPRequest) definitions() ([]mcpServerBody, *APIError) {
	client := &mcpOAuthClientBody{
		Issuer: googleWorkspaceIssuer, ClientID: strings.TrimSpace(b.ClientID), ClientSecret: strings.TrimSpace(b.ClientSecret),
	}
	if client.ClientSecret == "" || client.ClientSecret == MaskedValue || !validOAuthClient(*client) {
		return nil, &APIError{http.StatusBadRequest, codeMCPOAuthClient, "a Google Workspace client needs a client id and secret"}
	}
	badSelection := &APIError{http.StatusBadRequest, "mcp_workspace_selection_invalid", "choose supported services and a scope bundle"}
	if len(b.Services) == 0 || (b.Bundle != "read_only" && b.Bundle != "standard") {
		return nil, badSelection
	}

	requested := make(map[string]bool, len(b.Services))
	for _, id := range b.Services {
		requested[id] = true
	}
	var defs []mcpServerBody
	var scopes []string
	seenScope := map[string]bool{}
	for _, service := range workspaceMCPServices {
		if !requested[service.ID] {
			continue
		}
		selectedScopes := service.ReadOnly
		if b.Bundle == "standard" {
			selectedScopes = service.Standard
		}
		for _, scope := range selectedScopes {
			if !seenScope[scope] {
				scopes = append(scopes, scope)
				seenScope[scope] = true
			}
		}
		defs = append(defs, mcpServerBody{
			Name: service.Name, Label: service.Label, URL: service.URL, Transport: "http",
			Targets: mcpTargets{Assistant: true, Session: true}, Enabled: true,
			Auth: mcpAuthOAuth, OAuthClient: client, Scopes: selectedScopes, GroupLabel: googleWorkspaceGroupLabel,
		})
	}
	if len(defs) != len(b.Services) {
		return nil, badSelection
	}
	if !validDefScopes(scopes) {
		return nil, &APIError{http.StatusBadRequest, codeMCPOAuthScopes, "the selected services exceed the shared sign-in scope limit"}
	}
	return defs, nil
}

// AdminCreateWorkspacePreset writes ordinary tenant definitions with one confidential client.
func (a ServerAPI) AdminCreateWorkspacePreset(w http.ResponseWriter, r *http.Request) {
	var b workspaceMCPRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<14)).Decode(&b); err != nil {
		writeAPIErr(w, &APIError{http.StatusBadRequest, "bad_body", "invalid JSON"})
		return
	}
	ident, tenant, ok := a.cp.TenantAdminFor(w, r, a.mcpTenantSlug(r, b.TenantSlug))
	if !ok {
		return
	}
	defs, aerr := b.definitions()
	if aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	ctx := r.Context()
	// Sign-in builds its redirect URI from the same PUBLIC_BASE_URL (oauth_mcp_client.go), so
	// without it every member's sign-in fails with this code. Refuse before anything is written.
	publicBase := a.cp.ServerIdentity(ctx).PublicBaseURL
	if strings.TrimRight(publicBase, "/") == "" {
		writeAPIErr(w, &APIError{http.StatusBadRequest, codeNoPublicBaseURL,
			"the deployment's public address (PUBLIC_BASE_URL) is not set, so members could not sign in to these services"})
		return
	}
	var client store.MCPServerRow
	if aerr := a.resolveOAuthClient(ctx, tenant.ID, defs[0], nil, &client); aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	existing, err := a.store.ListMCPServers(ctx, tenant.ID)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	// Applying the preset again over definitions an earlier run wrote (same name, same address,
	// OAuth) only fills in the group name they lack. Any other overlap stays the name conflict it
	// always was, so a partly different selection is never half applied.
	byName := make(map[string]store.MCPServerRow, len(existing))
	for _, row := range existing {
		byName[strings.ToLower(row.Name)] = row
	}
	var unnamed []store.MCPServerRow
	again := true
	for _, def := range defs {
		old, ok := byName[strings.ToLower(def.Name)]
		again = again && ok && old.Auth == mcpAuthOAuth && old.URL == def.URL
		if again && old.GroupLabel == "" {
			old.GroupLabel = def.GroupLabel
			unnamed = append(unnamed, old)
		}
	}
	if !again {
		unnamed = nil
	}
	now := store.NowTS()
	rows := make([]store.MCPServerRow, 0, len(defs))
	for _, def := range defs {
		if aerr := refuseOwnMCP(def.URL, publicBase); aerr != nil {
			writeAPIErr(w, aerr)
			return
		}
		if again {
			continue
		}
		row := client
		row.ID, row.TenantID = store.NewID(), tenant.ID
		row.Name, row.Label, row.URL, row.Transport = def.Name, def.Label, def.URL, def.Transport
		row.Targets, row.Enabled, row.Auth, row.OAuthScopes = joinTargets(def.Targets), def.Enabled, def.Auth, joinScopes(def.Scopes)
		row.GroupLabel = def.GroupLabel
		row.CreatedBy, row.CreatedAt, row.UpdatedAt = ident.Email, now, now
		rows = append(rows, row)
	}
	if !again {
		name, err := a.store.CreateMCPServers(ctx, tenant.ID, rows)
		if err != nil {
			writeAPIErr(w, mcpServerWriteError(err))
			return
		}
		if name != "" {
			writeAPIErr(w, mcpNameConflict(name))
			return
		}
	}
	for _, row := range unnamed {
		row.UpdatedAt = now
		if err := a.store.UpdateMCPServer(ctx, row); err != nil {
			writeAPIErr(w, mcpServerWriteError(err))
			return
		}
	}
	for _, row := range append(rows, unnamed...) {
		a.recordMCPUpsert(ctx, ident, row, nil)
	}
	writeJSON(w, http.StatusCreated, map[string]any{"created": len(rows)})
}
