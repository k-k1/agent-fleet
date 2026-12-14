package mcpreg

// What happens to a grant after sign-in (ADR 0119 decision 5): the access token a caller may
// use, refresh, disconnect, and the status the Console reads. The relay (relay.go) calls
// AccessToken / RefreshAccessToken; nothing else hands a token out.

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
)

var (
	// ErrNotSignedIn means the server has no grant.
	ErrNotSignedIn = errors.New("mcp oauth: not signed in")
	// ErrSignInAgain means the grant cannot be renewed (the refresh token was refused, or the
	// access token expired and there is none). Only the member can fix it, in the Console.
	ErrSignInAgain = errors.New("mcp oauth: sign in again")
	// ErrMorePermission means the server has a grant that was not made for it as it is now: a
	// shared grant the server joined after the sign-in, or one made for another URL.
	ErrMorePermission = errors.New("mcp oauth: more permission needed")
)

// refreshSkew renews an access token this long before it expires, so a request that starts
// with a valid token does not reach the server with a dead one.
const refreshSkew = 60 * time.Second

// Grant states as the Console shows them.
const (
	OAuthStateNotSignedIn  = "not_signed_in"
	OAuthStateConnected    = "connected"
	OAuthStateSignInAgain  = "sign_in_again"
	OAuthStateNeedsMoreOAu = "needs_more_permission"
)

// currentGrant returns a copy of the grant serverID uses (findGrantFor), nil when it has none.
func currentGrant(serverID string) *secrets.MCPOAuthGrant {
	data, _, d, err := grantLoad(serverID)
	if err != nil {
		return nil
	}
	return findGrantFor(data, d)
}

var (
	grantLocksMu sync.Mutex
	grantLocks   = map[string]*sync.Mutex{}
	// rotated holds a refresh response whose write to the store failed, so the rotated refresh
	// token is not lost while the old one is already spent at the AS. The next call writes it
	// before doing anything else. Keyed by the sign-in (grantKey), whose lock its writer held.
	rotatedMu sync.Mutex
	rotated   = map[string]rotation{}
)

type rotation struct {
	oldRefresh string
	tok        tokenResponse
	at         int64
	// resources are what the renewal asked for, which the new access token is for.
	resources []string
}

func rotationKey(g *secrets.MCPOAuthGrant) string { return grantKey(g) }

var (
	spentMu sync.Mutex
	// spent remembers recent renewals by the refresh token they spent (credKey), so a sign-in
	// whose exchange the AS answered with that same refresh token, stored after the renewal,
	// takes the newest one instead of bringing the spent token back.
	spent = map[string]spentRotation{}
)

type spentRotation struct {
	refresh string
	at      time.Time
}

const spentTTL = 10 * time.Minute

func rememberSpent(oldKey, next string) {
	if next == "" {
		return
	}
	spentMu.Lock()
	defer spentMu.Unlock()
	now := time.Now()
	for k, v := range spent {
		if now.Sub(v.at) > spentTTL {
			delete(spent, k)
		}
	}
	spent[oldKey] = spentRotation{next, now}
}

// successorOf is the newest refresh token renewals rotated g's refresh token into, following the
// chain, "" when none did.
func successorOf(g *secrets.MCPOAuthGrant) string {
	spentMu.Lock()
	defer spentMu.Unlock()
	out, cur := "", g.RefreshToken
	for i := 0; i < 16; i++ {
		v, ok := spent[credKey(g, cur)]
		if !ok || time.Since(v.at) > spentTTL || v.refresh == cur {
			break
		}
		out, cur = v.refresh, v.refresh
	}
	return out
}

// serverLockKey is the lock that orders a sign-in's completion against a disconnect of the same
// server (signInLockKey; a shared grant's group has its own). It is separate from the grant's key
// (grantKey), which refreshes hold.
func serverLockKey(serverID string) string { return "server\n" + serverID }

type disconnectOpt struct {
	holdGroup    string
	requireMatch func() (bool, error)
	also         func(*secrets.Data)
	// guard runs once the sign-in locks are held, before anything is ended, revoked or deleted;
	// its error aborts the disconnect.
	guard func() error
	// groupOnly ends only the group's sign-ins (its counter and its pending ones), leaving the
	// server's other sign-ins, such as an alone one open in another tab, untouched.
	groupOnly bool
	// local deletes without revoking: the grants' pin moved, and a revocation would send their
	// tokens and the client's credentials to the authorization server it left.
	local bool
	// keepSignIns ends no sign-in and leaves the counter unmoved: a catalog pin's retirement,
	// where each open sign-in is decided by its own live check before its code is spent, and one
	// whose exchange is already out by the pin's stale count (catalog_pin.go).
	keepSignIns bool
	// confirmPin, when set, is asked once the grants' locks are held, right before any
	// revocation; false deletes without revoking (a catalog pin the Control Plane does not
	// confirm now).
	confirmPin func() bool
}

// lockAll takes the locks of keys in sorted order, each once, and returns their release.
func lockAll(keys []string) func() {
	keys = append([]string(nil), keys...)
	sort.Strings(keys)
	var held []*sync.Mutex
	for i, k := range keys {
		if i > 0 && keys[i-1] == k {
			continue
		}
		m := lockFor(k)
		m.Lock()
		held = append(held, m)
	}
	return func() {
		for i := len(held) - 1; i >= 0; i-- {
			held[i].Unlock()
		}
	}
}

func lockFor(key string) *sync.Mutex {
	grantLocksMu.Lock()
	defer grantLocksMu.Unlock()
	m, ok := grantLocks[key]
	if !ok {
		m = &sync.Mutex{}
		grantLocks[key] = m
	}
	return m
}

func applyRotation(g *secrets.MCPOAuthGrant, r rotation) {
	g.AccessToken = r.tok.AccessToken
	if r.tok.RefreshToken != "" {
		g.RefreshToken = r.tok.RefreshToken
	}
	g.ExpiresAt = 0
	if r.tok.ExpiresIn > 0 {
		g.ExpiresAt = r.at + int64(r.tok.ExpiresIn)
	}
	if r.tok.Scope != "" {
		g.Scope = r.tok.Scope
	}
	g.RefreshedAt = r.at
	g.SignInAgain = false
	if len(r.resources) > 0 {
		g.TokenResources = append([]string(nil), r.resources...)
	}
}

