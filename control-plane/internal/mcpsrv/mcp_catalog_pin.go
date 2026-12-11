package mcpsrv

// The live pin check of a tenant definition added from the MCP catalog (ADR 0150 decision 5,
// #6081 phase 4 part 4d).
//
// Moving a pin on the Control Plane (an issuer confirmation, an adoption that moves the URL or the
// authorization server) reaches each workspace's Agent only at its next successful poll, and a
// member-registered client never passes the Control Plane's bridge. So before the Agent exchanges
// a code, renews a token or presents a grant for a catalog-pinned tenant definition, it asks here
// for the pin's live generation (store.MCPServerCatalog.PinGen) and refuses when it cannot learn it
// or when it differs from the generation the grant was made under.
//
// Rules that must not erode:
//
//   - The answer is signed with a key derived from the caller's own MCP token over the caller's
//     nonce, so an answer the Agent did not ask for (a replay, a cache in between, another
//     definition's answer) fails its check.
//   - The body is the nonce and nothing else, and each workspace (membership) has a rate and a
//     concurrency bound: the route sits on the path of every relayed call.
//   - A row the caller's poll would not get (another tenant's, disabled, gone) or one without a
//     pin answers pinned=false, signed, never an error: the Agent then refuses as it would for a
//     moved pin.

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/time/rate"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// CatalogPinSignVersion opens the signed message and the key derivation; the Agent's
// mcpreg.catalogPinSigned builds the same bytes.
const CatalogPinSignVersion = "af-mcp-catalog-pin/v1"

const (
	// catalogPinBodyMax bounds the request: {"nonce":"<64 characters>"} with room for spacing.
	catalogPinBodyMax = 256
	// catalogPinRate and catalogPinBurst are each workspace's sustained and burst checks. The
	// Agent sends one per relayed call to a catalog-pinned OAuth server and coalesces concurrent
	// ones per definition, so this is well above a session's own pace and bounds a runaway.
	catalogPinRate  = 20
	catalogPinBurst = 60
	// catalogPinInFlight is each workspace's concurrent checks.
	catalogPinInFlight = 8
	// catalogPinIdle is how long a workspace's bound is kept without a check.
	catalogPinIdle = 10 * time.Minute
)

// catalogPinNonce is the caller's nonce: 22 to 64 base64url characters (at least 128 bits).
var catalogPinNonce = regexp.MustCompile(`^[A-Za-z0-9_-]{22,64}$`)

// catalogPinRequest is POST /internal/mcp-servers/{id}/catalog-pin.
type catalogPinRequest struct {
	Nonce string `json:"nonce"`
}

// catalogPinAnswer is the signed answer. Pinned false carries no other field.
type catalogPinAnswer struct {
	Pinned  bool   `json:"pinned"`
	Gen     int64  `json:"gen,omitempty"`
	URL     string `json:"url,omitempty"`
	Issuer  string `json:"issuer,omitempty"`
	NoOAuth bool   `json:"noOAuth,omitempty"`
	Sig     string `json:"sig"`
}

// CatalogPinSigned is the message a catalog pin answer signs, for nonce and definition id.
func CatalogPinSigned(nonce, id string, pinned bool, gen int64, url, issuer string, noOAuth bool) []byte {
	b := func(v bool) string {
		if v {
			return "1"
		}
		return "0"
	}
	return []byte(strings.Join([]string{CatalogPinSignVersion, nonce, id, b(pinned), strconv.FormatInt(gen, 10),
		url, issuer, b(noOAuth)}, "\n"))
}

// CatalogPinSig signs msg with the key derived from the MCP token token.
func CatalogPinSig(token string, msg []byte) string {
	k := hmac.New(sha256.New, []byte(token))
	k.Write([]byte(CatalogPinSignVersion))
	mac := hmac.New(sha256.New, k.Sum(nil))
	mac.Write(msg)
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// pinBound is one workspace's rate and concurrency bound.
type pinBound struct {
	limit    *rate.Limiter
	inFlight int
	used     time.Time
}

// pinBounds holds the bounds by membership id. Entries idle for catalogPinIdle go at the next
// check, so the map holds the workspaces that checked recently.
type pinBounds struct {
	mu    sync.Mutex
	by    map[string]*pinBound
	swept time.Time
}

var catalogPinBounds = &pinBounds{by: map[string]*pinBound{}}

// enter takes one check for membership mid, or reports false when its rate or concurrency is
// spent. done gives the concurrency back.
func (p *pinBounds) enter(mid string, now time.Time) (done func(), ok bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if now.Sub(p.swept) > catalogPinIdle {
		for k, b := range p.by {
			if b.inFlight == 0 && now.Sub(b.used) > catalogPinIdle {
				delete(p.by, k)
			}
		}
		p.swept = now
	}
	b := p.by[mid]
	if b == nil {
		b = &pinBound{limit: rate.NewLimiter(catalogPinRate, catalogPinBurst)}
		p.by[mid] = b
	}
	b.used = now
	if b.inFlight >= catalogPinInFlight || !b.limit.AllowN(now, 1) {
		return nil, false
	}
	b.inFlight++
	return func() {
		p.mu.Lock()
		b.inFlight--
		p.mu.Unlock()
	}, true
}

// CatalogPin (POST /internal/mcp-servers/{id}/catalog-pin) answers the live pin of one of the
// caller's tenant's distributed definitions, signed over the caller's nonce.
func (a ServerAPI) CatalogPin(w http.ResponseWriter, r *http.Request, mv store.MembershipView) {
	done, ok := catalogPinBounds.enter(mv.MembershipID, time.Now())
	if !ok {
		w.Header().Set("Retry-After", "1")
		writeAPIErr(w, &APIError{http.StatusTooManyRequests, "rate_limited", "too many catalog pin checks from this workspace"})
		return
	}
	defer done()
	r.Body = http.MaxBytesReader(w, r.Body, catalogPinBodyMax)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	var in catalogPinRequest
	if err := dec.Decode(&in); err != nil || dec.More() || !catalogPinNonce.MatchString(in.Nonce) {
		writeAPIErr(w, &APIError{http.StatusBadRequest, "bad_request", "the body is {\"nonce\": <22 to 64 base64url characters>}"})
		return
	}
	id := r.PathValue("id")
	row, found, err := a.store.GetMCPServer(r.Context(), mv.TenantID, id)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	var out catalogPinAnswer
	if found && row.Enabled && row.Catalog.Registry != "" {
		c := row.Catalog
		out = catalogPinAnswer{Pinned: true, Gen: c.PinGen, URL: row.URL, Issuer: c.Issuer, NoOAuth: c.NoOAuth}
	}
	tok := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	out.Sig = CatalogPinSig(tok, CatalogPinSigned(in.Nonce, id, out.Pinned, out.Gen, out.URL, out.Issuer, out.NoOAuth))
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, out)
}
