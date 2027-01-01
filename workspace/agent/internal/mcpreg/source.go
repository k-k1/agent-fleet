package mcpreg

// The definitions the Assistant may read as sources (ADR 0159 decision 7), with what each one is
// bound to.

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
)

// SourceServer is one definition a source can name.
type SourceServer struct {
	// Def is the definition as the registry holds it: what a source is bound to.
	Def ServerDef
	// Dial is what to connect to: Def, or its relay spelling for a signed-in server.
	Dial ServerDef
	// SignIn identifies the OAuth sign-in Dial uses, "" for a server with none. It stays the same
	// across token renewals and changes with a new sign-in.
	SignIn string
}

// SourceServers lists the servers a source may name, by id: the member's and the tenant's enabled,
// ready definitions that are offered to assistants. Built-ins are left out, because their
// environment holds the Agent's secrets, which a source's narrowed child never gets. A server that
// needs a sign-in it does not have is left out too.
func SourceServers() (map[string]SourceServer, error) {
	reg, err := Load()
	if err != nil {
		return nil, err
	}
	out := map[string]SourceServer{}
	for _, d := range reg.Servers {
		if (d.Origin != OriginUser && d.Origin != OriginTenant) || !d.Targets.Assistant || !Ready(d) || headersClash(d.Headers) {
			continue
		}
		s := SourceServer{Def: d, Dial: d}
		gen := ""
		if d.Auth == AuthOAuth {
			g := currentGrant(d.ID)
			if g == nil {
				continue
			}
			s.SignIn, gen = signInMark(g), grantGeneration(g)
		}
		if viaRelay(d) {
			rd, ok := relayDefFor(d, callerSource)
			if !ok {
				continue
			}
			// The relay reads the registry again for every request. It sends only while both are
			// still what SignIn and Def were read from.
			rd.Headers[relayBindHeader] = relayBind(d, gen)
			s.Dial = rd
		}
		out[d.ID] = s
	}
	return out, nil
}

// headersClash reports whether two names of h are one header on the wire with different values.
// Which value is sent then changes from request to request, and with it possibly the account: such
// a definition is not a source.
func headersClash(h map[string]string) bool {
	seen := make(map[string]string, len(h))
	for k, v := range h {
		c := http.CanonicalHeaderKey(k)
		if other, ok := seen[c]; ok && other != v {
			return true
		}
		seen[c] = v
	}
	return false
}

// relayBindHeader pins a source's request through the relay to the definition and the sign-in it
// was made from. It holds no secret and never leaves the relay.
const relayBindHeader = "X-Agent-Fleet-Relay-Bind"

// relayBind is the digest of where d's requests go and with what, and the sign-in (grantGeneration,
// "" for none).
func relayBind(d ServerDef, gen string) string {
	b, err := json.Marshal([]any{d.URL, d.Headers, d.Auth})
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]) + "." + base64.RawURLEncoding.EncodeToString([]byte(gen))
}

// boundGen is the sign-in a request with the bind header want may be sent as, "" for any. ok is
// false when def is no longer the one the header was made from.
func boundGen(def ServerDef, want string) (gen string, ok bool) {
	if want == "" {
		return "", true
	}
	_, enc, found := strings.Cut(want, ".")
	raw, err := base64.RawURLEncoding.DecodeString(enc)
	if !found || err != nil || relayBind(def, string(raw)) != want {
		return "", false
	}
	return string(raw), true
}

// sourceFence is the last check before a source's request leaves, beside the grant's: the tenant
// switch is on, the server is still offered to assistants, and it is the one the request was made
// from. A session's request carries no binding and is not held to any of it.
func sourceFence(in *http.Request, id string) error {
	want := in.Header.Get(relayBindHeader)
	if want == "" {
		return nil
	}
	reg, err := Load()
	if err != nil {
		return errGrantMoved
	}
	for _, d := range reg.Servers {
		if d.ID != id {
			continue
		}
		if _, ok := boundGen(d, want); ok && d.Targets.Assistant && Ready(d) && !headersClash(d.Headers) && AssistantSourcesAllowed() {
			return nil
		}
		break
	}
	return errGrantMoved
}

// sourceToolLabel is what the call log keeps for a source's tool: the name is the server's text,
// so only its digest.
func sourceToolLabel(name string) string {
	sum := sha256.Sum256([]byte(name))
	return "tool-" + hex.EncodeToString(sum[:6])
}

func signInMark(g *secrets.MCPOAuthGrant) string {
	id := g.SignInID
	if id == "" { // a grant made before sign-ins were numbered
		id = strconv.FormatInt(g.ConnectedAt, 10)
	}
	sum := sha256.Sum256([]byte(strings.Join([]string{g.Issuer, g.ClientID, g.Resource, id}, "\x00")))
	return hex.EncodeToString(sum[:])
}