// persistRotation writes a refresh result into the grant it came from, while its refresh token is
// still the one the request spent: a grant replaced by a new sign-in meanwhile is left alone.
// Another grant that holds the same refresh token (an AS that returned it again on another
// sign-in) takes only the rotated refresh token, since the old one is spent; its access token and
// scope are its own sign-in's and stay.
func persistRotation(ref *secrets.MCPOAuthGrant, r rotation) error {
	return updateGrantSecrets(func(s *secrets.Data) error {
		for i := range s.MCPOAuth {
			g := &s.MCPOAuth[i]
			switch {
			case !sameCredential(g, ref) || g.RefreshToken != r.oldRefresh:
			case sameSignIn(g, ref):
				applyRotation(g, r)
			case r.tok.RefreshToken != "":
				g.RefreshToken = r.tok.RefreshToken
			}
		}
		return nil
	})
}

// sameCredential reports whether a and b renew with the same client at the same issuer.
func sameCredential(a, b *secrets.MCPOAuthGrant) bool {
	return a.Issuer == b.Issuer && a.ClientID == b.ClientID
}

func fresh(g *secrets.MCPOAuthGrant, now time.Time) bool {
	return g.AccessToken != "" && (g.ExpiresAt == 0 || now.Add(refreshSkew).Unix() < g.ExpiresAt)
}

// AccessToken returns an access token for serverID that is valid now, renewing it first when
// it is about to expire.
func AccessToken(ctx context.Context, serverID string) (string, error) {
	tok, _, err := refreshGrantRes(ctx, serverID, "")
	return tok, err
}

// RefreshAccessToken is for a caller whose request was refused 401 with the token rejected: it
// renews unless another caller already has, in which case it returns that newer token.
func RefreshAccessToken(ctx context.Context, serverID, rejected string) (string, error) {
	if rejected == "" {
		return "", errors.New("mcp oauth: no rejected token named")
	}
	tok, _, err := refreshGrantRes(ctx, serverID, rejected)
	return tok, err
}

// refreshGrantRes is the single-flight renewal: one request per grant at a time, and a caller that
// waited behind another re-reads the grant and finds the work done instead of sending a second
// request with a refresh token the first already spent.
// It returns the resource the grant was made for, so a caller that sends the token somewhere can
// check the two belong together from the same snapshot.
func refreshGrantRes(ctx context.Context, serverID, rejected string) (token, resource string, err error) {
	token, resource, _, err = refreshGrantGen(ctx, serverID, rejected)
	return token, resource, err
}

// grantGeneration names one sign-in, not its tokens: a renewal keeps it, signing in again (perhaps
// as another account) changes it. Nothing secret is in it.
func grantGeneration(g *secrets.MCPOAuthGrant) string {
	return g.Issuer + "\n" + g.ClientID + "\n" + strconv.FormatInt(g.ConnectedAt, 10) + "\n" + g.SignInID
}

// newSignInID is a grant's SignInID.
func newSignInID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// refreshGrantGen is refreshGrantRes with the generation of the grant the token belongs to, read
// from the same snapshot. The resource is the one the grant recorded for serverID: a grant that
// does not serve serverID as it is now (grantResource) hands out no token for it.
func refreshGrantGen(ctx context.Context, serverID, rejected string) (token, resource, gen string, err error) {
	// The lock is per stored sign-in, read before it is held; a sign-in that replaced it meanwhile
	// is retried under its own lock, so two renewals of one grant never run at once.
	for attempt := 0; ; attempt++ {
		token, resource, gen, err, retry := refreshGrantOnce(ctx, serverID, rejected)
		if !retry || attempt == 2 {
			return token, resource, gen, err
		}
	}
}

func refreshGrantOnce(ctx context.Context, serverID, rejected string) (token, resource, gen string, err error, retry bool) {
	epoch := refusalEpochNow()
	data, reg, d, lerr := grantLoad(serverID)
	if lerr != nil {
		return "", "", "", ErrNotSignedIn, false
	}
	g0 := findGrantFor(data, d)
	if g0 == nil {
		return "", "", "", ErrNotSignedIn, false
	}
	// A token that is usable now is handed out without waiting for any renewal: the lock below
	// is only for the request that spends the refresh token.
	if res, ok := usableToken(g0, d, rejected); ok && !hasPendingRefusal(g0, epoch) {
		return g0.AccessToken, res, grantGeneration(g0), nil, false
	}
	// The grants a moved catalog pin ends are ended after the locks below are released (this
	// defer runs after theirs): disconnectWhere takes the server's lock, which comes first.
	var endPin func()
	defer func() {
		if endPin != nil {
			endPin()
		}
	}()
	key := grantKey(g0)
	mu := lockFor(key)
	mu.Lock()
	defer mu.Unlock()
	// The grant is read again and renewed under the definition's gate: no confirmation, edit or
	// tenant poll that moves its issuer lands between that read and the renewal's request. The
	// network rules follow the definition as read under it.
	gate := catalogGate(serverID)
	gate.RLock()
	defer gate.RUnlock()

	epoch = refusalEpochNow()
	if data, reg, d, lerr = grantLoad(serverID); lerr != nil {
		return "", "", "", ErrNotSignedIn, false
	}
	if d.CatalogRef != nil {
		ctx = withCatalogNet(ctx)
	}
	g := findGrantFor(data, d)
	if g == nil {
		return "", "", "", ErrNotSignedIn, false
	}
	if grantKey(g) != key {
		// Renewed (or replaced) while this waited: look again under the new key.
		return "", "", "", errors.New("mcp oauth: the sign-in changed while it was being renewed"), true
	}
	if g.SignInAgain {
		return "", "", "", ErrSignInAgain, false
	}
	res, serves := grantResource(g, d)
	if !serves {
		return "", "", "", ErrMorePermission, false
	}
	rk := rotationKey(g)
	rotatedMu.Lock()
	r, have := rotated[rk]
	rotatedMu.Unlock()
	if have {
		if g.RefreshToken == r.oldRefresh {
			if err := persistRotation(g, r); err != nil {
				return "", "", "", errors.New("mcp oauth: the renewed grant could not be saved yet"), false
			}
			applyRotation(g, r)
		}
		rotatedMu.Lock()
		delete(rotated, rk)
		rotatedMu.Unlock()
	}
	if hasPendingRefusal(g, epoch) {
		persistRefusedSet(g)
	}
	if res, ok := usableToken(g, d, rejected); ok {
		return g.AccessToken, res, grantGeneration(g), nil, false
	}
	if g.SetRefused || setRefusedInMemory(key) {
		// The AS will not renew this grant for its set: each member uses the bearer while it
		// lasts and then needs a sign-in of its own; the others keep theirs.
		refuseSet(g, serverID)
		return "", "", "", ErrNotSignedIn, false
	}
	if g.RefreshToken == "" {
		if fresh(g, oauthNow()) && !tokenCovers(g, res) {
			// The token was issued for the grant's other servers and nothing can renew it for
			// this one: this server needs a sign-in, the others keep theirs.
			return "", "", "", ErrMorePermission, false
		}
		markSignInAgain(g, "")
		return "", "", "", ErrSignInAgain, false
	}
	// The refresh token goes to the authorization server only once the Control Plane confirms the
	// catalog pin is still the one this grant was made under (catalog_pin.go). Under the gate, so
	// no poll moves the cached pin between the check and the renewal.
	if ended, err := catalogPinCheck(ctx, d, false); err != nil {
		endPin = ended
		return "", "", "", err, false
	}
	// A shared grant renews for every member it still serves, so the token keeps working for all
	// of them; a grant of its own asks for its one resource, as before.
	resources := servedResources(g, reg)
	tok, terr := renewToken(ctx, serverID, g, resources)
	if cpRefusedSet(terr, g.TokenAuth, resources) {
		// The CP refused the set before calling the AS (a row changed that this workspace has not
		// fetched yet), so the refresh token is unspent: renew for this server alone.
		resources = []string{res}
		tok, terr = renewToken(ctx, serverID, g, resources)
	}
	if terr != nil {
		if terr.code == "invalid_grant" {
			markSignInAgain(g, g.RefreshToken)
			return "", "", "", ErrSignInAgain, false
		}
		if terr.code == "invalid_target" && len(resources) > 1 {
			// The AS renews no grant for several servers, which it may only say now. Whether it
			// spent the refresh token first is unknown, so it is not sent again: the grant is not
			// renewed any more, its bearer serves the members that still accept it until it
			// expires, and the group's next sign-ins ask for one server each.
			markNoShare(g.Group)
			refuseSet(g, serverID)
			return "", "", "", ErrNotSignedIn, false
		}
		return "", "", "", errors.New("mcp oauth: the authorization server did not renew the grant (" + terr.code + ")"), false
	}
	rot := rotation{oldRefresh: g.RefreshToken, tok: tok, at: oauthNow().Unix(), resources: resources}
	rememberSpent(credKey(g, g.RefreshToken), tok.RefreshToken)
	// The rotated refresh token is written before the new access token is used: the old one
	// may already be spent at the AS, so a crash after the response but before this write is
	// the only window in which it can be lost.
	if err := persistRotation(g, rot); err != nil {
		rotatedMu.Lock()
		rotated[rk] = rot
		rotatedMu.Unlock()
		return "", "", "", errors.New("mcp oauth: the renewed grant could not be saved yet"), false
	}
	// The renewal took a round trip: the tenant may have taken this server out of the group or
	// moved it meanwhile, and the token must then not go to it.
	if data, _, d, lerr := grantLoad(serverID); lerr != nil {
		return "", "", "", ErrNotSignedIn, false
	} else if now := findGrantFor(data, d); now == nil || !sameSignIn(now, g) {
		return "", "", "", errors.New("mcp oauth: the sign-in changed while it was being renewed"), false
	} else if r2, ok := grantResource(now, d); !ok || r2 != res {
		return "", "", "", ErrMorePermission, false
	}
	return tok.AccessToken, res, grantGeneration(g), nil, false
}

