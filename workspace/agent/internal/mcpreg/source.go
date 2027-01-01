package mcpreg

// The definitions the Assistant may read as sources (ADR 0159 decision 7), with what each one is
// bound to.

import (
	"crypto/sha256"
	"encoding/hex"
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
		if (d.Origin != OriginUser && d.Origin != OriginTenant) || !d.Targets.Assistant || !Ready(d) {
			continue
		}
		s := SourceServer{Def: d, Dial: d}
		if viaRelay(d) {
			rd, ok := relayDefFor(d, callerSource)
			if !ok {
				continue
			}
			s.Dial = rd
		}
		if d.Auth == AuthOAuth {
			g := currentGrant(d.ID)
			if g == nil {
				continue
			}
			s.SignIn = signInMark(g)
		}
		out[d.ID] = s
	}
	return out, nil
}

func signInMark(g *secrets.MCPOAuthGrant) string {
	id := g.SignInID
	if id == "" { // a grant made before sign-ins were numbered
		id = strconv.FormatInt(g.ConnectedAt, 10)
	}
	sum := sha256.Sum256([]byte(strings.Join([]string{g.Issuer, g.ClientID, g.Resource, id}, "\x00")))
	return hex.EncodeToString(sum[:])
}
