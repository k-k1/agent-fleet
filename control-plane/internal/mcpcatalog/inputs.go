package mcpcatalog

import (
	"encoding/json"
	"strings"
)

// HeaderInput is one header a remote declares (server.json's KeyValueInput), reduced to what
// the Console shows and the add form asks for. A declared value template is not carried: the
// member types the value.
type HeaderInput struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Required    bool   `json:"isRequired"`
	Secret      bool   `json:"isSecret"`
}

// HeaderInputs decodes the remote's declared headers. A list that does not decode yields
// none, and an entry without a name is skipped: the field is the publisher's text and must
// not fail the listing.
func (r RegistryRemote) HeaderInputs() []HeaderInput {
	if len(r.Headers) == 0 {
		return nil
	}
	var raw []HeaderInput
	if err := json.Unmarshal(r.Headers, &raw); err != nil {
		return nil
	}
	out := raw[:0]
	for _, h := range raw {
		if strings.TrimSpace(h.Name) != "" {
			out = append(out, h)
		}
	}
	return out
}

// HeadersFit reports whether the catalog can ask for every header the remote declares: at most
// maxRemoteHeaders, each name at most maxHeaderNameBytes. A remote whose headers do not fit is
// not added from the catalog.
func (r RegistryRemote) HeadersFit() bool {
	_, ok := boundHeaders(r)
	return ok
}

// HasVariables reports a URL template: a "{name}" in the host or path, or declared
// variables. Such a remote has no single URL to probe, and mcporigin does not read it either.
func (r RegistryRemote) HasVariables() bool {
	if strings.ContainsAny(r.URL, "{}") {
		return true
	}
	if len(r.Variables) == 0 {
		return false
	}
	var vars map[string]json.RawMessage
	if err := json.Unmarshal(r.Variables, &vars); err != nil {
		// Present but unreadable: treat as a template rather than as a plain URL.
		return true
	}
	return len(vars) > 0
}