var (
	refusedMu sync.Mutex
	// refused holds the sign-ins (grantKey) the AS refused to renew for their set, for as long as
	// the store has not recorded it (SetRefused): a failed write must not let another member send
	// that refresh token again.
	refused = map[string]map[string]bool{}
	// refusalEpoch moves whenever reclaimRefused drops a record. A reader that took its store
	// snapshot before the move may hold a grant whose record is gone, so it must not hand out that
	// snapshot's bearer without reading the store again (hasPendingRefusal).
	refusalEpoch uint64
)

func refusalEpochNow() uint64 {
	refusedMu.Lock()
	defer refusedMu.Unlock()
	return refusalEpoch
}

// reclaimRefused drops the records of dead: the sign-ins a committed write left out. A key names one
// sign-in (grantKey) and never comes back, and the writers of grants go through
// updateGrantSecrets, which keeps a stale snapshot from putting one back. Only the keys that write
// found absent are dropped, never "everything not in the store": a sign-in saved afterwards has a
// record that must stay. A reader of an older snapshot is told by the epoch. Called only after
// the write succeeded: when in doubt a record stays, since a refused bearer coming back is worse
// than a few bytes kept.
func reclaimRefused(dead []string) {
	refusedMu.Lock()
	defer refusedMu.Unlock()
	dropped := false
	for _, key := range dead {
		if _, ok := refused[key]; ok {
			delete(refused, key)
			dropped = true
		}
	}
	if dropped {
		refusalEpoch++
	}
}

func setRefusedInMemory(key string) bool {
	refusedMu.Lock()
	defer refusedMu.Unlock()
	return refused[key] != nil
}

// hasPendingRefusal detects departures absent from this store snapshot. since is the epoch read
// before the snapshot was loaded: a record reclaimed since then may have belonged to g, so the
// answer is "pending" and the caller reads the store again.
func hasPendingRefusal(g *secrets.MCPOAuthGrant, since uint64) bool {
	refusedMu.Lock()
	defer refusedMu.Unlock()
	if refusalEpoch != since {
		return true
	}
	ids := refused[grantKey(g)]
	if len(ids) > 0 && !g.SetRefused {
		return true
	}
	for id := range ids {
		if !containsString(g.Left, id) {
			return true
		}
	}
	return false
}

// refuseSet records that the AS will not renew the sign-in g for its set, and takes serverID, whose
// bearer it could not renew, off it: one write, and a memory mark that stops renewals of g even if
// the write fails (the next use writes it again). A grant of one server is ended instead.
func refuseSet(g *secrets.MCPOAuthGrant, serverID string) {
	key := grantKey(g)
	refusedMu.Lock()
	if refused[key] == nil {
		refused[key] = map[string]bool{}
	}
	refused[key][serverID] = true
	refusedMu.Unlock()
	if g.Group == "" {
		markSignInAgain(g, "")
		return
	}
	err := updateGrantSecrets(func(*secrets.Data) error { return nil })
	if err == nil {
		if f := OnGrantChange; f != nil {
			go f()
		}
	}
}

