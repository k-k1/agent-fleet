package mcpsrv

// The live pin check of a tenant definition added from the MCP catalog (ADR 0150 decision 5,
// #6081 phase 4 part 4d).
//
// Moving a pin on the Control Plane (an issuer confirmation, an adoption that moves the URL or the
// authorization server) reaches each workspace's Agent only at its next successful poll, and a
// member-registered client never passes the Control Plane's bridge. So before the Agent exchanges
// a code or renews a token for a catalog-pinned tenant definition, it asks here for the pin's live
// generation (store.MCPServerCatalog.PinGen) and refuses when it cannot learn it or when it
// differs from the generation the grant was made under.
//
// Rules that must not erode:
//
//   - The answer is signed with a key derived from the caller's own MCP token over the caller's
//     nonce, so an answer the Agent did not ask for (a replay, a cache in between, another
//     definition's answer) fails its check.
//   - The body is the nonce and nothing else, and each workspace (membership) has a bound on the
//     checks in flight: an Agent asks once per exchange or renewal, so more is a runaway.
//   - A row the caller's poll would not get (another tenant's, disabled, gone, or one whose
//     headers do not open, which Distribute leaves out) or one without a pin answers pinned=false, signed, never an error: the Agent then refuses as it would for a
//     moved pin.

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// CatalogPinSignVersion opens the signed message and the key derivation; the Agent's
// mcpreg.catalogPinSigned builds the same bytes.
const CatalogPinSignVersion = "af-mcp-catalog-pin/v1"

const (
	// catalogPinBodyMax bounds the request: {"nonce":"<64 characters>"} with room for spacing.
	catalogPinBodyMax = 256
	// catalogPinInFlight is each workspace's checks in flight.
	catalogPinInFlight = 4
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

// pinBounds counts each workspace's checks in flight, by membership id; an entry goes when its
// count returns to zero.
type pinBounds struct {
	mu sync.Mutex
	by map[string]int
}

var catalogPinBounds = &pinBounds{by: map[string]int{}}

// enter takes one check for membership mid, or reports false when its bound is spent. done gives
// it back.
func (p *pinBounds) enter(mid string) (done func(), ok bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.by[mid] >= catalogPinInFlight {
		return nil, false
	}
	p.by[mid]++
	return func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.by[mid]--; p.by[mid] == 0 {
			delete(p.by, mid)
		}
	}, true
}

// headersOpen reports whether row's headers decrypt, as Distribute requires of a row it serves.
func (a ServerAPI) headersOpen(ctx context.Context, row store.MCPServerRow) bool {
	_, err := a.openHeaders(ctx, row.HeadersEnc, row.KeyRef)
	return err == nil
}

// CatalogPin (POST /internal/mcp-servers/{id}/catalog-pin) answers the live pin of one of the
// caller's tenant's distributed definitions, signed over the caller's nonce.
func (a ServerAPI) CatalogPin(w http.ResponseWriter, r *http.Request, mv store.MembershipView) {
	done, ok := catalogPinBounds.enter(mv.MembershipID)
	if !ok {
		w.Header().Set("Retry-After", "1")
		writeAPIErr(w, &APIError{http.StatusTooManyRequests, "rate_limited", "too many catalog pin checks in flight from this workspace"})
		return
	}
	defer done()
	r.Body = http.MaxBytesReader(w, r.Body, catalogPinBodyMax)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	var in catalogPinRequest
	// One value and then the end of the body: a second Decode that is not io.EOF is trailing data,
	// a stray delimiter, or a body past the bound (MaxBytesReader's error).
	var extra json.RawMessage
	if err := dec.Decode(&in); err != nil || dec.Decode(&extra) != io.EOF || !catalogPinNonce.MatchString(in.Nonce) {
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
	// The rows Distribute serves and no others: one whose headers do not open is left out of the
	// poll, so it is not pinned here either.
	if found && row.Enabled && row.Catalog.Registry != "" && a.headersOpen(r.Context(), row) {
		c := row.Catalog
		out = catalogPinAnswer{Pinned: true, Gen: c.PinGen, URL: row.URL, Issuer: c.Issuer, NoOAuth: c.NoOAuth}
	}
	tok := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	out.Sig = CatalogPinSig(tok, CatalogPinSigned(in.Nonce, id, out.Pinned, out.Gen, out.URL, out.Issuer, out.NoOAuth))
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, out)
}
