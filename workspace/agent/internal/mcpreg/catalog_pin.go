package mcpreg

// The live pin check of a catalog-pinned tenant definition (ADR 0150 decision 5, #6081 phase 4
// part 4d).
//
// A tenant definition's pin (its URL and the authorization server it signs in at) can move on the
// Control Plane: an administrator confirms a new issuer, or adopts a version at another URL or
// issuer. This workspace learns of it at its next successful poll; until then the cache is stale,
// and a pin moved from A to B and back to A looks unchanged to it.
//
// Rules that must not erode:
//
//   - Before the code exchange and before every renewal, the two operations that send this
//     workspace's secrets (the code, the verifier, the refresh token, a client's credentials) to
//     the authorization server, the Agent asks the Control Plane for the pin's live generation.
//     Each ask is its own: no earlier answer is reused.
//   - The answer is signed over this ask's nonce with a key derived from this workspace's MCP
//     token; one that does not verify is no answer.
//   - No answer (the Control Plane unreachable, a refusal, a bad signature) refuses the operation
//     (ErrCatalogPinUnconfirmed). It never falls back to the cache.
//   - A live pin other than the cached one (another generation, URL or issuer, or none) refuses
//     it (ErrCatalogPinMoved), ends this definition's grants made under any other generation
//     than the live one, and asks for a poll so the cache catches up.
//   - A grant serves only the generation it was made under (grantApplies), and a poll that
//     brings another generation ends the grants of the old one (catalogIssuerMoved,
//     endingGrants): generations never repeat, so a grant from the first A never serves the second.
//
// Presenting an access token is not checked: it goes to the MCP server's URL, which a move of the
// issuer alone does not change, and the poll ends the grant. Until that poll (TenantPollInterval)
// a stale workspace can still present an access token it holds; it cannot renew it or get a new
// one. A member's own catalog definitions are not checked: their pin lives in this workspace alone.

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/cpurl"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/redirectpolicy"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
)

var (
	// ErrCatalogPinUnconfirmed: the Control Plane could not confirm the live pin of a
	// catalog-pinned tenant definition, so its grant is not used.
	ErrCatalogPinUnconfirmed = errors.New("mcp oauth: the Control Plane could not confirm this server's catalog pin")
	// ErrCatalogPinMoved: the live pin is not the one this workspace has, so its grant is not used.
	ErrCatalogPinMoved = errors.New("mcp oauth: this server's catalog pin moved on the Control Plane")
)

const (
	// OAuthErrCatalogPinUnconfirmed is ErrCatalogPinUnconfirmed's code for a sign-in.
	OAuthErrCatalogPinUnconfirmed = "catalog_pin_unconfirmed"
	// OAuthErrCatalogPinMoved is ErrCatalogPinMoved's code for a sign-in.
	OAuthErrCatalogPinMoved = "catalog_pin_moved"
)

// catalogPinSignVersion is the Control Plane's mcpsrv.CatalogPinSignVersion.
const catalogPinSignVersion = "af-mcp-catalog-pin/v1"

var (
	// catalogPinTimeout bounds one ask, both attempts included; a var so a test can shorten it.
	catalogPinTimeout = 5 * time.Second
	// catalogPinRetryAfter is the wait before the one retry a 429 gets.
	catalogPinRetryAfter = time.Second
	// catalogPinMovedHook, when set, is told that a live pin differs from the cache (mcpx starts a
	// poll). It must not block.
	catalogPinMovedHook func()
)

// SetCatalogPinMovedHook sets what is told when a live pin differs from the cache.
func SetCatalogPinMovedHook(f func()) { catalogPinMovedHook = f }

// tenantPinned reports whether d is checked: a tenant definition pinned to an OAuth issuer.
func tenantPinned(d ServerDef) bool {
	r := d.CatalogRef
	return d.Origin == OriginTenant && r != nil && !r.Lost && !r.NoOAuth && d.Auth == AuthOAuth
}

// pinGenOf is d's cached pin generation, 0 when d is not checked.
func pinGenOf(d ServerDef) int64 {
	if !tenantPinned(d) {
		return 0
	}
	return d.CatalogRef.PinGen
}

// livePinAnswer is the Control Plane's answer (mcpsrv.catalogPinAnswer).
type livePinAnswer struct {
	Pinned  bool   `json:"pinned"`
	Gen     int64  `json:"gen,omitempty"`
	URL     string `json:"url,omitempty"`
	Issuer  string `json:"issuer,omitempty"`
	NoOAuth bool   `json:"noOAuth,omitempty"`
	Sig     string `json:"sig"`
}

// catalogPinSigned is the message the answer signs (mcpsrv.CatalogPinSigned).
func catalogPinSigned(nonce, id string, a livePinAnswer) []byte {
	b := func(v bool) string {
		if v {
			return "1"
		}
		return "0"
	}
	return []byte(strings.Join([]string{catalogPinSignVersion, nonce, id, b(a.Pinned), strconv.FormatInt(a.Gen, 10),
		a.URL, a.Issuer, b(a.NoOAuth)}, "\n"))
}