// updateGrantSecrets carries any failed refusal into the same transaction as the next update.
// Once the write has succeeded, the records of sign-ins no longer in the store are reclaimed.
func updateGrantSecrets(fn func(*secrets.Data) error) error {
	var dead []string
	err := updateSecrets(func(s *secrets.Data) error {
		dead = nil
		if err := fn(s); err != nil {
			return err
		}
		pruneStepUps(s)
		refusedMu.Lock()
		defer refusedMu.Unlock()
		for i := range s.MCPOAuth {
			g := &s.MCPOAuth[i]
			pending := refused[grantKey(g)]
			if len(pending) == 0 || g.Group == "" {
				continue
			}
			g.SetRefused = true
			for id := range pending {
				if !containsString(g.Left, id) {
					g.Left = append(g.Left, id)
				}
			}
		}
		// Taken here, under the store's lock: the records whose sign-in is absent from the store
		// this transaction is writing. A sign-in saved after this point has a record created after
		// it, which is not in dead.
		live := make(map[string]bool, len(s.MCPOAuth))
		for i := range s.MCPOAuth {
			live[grantKey(&s.MCPOAuth[i])] = true
		}
		for key := range refused { // refusedMu is held (the loop above)
			if !live[key] {
				dead = append(dead, key)
			}
		}
		return nil
	})
	if err == nil && len(dead) > 0 {
		reclaimRefused(dead)
	}
	return err
}

// persistRefusedSet retries the pending refusal without removing another member.
func persistRefusedSet(g *secrets.MCPOAuthGrant) {
	if err := updateGrantSecrets(func(*secrets.Data) error { return nil }); err == nil {
		if f := OnGrantChange; f != nil {
			go f()
		}
	}
}

func containsString(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// grantRenewableFor reports whether g is live for res: it can be renewed, or its bearer was
// issued for res (and, once the AS refused to renew the set, is still unexpired).
func grantRenewableFor(g *secrets.MCPOAuthGrant, res string) bool {
	if g.SetRefused || setRefusedInMemory(grantKey(g)) {
		return tokenCovers(g, res) && fresh(g, oauthNow())
	}
	return g.RefreshToken != "" || tokenCovers(g, res)
}

// usableToken is g's access token's resource for d when the token may be handed to d as it is:
// unexpired, not the one the caller saw refused, and requested for d's resource. A token
// requested for other resources (a shared grant renewed while d was moved away) is never sent to
// d; it is renewed for every resource the grant serves now.
func usableToken(g *secrets.MCPOAuthGrant, d ServerDef, rejected string) (string, bool) {
	if g.SignInAgain || !fresh(g, oauthNow()) || (rejected != "" && g.AccessToken == rejected) {
		return "", false
	}
	res, ok := grantResource(g, d)
	if !ok || !tokenCovers(g, res) {
		return "", false
	}
	return res, true
}

// renewToken sends one refresh request for resources. serverID, not the grant's own: the CP bridge
// resolves the client from the server named in its path, and the one the sign-in started from may
// have left the group since.
func renewToken(ctx context.Context, serverID string, g *secrets.MCPOAuthGrant, resources []string) (tokenResponse, *tokenError) {
	form := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {g.RefreshToken},
		"resource":      resources,
	}
	return postToken(ctx, serverID, g.Issuer, g.TokenEndpoint, form, g.ClientID, g.ClientSecret, g.TokenAuth)
}

// markSignInAgain drops the tokens of a grant that cannot be renewed and flags it. spent, when
// set, guards against a newer sign-in having replaced the grant while the request ran.
func markSignInAgain(ref *secrets.MCPOAuthGrant, spent string) {
	_ = updateGrantSecrets(func(s *secrets.Data) error {
		for i := range s.MCPOAuth {
			g := &s.MCPOAuth[i]
			switch {
			case sameSignIn(g, ref) && (spent == "" || g.RefreshToken == spent):
				g.AccessToken, g.RefreshToken, g.ExpiresAt = "", "", 0
				g.SignInAgain = true
			case spent != "" && sameCredential(g, ref) && g.RefreshToken == spent:
				// Another sign-in that holds the refused refresh token (an AS that returned it
				// again) loses only that token: its bearer is its own and serves until it expires.
				g.RefreshToken = ""
			}
		}
		return nil
	})
	// The configs that name this server's relay path are stale now. A running CLI keeps its
	// copy and gets the relay's error naming the Console; the next one should not see the server.
	if f := OnGrantChange; f != nil {
		go f()
	}
}

// NoteInsufficientScope records that the server refused the grant's token for lack of scope
// (403 insufficient_scope), so the Console can offer a sign-in with the scope asked for. It goes
// on the grant the server uses, which a shared grant's other members read too: they hold the same
// token, which lacks it. A new sign-in clears it (the grant is replaced).
func NoteInsufficientScope(serverID, scope string) error {
	return noteInsufficientScopeGen(serverID, scope, "", "")
}

// noteInsufficientScopeGen is NoteInsufficientScope for the call made with the sign-in gen
// (grantGeneration) at resource, "" for whichever the server uses now. The grant is chosen inside
// the store update, from the definitions of the same snapshot, so an answer to a call made with an
// older sign-in, or to an address the server no longer has (a member of a shared grant moved
// while the call was out), changes nothing.
func noteInsufficientScopeGen(serverID, scope, gen, resource string) error {
	if !validScope(scope) {
		return errors.New("invalid scope")
	}
	return updateGrantSecrets(func(s *secrets.Data) error {
		d := defIn(compose(s, loadTenantCache(), loadOptOut()), serverID)
		g := findGrantFor(s, d)
		if g == nil || (gen != "" && grantGeneration(g) != gen) {
			return nil
		}
		if resource != "" {
			u, err := url.Parse(d.URL)
			if _, serves := grantResource(g, d); !serves || err != nil || !relayBound(resource, u) {
				return nil
			}
		}
		// A tenant definition with explicit scopes (ADR 0146 decision 2): what its tool asked for beyond
		// them is a permission the tenant does not distribute. Nothing is recorded, so no member is
		// offered it; the row says so (RefusalScopeNotDistributed).
		if d.Origin == OriginTenant && len(d.Scopes) > 0 && !scopesWithin(strings.Fields(scope), d.Scopes) {
			return nil
		}
		now := oauthNow().Unix()
		for i := range s.MCPOAuth {
			if o := &s.MCPOAuth[i]; sameSignIn(o, g) {
				// One record per server, the latest: what this server's tool asked for is the next
				// sign-in's step-up for this server only. Records past their time are dropped here.
				kept := o.StepUps[:0]
				for _, su := range o.StepUps {
					if su.ServerID != serverID && now-su.At < int64(stepUpTTL/time.Second) {
						kept = append(kept, su)
					}
				}
				o.StepUps = append(kept, secrets.MCPOAuthStepUp{ServerID: serverID, Scope: scope, At: now})
			}
		}
		return nil
	})
}

// stepUpTTL is how long a recorded step-up is kept: a failure pattern of a Google API is held no
// longer than the owner's decision on #5177 allows.
const stepUpTTL = 30 * 24 * time.Hour

