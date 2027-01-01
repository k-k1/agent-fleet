package assistsrc

import (
	"encoding/json"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpreg"
)

// serverHash is what a source is bound to of the server's definition: everything that decides
// what runs or where a request goes, and as whom. Labels, limits and revisions are not part.
func serverHash(d mcpreg.ServerDef) string {
	issuer := ""
	if d.CatalogRef != nil {
		issuer = d.CatalogRef.Issuer
	}
	b, err := json.Marshal([]any{d.ID, d.Name, d.Origin, d.Transport, d.Command, d.Args, d.URL, d.Env,
		d.Headers, d.Auth, d.OAuthClient, d.Scopes, issuer})
	if err != nil {
		return ""
	}
	return digest(b)
}

// refreshOnly is why a source of d never runs in the daily run, "" when it does: Agent Fleet
// cannot see a local server change its own login, or whose key a header holds.
func refreshOnly(d mcpreg.ServerDef) string {
	switch {
	case d.Transport == mcpreg.TransportStdio:
		return ReasonLocal
	case len(d.Headers) > 0:
		return ReasonHeaderKey
	}
	return ""
}

// What a tool declares about itself. The declaration is the server's word.
const (
	ToolReads      = "read"
	ToolUndeclared = "undeclared"
	ToolWrites     = "writes"
)

// toolMode reads a tools/list entry's annotations. Anything that cannot be understood counts as a
// tool that writes.
func toolMode(raw json.RawMessage) string {
	var t struct {
		Annotations map[string]json.RawMessage `json:"annotations"`
	}
	if err := json.Unmarshal(raw, &t); err != nil {
		return ToolWrites
	}
	ro, hasRO := t.Annotations["readOnlyHint"]
	dh, hasDH := t.Annotations["destructiveHint"]
	if hasDH && string(dh) != "false" && string(dh) != "null" {
		return ToolWrites
	}
	switch {
	case !hasRO || string(ro) == "null":
		return ToolUndeclared
	case string(ro) == "true":
		return ToolReads
	}
	return ToolWrites
}

// allowedMode refuses a tool of this mode unless it may be called; stated is whether the member
// said that it only reads.
func allowedMode(mode string, stated bool) error {
	switch {
	case mode == ToolReads:
		return nil
	case mode == ToolUndeclared && stated:
		return nil
	case mode == ToolUndeclared:
		return Failure(ReasonUndeclared)
	}
	return Failure(ReasonWrites)
}