// catalogPinSig is the signature of msg under token (mcpsrv.CatalogPinSig).
func catalogPinSig(token string, msg []byte) []byte {
	k := hmac.New(sha256.New, []byte(token))
	k.Write([]byte(catalogPinSignVersion))
	mac := hmac.New(sha256.New, k.Sum(nil))
	mac.Write(msg)
	return mac.Sum(nil)
}

// askCatalogPin sends one ask for id's live pin and verifies the answer.
func askCatalogPin(ctx context.Context, id string) (livePinAnswer, error) {
	base := cpurl.Request()
	token := os.Getenv("AF_MCP_TOKEN")
	if base == "" || token == "" {
		return livePinAnswer{}, ErrTenantBridgeOff
	}
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return livePinAnswer{}, err
	}
	nonce := base64.RawURLEncoding.EncodeToString(raw[:])
	body, _ := json.Marshal(map[string]string{"nonce": nonce})
	target := base + "/internal/mcp-servers/" + url.PathEscape(id) + "/catalog-pin"
	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
		if err != nil {
			return livePinAnswer{}, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := redirectpolicy.Client(catalogPinTimeout).Do(req)
		if err != nil {
			return livePinAnswer{}, err
		}
		b, rerr := io.ReadAll(io.LimitReader(resp.Body, 16<<10))
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusTooManyRequests && attempt == 0 {
			select {
			case <-time.After(catalogPinRetryAfter):
				continue
			case <-ctx.Done():
				return livePinAnswer{}, ctx.Err()
			}
		}
		if rerr != nil {
			return livePinAnswer{}, rerr
		}
		if resp.StatusCode != http.StatusOK {
			return livePinAnswer{}, fmt.Errorf("the Control Plane answered %d", resp.StatusCode)
		}
		var a livePinAnswer
		if err := json.Unmarshal(b, &a); err != nil {
			return livePinAnswer{}, errors.New("the Control Plane's answer is not JSON")
		}
		sig, err := base64.RawURLEncoding.DecodeString(a.Sig)
		if err != nil || !hmac.Equal(sig, catalogPinSig(token, catalogPinSigned(nonce, id, a))) {
			return livePinAnswer{}, errors.New("the Control Plane's answer is not signed for this ask")
		}
		return a, nil
	}
}

// catalogPinCheck asks for d's live pin when d is checked and refuses when it is not the cached
// one. end: on a moved pin, also end d's grants made under another generation than the live one
// (the caller holds none of the locks disconnectWhere takes); without it, ended is that work, for
// the caller to run once it has released them.
func catalogPinCheck(ctx context.Context, d ServerDef, end bool) (ended func(), err error) {
	if !tenantPinned(d) {
		return nil, nil
	}
	actx, cancel := context.WithTimeout(ctx, catalogPinTimeout)
	a, err := askCatalogPin(actx, d.ID)
	cancel()
	if err != nil {
		log.Printf("mcp oauth: %s: the catalog pin could not be confirmed: %v", d.ID, err)
		return nil, ErrCatalogPinUnconfirmed
	}
	r := d.CatalogRef
	if a.Pinned && !a.NoOAuth && a.Gen == r.PinGen && a.URL == d.URL && a.Issuer == r.Issuer {
		return nil, nil
	}
	log.Printf("mcp oauth: %s: the catalog pin moved (generation %d here, %d live)", d.ID, r.PinGen, a.Gen)
	ended = func() {
		live := func(g *secrets.MCPOAuthGrant) bool { return a.Pinned && !a.NoOAuth && g.CatalogPinGen == a.Gen }
		own := func(g *secrets.MCPOAuthGrant) bool {
			_, member := grantMember(g, d.ID)
			return member && g.Group == "" && !live(g)
		}
		if _, err := disconnectWhere(withCatalogNet(context.WithoutCancel(ctx)), d.ID, "", own); err != nil {
			log.Printf("mcp oauth: %s: ending the grants of the moved pin: %v", d.ID, err)
		}
		if h := catalogPinMovedHook; h != nil {
			h()
		}
	}
	if end {
		ended()
		return nil, ErrCatalogPinMoved
	}
	return ended, ErrCatalogPinMoved
}

// catalogPinOAuthErr is a sign-in's error for err from catalogPinCheck, nil for any other.
func catalogPinOAuthErr(_ func(), err error) *OAuthError {
	switch {
	case errors.Is(err, ErrCatalogPinUnconfirmed):
		return oerr(http.StatusServiceUnavailable, OAuthErrCatalogPinUnconfirmed,
			"the Control Plane could not confirm where this server signs in now; try again shortly")
	case errors.Is(err, ErrCatalogPinMoved):
		return oerr(http.StatusConflict, OAuthErrCatalogPinMoved,
			"your administrator changed where this server signs in; refresh the tenant's servers and sign in again")
	}
	return nil
}