// stepUpFor is the scope d's own tool asked for and g lacks, "" when none, past its time, or not valid
// for the definition as it is now. Valid means: g serves d at its address (a member moved while the
// record was kept is repaired by the set change, not by an old request), and for a tenant definition
// with explicit scopes the record lies within them (the administrator may have limited them since).
// A record from before step-ups were per server (StepUpScope) is not read: it has no server and no
// time, and PruneStepUps drops it.
func stepUpFor(g *secrets.MCPOAuthGrant, d ServerDef) string {
	if _, serves := grantResource(g, d); !serves {
		return ""
	}
	now := oauthNow().Unix()
	for _, su := range g.StepUps {
		if su.ServerID != d.ID || now-su.At >= int64(stepUpTTL/time.Second) {
			continue
		}
		if d.Origin == OriginTenant && len(d.Scopes) > 0 && !scopesWithin(strings.Fields(su.Scope), d.Scopes) {
			return ""
		}
		return su.Scope
	}
	return ""
}

// clampToDistributed keeps, of a scope list a start is about to ask for, only what a tenant
// definition with explicit scopes distributes (and offline_access, which the sign-in adds itself):
// the granted scopes of an older consent, or ones a caller sent, may be wider than the tenant now
// allows, and a step-up must not ask for them again. Any other definition is left as it is.
func clampToDistributed(d ServerDef, scope string) string {
	if d.Origin != OriginTenant || len(d.Scopes) == 0 {
		return scope
	}
	var keep []string
	for _, tok := range strings.Fields(scope) {
		if tok == "offline_access" || containsString(d.Scopes, tok) {
			keep = append(keep, tok)
		}
	}
	return strings.Join(keep, " ")
}

// PruneStepUps drops the step-up records past their 30 days and the old group-wide ones from the
// store (the owner's decision on #5177): hiding them on read is not clearing them. It writes only
// when something is to go.
func PruneStepUps() error {
	data, err := secrets.Load()
	if err != nil {
		return err
	}
	now := oauthNow().Unix()
	stale := false
	for i := range data.MCPOAuth {
		g := &data.MCPOAuth[i]
		stale = stale || g.StepUpScope != ""
		for _, su := range g.StepUps {
			stale = stale || now-su.At >= int64(stepUpTTL/time.Second)
		}
	}
	if !stale {
		return nil
	}
	return updateGrantSecrets(func(*secrets.Data) error { return nil }) // the pruning runs on every write
}

// pruneStepUps is that pruning, over a snapshot about to be written.
func pruneStepUps(s *secrets.Data) {
	now := oauthNow().Unix()
	for i := range s.MCPOAuth {
		g := &s.MCPOAuth[i]
		g.StepUpScope = ""
		kept := g.StepUps[:0]
		for _, su := range g.StepUps {
			if now-su.At < int64(stepUpTTL/time.Second) {
				kept = append(kept, su)
			}
		}
		g.StepUps = kept
		if len(g.StepUps) == 0 {
			g.StepUps = nil
		}
	}
}

// scopesWithin reports whether every asked scope is one of allowed.
func scopesWithin(asked, allowed []string) bool {
	for _, a := range asked {
		found := false
		for _, s := range allowed {
			found = found || s == a
		}
		if !found {
			return false
		}
	}
	return true
}

// OAuthStatus is the Console's read of one server's grant. No token appears in it.
type OAuthStatus struct {
	ServerID     string   `json:"serverId"`
	State        string   `json:"state"`
	Issuer       string   `json:"issuer,omitempty"`
	Registration string   `json:"registration,omitempty"`
	Scopes       []string `json:"scopes,omitempty"`
	// ExpiresAt is the access token's expiry; a connected grant renews itself, so it is shown
	// for information. 0 when the AS did not say.
	ExpiresAt   int64  `json:"expiresAt,omitempty"`
	ConnectedAt int64  `json:"connectedAt,omitempty"`
	StepUpScope string `json:"stepUpScope,omitempty"`
	// GrantGeneration identifies the stored sign-in across token renewals and Agent restarts.
	// The Console uses it to recognize a new sign-in even when ConnectedAt stays the same.
	GrantGeneration string `json:"grantGeneration,omitempty"`
	// PendingRegistration is the registration path of a sign-in started and not yet finished
	// (within its 10 minutes). The Console offers a DCR retry when it is "cimd" and the member
	// is not connected: an AS that rejects a CIMD client usually never redirects back.
	PendingRegistration string `json:"pendingRegistration,omitempty"`
	// Exchanging is true while a callback for this server has taken its pending record and not yet
	// returned (the token exchange and the store). The attempt has not failed then, though it is
	// no longer pending: the Console confirms a failure notice only when neither is set.
	Exchanging bool `json:"exchanging,omitempty"`
	// PreregisteredIssuers lists the authorization servers a client id was entered for (never
	// the id or secret themselves).
	PreregisteredIssuers []string `json:"preregisteredIssuers,omitempty"`
	// SetChange says why the state is needs_more_permission when it is not a server's challenge:
	// the grant was not made for this server as it is now (it joined a shared sign-in, moved to
	// another URL, or was given scopes the sign-in did not ask for). The missing scopes, if any,
	// are in StepUpScope.
	SetChange bool `json:"setChange,omitempty"`
	// SharedWith names the other servers one sign-in covers with this one (ADR 0146 decision 4):
	// signing in or disconnecting here does it for them too.
	SharedWith []string `json:"sharedWith,omitempty"`
	// LastRefusal is why the upstream last refused a call of this server with 403 (relay_refusal.go),
	// until a later call went through. A server can read connected and still be refused.
	LastRefusal *Refusal `json:"lastRefusal,omitempty"`
	// GrantGroup identifies the shared sign-in this server belongs to, so the Console can show one
	// panel for its members: equal for every definition of one tenant client that one sign-in
	// covers (or would cover, while none exists), absent for a server that signs in on its own.
	// It is a digest of the group key, which holds the client id; no token and no secret is in it.
	GrantGroup string `json:"grantGroup,omitempty"`
	// GroupLabel is the tenant's name for that group, set only when every enabled member of it
	// carries the same one (display only; see groupLabelOf).
	GroupLabel string `json:"groupLabel,omitempty"`
}

