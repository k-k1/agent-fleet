package mcpsrv

import (
	"context"
	"encoding/json"
	"net/url"
	"regexp"
	"strings"
)

// Keep in step with openSessionByName in console/src/lib/sessionDeepLink.ts.
var consoleSessionName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,40}$`)

// A name is unique only within a Workspace. The Console uses the tenant hint
// to avoid opening the same name in another tenant after sign-in.
func (a API) withSessionLinks(ctx context.Context, tenant, tool string, args map[string]any, text string) string {
	var target string
	switch tool {
	case "list_my_sessions", "create_session":
		// The Agent assigns the names.
	case "get_session_status", "get_session_output", "send_to_session", "stop_session", "stop_session_after_turn", "resume_session", "restore_session":
		// Some replies are just {"ok":true}.
		target = argStr(args, "name")
	default:
		return text
	}
	base := httpsOrigin(a.identity(ctx).PublicBaseURL)
	if base == "" || tenant == "" {
		return text
	}

	// AgentText can return a clipped response. Never lose a successful
	// result to link formatting or round a large cursor through float64.
	var reply map[string]any
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	if dec.Decode(&reply) != nil || strings.TrimSpace(text[dec.InputOffset():]) != "" {
		return text
	}
	changed := false
	link := func(row map[string]any, name string) {
		if row == nil || !consoleSessionName.MatchString(name) {
			return
		}
		row["consoleUrl"] = base + "/?session=" + url.QueryEscape(name) + "&tenant=" + url.QueryEscape(tenant)
		changed = true
	}
	switch tool {
	case "list_my_sessions":
		rows, _ := reply["sessions"].([]any)
		for _, item := range rows {
			row, _ := item.(map[string]any)
			name, _ := row["name"].(string)
			link(row, name)
		}
	case "create_session":
		name, _ := reply["name"].(string)
		link(reply, name)
	default:
		link(reply, target)
	}
	if !changed {
		return text
	}

	// The client sees the JSON as text. Keep the URL's ampersand literal.
	var out strings.Builder
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	if enc.Encode(reply) != nil {
		return text
	}
	return strings.TrimSuffix(out.String(), "\n")
}