// OAuthStatusOf reads the status of serverID.
func OAuthStatusOf(serverID string) (OAuthStatus, error) {
	mark := attemptMark(serverID)
	data, reg, d, err := grantLoad(serverID)
	if err != nil {
		return OAuthStatus{}, err
	}
	st := OAuthStatus{ServerID: serverID, State: OAuthStateNotSignedIn}
	g := findGrantFor(data, d)
	if g != nil {
		sum := sha256.Sum256([]byte(grantGeneration(g)))
		st.GrantGeneration = hex.EncodeToString(sum[:16])
		st.SharedWith = sharedNames(reg, d, g)
		st.Issuer, st.Registration = g.Issuer, g.Registration
		st.Scopes = splitScopes(g.Scope)
		own := stepUpFor(g, d)
		st.ExpiresAt, st.ConnectedAt, st.StepUpScope = g.ExpiresAt, g.ConnectedAt, own
		res, serves := grantResource(g, d)
		// A member whose token was issued for the others, or has run out, and that cannot renew it
		// needs a sign-in.
		serves = serves && grantRenewableFor(g, res)
		missing := missingScopes(g, d)
		switch {
		case g.SignInAgain:
			st.State = OAuthStateSignInAgain
		case !serves || len(missing) > 0:
			st.State, st.SetChange = OAuthStateNeedsMoreOAu, true
			st.StepUpScope = unionScope(own, strings.Join(missing, " "))
		case own != "":
			st.State = OAuthStateNeedsMoreOAu
		default:
			st.State = OAuthStateConnected
		}
	}
	st.GrantGroup = statusGroup(data, reg, d, g)
	st.GroupLabel = groupLabelOf(reg, shownGroupKey(data, reg, d, g))
	st.LastRefusal = LastRefusal(serverID)
	// A scope a server's challenge named is the server's text: only names that can be vouched for are
	// published (the Console shows them and sends them back). The rest stays in the grant, and a
	// start adds the recorded step-up itself, so approving works without the names.
	st.StepUpScope = contextOf(serverID).publicScopes(st.StepUpScope)
	for _, c := range data.MCPOAuthClients {
		if c.Kind == OAuthRegPreregistered && c.ServerID == serverID {
			st.PreregisteredIssuers = append(st.PreregisteredIssuers, c.Issuer)
		}
	}
	sort.Strings(st.PreregisteredIssuers)
	pendingMu.Lock()
	for _, p := range pendingAuths {
		if p.serverID == serverID && oauthNow().Before(p.expires) {
			st.PendingRegistration = p.registration
		}
	}
	// A callback that took its record or returned while the store was read leaves this answer
	// between two states (the old grant and nothing in flight): it reads as still exchanging, and
	// the next read is consistent.
	st.Exchanging = exchanging[serverID] > 0 || attemptMoves[serverID] != mark
	pendingMu.Unlock()
	return st, nil
}

// SetPreregisteredClient stores (or, with an empty clientID, removes) the client id and secret
// the member entered for serverID at one authorization server.
func SetPreregisteredClient(serverID, issuer, clientID, clientSecret string) error {
	if _, ok := issuerUsable(issuer); !ok {
		return errors.New("invalid issuer")
	}
	if _, err := Get(serverID); err != nil {
		return err
	}
	return updateGrantSecrets(func(s *secrets.Data) error {
		kept := s.MCPOAuthClients[:0]
		for _, c := range s.MCPOAuthClients {
			// Removing one spelling must not let sign-in pick up the other as a fallback.
			if c.Kind == OAuthRegPreregistered && c.ServerID == serverID &&
				(c.Issuer == issuer || (clientID == "" && issuerEquivalent(c.Issuer, issuer))) {
				continue
			}
			kept = append(kept, c)
		}
		s.MCPOAuthClients = kept
		if clientID != "" {
			s.MCPOAuthClients = append(s.MCPOAuthClients, secrets.MCPOAuthClient{
				Issuer: issuer, ServerID: serverID, Kind: OAuthRegPreregistered,
				ClientID: clientID, ClientSecret: clientSecret, CreatedAt: oauthNow().Unix(),
			})
		}
		return nil
	})
}

// DisconnectResult says what Disconnect did.
type DisconnectResult struct {
	ServerID string `json:"serverId"`
	Issuer   string `json:"issuer,omitempty"`
	// HadGrant is false when there was nothing to remove.
	HadGrant bool `json:"hadGrant"`
	// Revoked is true when the authorization server confirmed the RFC 7009 revocation. The
	// local grant is deleted either way.
	Revoked bool `json:"revoked"`
}

// DisconnectOAuth revokes the grants serverID uses at the authorization server when it offers
// revocation, then deletes them locally whatever the answer. A shared grant ends for every server
// of its group: they hold the same tokens. A catalog-pinned tenant definition's grants are revoked
// only once the Control Plane confirms the pin is still the cached one; otherwise (moved, or no
// answer) they are deleted locally only, so nothing goes to an authorization server the pin left.
var disconnectSelected func() // test seam after selection, before taking the locks

func DisconnectOAuth(ctx context.Context, serverID string) (DisconnectResult, error) {
	return DisconnectOAuthIn(ctx, serverID, "")
}

// DisconnectOAuthIn is DisconnectOAuth for a caller that saw the server under the grant group
// whose status digest is wantGroup: when the server is in another group now, it refuses with 409
// grant_group_changed and removes nothing. Empty wantGroup: no check.
func DisconnectOAuthIn(ctx context.Context, serverID, wantGroup string) (res DisconnectResult, err error) {
	data, reg, d, lerr := grantLoad(serverID)
	if d.CatalogRef != nil {
		ctx = withCatalogNet(ctx) // the revocation goes to an endpoint a catalog entry led to
	}
	if lerr != nil {
		return DisconnectResult{ServerID: serverID}, lerr
	}
	confirmed := shownGroupKey(data, reg, d, findGrantFor(data, d))
	if e := groupMoved(wantGroup, groupDigest(confirmed)); e != nil {
		return DisconnectResult{ServerID: serverID}, e
	}
	// A catalog-pinned definition's grants are revoked only on the Control Plane's confirmation,
	// asked under the locks right before the revocation (disconnectWhere), that the pin is still
	// the cached one.
	var confirm func() bool
	if tenantPinned(d) {
		confirm = func() bool {
			cur, err := Get(serverID)
			if err != nil || !tenantPinned(cur) || cur.CatalogRef.PinGen != d.CatalogRef.PinGen {
				return false
			}
			_, err = catalogPinCheck(ctx, cur, false)
			return err == nil
		}
	}
	// What the upstream refused is kept only while the sign-in it concerned exists (memory only, never
	// stored): ending the sign-in forgets it for every server of a shared grant.
	// Only the refusals made with a sign-in that this disconnect removes: a member that moved to a
	// sign-in of its own keeps the refusal of that one.
	ended, gens := map[string]bool{serverID: true}, map[string]bool{}
	if g := findGrantFor(data, d); g != nil {
		gens[grantGeneration(g)] = true
		if g.Group != "" {
			for i := range data.MCPOAuth {
				if o := &data.MCPOAuth[i]; grantApplies(o, d) {
					gens[grantGeneration(o)] = true
				}
			}
			for _, o := range reg.Servers {
				if grantApplies(g, o) {
					ended[o.ID] = true
				}
			}
		}
	}
	defer func() {
		if err == nil {
			clearRefusalsOf(ended, gens)
		}
	}()
	// What the row shows is what goes: a server that signed in on its own (its set did not fit,
	// or a DCR retry) disconnects that sign-in only, and leaves its group's to the others.
	if g := findGrantFor(data, d); g != nil && g.Group == "" {
		// The group's grant, which this server used before signing in on its own, stays for the
		// others but no longer applies here: a disconnected server gets no bearer. Both changes are
		// one write under the group's lock, so no reader sees the own grant gone and the group's
		// still applying, and no shared sign-in completes in between.
		if disconnectSelected != nil {
			disconnectSelected()
		}
		return disconnectWhere(ctx, serverID, "", func(o *secrets.MCPOAuthGrant) bool {
			_, member := grantMember(o, serverID)
			return member && o.Group == "" && sameSignIn(o, g)
		}, disconnectOpt{confirmPin: confirm, holdGroup: grantGroup(d), requireMatch: func() (bool, error) {
			data, _, current, err := grantLoad(serverID)
			if err != nil {
				return false, err
			}
			return findGrantFor(data, current) != nil, nil
		}, also: func(s *secrets.Data) {
			for i := range s.MCPOAuth {
				if o := &s.MCPOAuth[i]; o.Group != "" && grantApplies(o, d) {
					o.Left = append(o.Left, serverID)
				}
			}
		}})
	}
	group := grantGroup(d)
	if wantGroup == "" {
		return disconnectWhere(ctx, serverID, group, func(g *secrets.MCPOAuthGrant) bool { return grantApplies(g, d) },
			disconnectOpt{confirmPin: confirm})
	}
	// A caller that named the group disconnects that group's grants and no others. The check above
	// ran before the locks; a sign-in of the server's own, or a tenant fetch that moved it, can
	// land in between, so it runs again with the locks held, before anything is touched.
	if disconnectSelected != nil {
		disconnectSelected()
	}
	return disconnectWhere(ctx, serverID, confirmed, func(g *secrets.MCPOAuthGrant) bool {
		return g.Group == confirmed && grantApplies(g, d)
	}, disconnectOpt{confirmPin: confirm, groupOnly: true, guard: func() error {
		data, reg, now, err := grantLoad(serverID)
		if err != nil {
			return err
		}
		if shownGroupKey(data, reg, now, findGrantFor(data, now)) != confirmed {
			return groupMoved(wantGroup, "")
		}
		return nil
	}})
}

// disconnectWhere revokes and deletes every stored grant match selects, under the sign-in locks of
// serverID and of group, so a sign-in completing now (with its own grant or the group's) either
// stores before this reads the grants (and is removed) or checks the definition after (and
// refuses). Each grant's own lock is held as well, so no renewal of it is in flight. The order is
// server, group, grants; nothing takes them the other way round.
//
// opt, when given, holds a group's sign-in lock without ending that group's sign-ins (holdGroup),
// and changes the store in the same write that deletes the grants (also).
func disconnectWhere(ctx context.Context, serverID, group string, match func(*secrets.MCPOAuthGrant) bool, opt ...disconnectOpt) (DisconnectResult, error) {
	var o disconnectOpt
	if len(opt) > 0 {
		o = opt[0]
	}
	smu := lockFor(serverLockKey(serverID))
	smu.Lock()
	defer smu.Unlock()
	if g := group; g != "" || o.holdGroup != "" {
		if g == "" {
			g = o.holdGroup
		}
		gmu := lockFor(signInLockKey(serverID, g))
		gmu.Lock()
		defer gmu.Unlock()
	}
	res := DisconnectResult{ServerID: serverID}
	if o.guard != nil {
		if err := o.guard(); err != nil {
			return res, err
		}
	}
	pick := func() []secrets.MCPOAuthGrant {
		data, err := secrets.Load()
		if err != nil {
			return nil
		}
		var out []secrets.MCPOAuthGrant
		for _, g := range data.MCPOAuth {
			if match(&g) {
				out = append(out, g)
			}
		}
		return out
	}
	found := pick()
	if len(found) == 0 && o.requireMatch != nil {
		changed, err := o.requireMatch()
		if err != nil {
			return res, err
		}
		if changed {
			return res, errors.New("mcp oauth: the sign-in changed while disconnecting")
		}
	}
	endSignIns := func() {
		if o.keepSignIns {
			return
		}
		if o.groupOnly {
			countEndGroup(group)
			dropPendingGroup(group)
			return
		}
		countEnd(serverID, group)
		dropPendingFor(serverID, group)
	}
	endSignIns()
	if len(found) == 0 {
		return res, nil
	}
	keys := make([]string, 0, len(found))
	for i := range found {
		keys = append(keys, grantKey(&found[i]))
	}
	unlock := lockAll(keys) // not while a refresh of these grants is in flight
	defer unlock()
	// Read again under the grants' locks: a renewal that finished meanwhile rotated the tokens.
	found = pick()
	if len(found) == 0 {
		if o.requireMatch != nil {
			changed, err := o.requireMatch()
			if err != nil {
				return res, err
			}
			if changed {
				return res, errors.New("mcp oauth: the sign-in changed while disconnecting")
			}
		}
		return res, nil
	}
	sort.SliceStable(found, func(i, j int) bool { return found[i].ConnectedAt > found[j].ConnectedAt })
	res.HadGrant, res.Issuer, res.Revoked = true, found[0].Issuer, true
	local := o.local || (o.confirmPin != nil && !o.confirmPin())
	for i := range found {
		g := &found[i]
		revoked := false
		// A renewal whose write failed holds the newest tokens in memory only: those are the
		// live ones to revoke.
		rk := rotationKey(g)
		rotatedMu.Lock()
		if r, ok := rotated[rk]; ok && r.oldRefresh == g.RefreshToken {
			applyRotation(g, r)
		}
		delete(rotated, rk)
		rotatedMu.Unlock()
		if g.RevocationEndpoint != "" && !local {
			token, hint := g.RefreshToken, "refresh_token"
			if token == "" {
				token, hint = g.AccessToken, "access_token"
			}
			if token != "" {
				rctx, cancel := context.WithTimeout(ctx, oauthHTTPTimeout)
				revoked = revokeTokenVia(rctx, *g, serverID, token, hint)
				cancel()
			}
		}
		res.Revoked = res.Revoked && revoked
	}
	// A sign-in still open in a browser tab must not bring the grant back after this.
	switch {
	case o.keepSignIns:
	case o.groupOnly:
		dropPendingGroup(group)
	default:
		dropPendingFor(serverID, group)
	}
	var removed []string
	err := updateGrantSecrets(func(s *secrets.Data) error {
		kept := s.MCPOAuth[:0]
		removed = removed[:0]
		for _, o := range s.MCPOAuth {
			if match(&o) {
				removed = append(removed, o.SignInID)
			} else {
				kept = append(kept, o)
			}
		}
		s.MCPOAuth = kept
		if o.also != nil {
			o.also(s)
		}
		return nil
	})
	if err == nil {
		forgetPinStores(removed)
	}
	return res, err
}

// revokeUnstored revokes, best effort, the tokens of a grant that is not going to be stored, so
// they do not stay live at the AS with nothing on this side able to end them.
func revokeUnstored(ctx context.Context, g secrets.MCPOAuthGrant) {
	token, hint := g.RefreshToken, "refresh_token"
	if token == "" {
		token, hint = g.AccessToken, "access_token"
	}
	if token == "" || (g.RevocationEndpoint == "" && g.TokenAuth != tokenAuthCP) {
		return
	}
	rctx, cancel := context.WithTimeout(ctx, oauthHTTPTimeout)
	defer cancel()
	revokeTokenVia(rctx, g, g.ServerID, token, hint)
}

var (
	endsMu sync.Mutex
	// ends counts the disconnects per sign-in lock key (a server's and a group's). A sign-in
	// records the counts when it starts and stores nothing if they moved: a callback already past
	// the pending map when the disconnect ran would otherwise bring the grant back.
	ends = map[string]uint64{}
)

// endCounts are the disconnect counts a sign-in of serverID (for group, when set) is bound to.
func endCounts(serverID, group string) [2]uint64 {
	endsMu.Lock()
	defer endsMu.Unlock()
	out := [2]uint64{ends[serverLockKey(serverID)]}
	if group != "" {
		out[1] = ends[signInLockKey(serverID, group)]
	}
	return out
}

func countEnd(serverID, group string) {
	endsMu.Lock()
	defer endsMu.Unlock()
	ends[serverLockKey(serverID)]++
	if group != "" {
		ends[signInLockKey(serverID, group)]++
	}
}

func countEndGroup(group string) {
	endsMu.Lock()
	defer endsMu.Unlock()
	ends[signInLockKey("", group)]++
}

// dropPendingGroup ends the sign-ins in flight for group, whichever server began them.
func dropPendingGroup(group string) {
	pendingMu.Lock()
	defer pendingMu.Unlock()
	for k, p := range pendingAuths {
		if p.group == group {
			delete(pendingAuths, k)
		}
	}
}

// dropPendingFor ends the sign-ins in flight for serverID, and for every server of group when it
// is not empty.
func dropPendingFor(serverID, group string) {
	pendingMu.Lock()
	defer pendingMu.Unlock()
	for k, p := range pendingAuths {
		if p.serverID == serverID || (group != "" && p.group == group) {
			delete(pendingAuths, k)
		}
	}
}

// revokeTokenVia revokes token. via is the server a confidential client's request names to the CP,
// which resolves the client from it: a definition that still has that client, which the one the
// grant was started from may no longer be.
func revokeTokenVia(ctx context.Context, g secrets.MCPOAuthGrant, via, token, hint string) bool {
	if g.TokenAuth == tokenAuthCP {
		return revokeTokenCP(ctx, via, g.Issuer, g.ClientID, token, hint)
	}
	if !endpointUsable(g.RevocationEndpoint) {
		return false
	}
	form := url.Values{"token": {token}, "token_type_hint": {hint}}
	switch g.TokenAuth {
	case "post":
		form.Set("client_id", g.ClientID)
		form.Set("client_secret", g.ClientSecret)
	case "basic":
	default:
		form.Set("client_id", g.ClientID)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, g.RevocationEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return false
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if g.TokenAuth == "basic" {
		req.SetBasicAuth(url.QueryEscape(g.ClientID), url.QueryEscape(g.ClientSecret)) // form-encoded, RFC 6749 §2.3.1
	}
	resp, err := oauthClient(ctx).Do(req)
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

// editDefs changes the definitions inside one store transaction: fn reads and edits the store as
// it is now, under its lock, so an edit can never write back a list read before another edit and
// undo it (an issuer confirmation, a URL change). The purge of a deleted server's sign-ins, the
// refusal records still waiting to be written and their reclaim happen in the same transaction.
// fn must not call anything that takes the store's lock itself (Get, Load, secrets.Load).
func editDefs(purge string, fn func(s *secrets.Data) error) error {
	return updateGrantSecrets(func(cur *secrets.Data) error {
		if err := fn(cur); err != nil {
			return err
		}
		if purge != "" {
			purgeOAuthLocked(cur, purge) // a deleted server must not leave its tokens behind
		}
		return nil
	})
}

// errNotStored: the id names no user row of the store (the caller then tells read-only from
// unknown, outside the transaction).
var errNotStored = errors.New("not a stored user definition")

// purgeOAuthLocked deletes every grant and pre-registered client of a server that is being deleted,
// locally only. The caller revokes first when it wants to.
func purgeOAuthLocked(s *secrets.Data, serverID string) {
	kept := s.MCPOAuth[:0]
	for _, g := range s.MCPOAuth {
		if g.ServerID != serverID {
			kept = append(kept, g)
		}
	}
	s.MCPOAuth = kept
	keptC := s.MCPOAuthClients[:0]
	for _, c := range s.MCPOAuthClients {
		if !(c.Kind == OAuthRegPreregistered && c.ServerID == serverID) {
			keptC = append(keptC, c)
		}
	}
	s.MCPOAuthClients = keptC
}

// peekGrantToken is the bearer the grant for serverID hands out right now, with the resource it
// was issued for and its sign-in generation, and nothing else: no renewal, no wait on the grant's
// lock, no mark on the grant. ok is false when no token is usable as it stands. A caller that
// must not disturb the sign-in (a side read next to a call) uses this instead of
// refreshGrantGen, whose renewal on a refusal can end a sign-in the call itself relies on.
func peekGrantToken(serverID string) (token, resource, gen string, ok bool) {
	epoch := refusalEpochNow()
	data, _, d, err := grantLoad(serverID)
	if err != nil {
		return "", "", "", false
	}
	g := findGrantFor(data, d)
	if g == nil || hasPendingRefusal(g, epoch) {
		return "", "", "", false
	}
	res, usable := usableToken(g, d, "")
	if !usable {
		return "", "", "", false
	}
	return g.AccessToken, res, grantGeneration(g), true
}
