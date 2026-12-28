package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/jirax"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
)

// Jira connection (docs/log/80 P1) — the second source of the work item inbox.
//
// Atlassian Cloud's REST v3 authenticates with HTTP Basic over
// "<account email>:<API token>", so BOTH fields are credentials and both stay in the
// container's encrypted store, exactly like the git tokens. The CP never sees them: it
// hands queries down and gets non-secret rows back (ADR 0061).
//
// Why the connection serves both the rail's list and the `jira` CLI's login, yet the list
// is fetched over REST here rather than by shelling out to `jira`: this process is the
// credential helper behind the CLI, so calling it would be a round trip through ourselves,
// and the unattended refresh must not depend on the CLI's output format (see internal/workitems/workitems.go).
// The two are complements — this connection feeds the list, the CLI reads the body in-session.

// jiraStatus reports whether a Jira connection is stored — never the token. Site and
// the resolved account name are echoed so the card can say WHICH Jira and WHO.
func jiraStatus(s *secrets.Data) map[string]any {
	if !jirax.Connected(s.Jira) {
		return map[string]any{"connected": false}
	}
	c := s.Jira
	kind := c.AuthKind
	if kind == "" {
		kind = "token"
	}
	m := map[string]any{"connected": true, "site": c.Site, "authKind": kind}
	if kind == "token" {
		m["email"] = c.Email
	}
	if c.Account != "" {
		m["account"] = c.Account
	}
	// Report the sites even when there is only one: "you may choose" and "there is one
	// choice" are different, and without the former the user never learns they can switch.
	if len(c.Sites) > 0 {
		sites := make([]map[string]any, 0, len(c.Sites))
		for _, st := range uniqueJiraSites(c.Sites) {
			sites = append(sites, map[string]any{"cloudId": st.CloudID, "url": st.URL, "name": st.Name})
		}
		m["sites"] = sites
		m["cloudId"] = c.CloudID
	}
	if v := jirax.SoftwareScopes(c); v != "" {
		m["softwareScopes"] = v
	}
	if v := jirax.ConfluenceScopes(c); v != "" {
		m["confluenceScopes"] = v
	}
	return m
}

// uniqueJiraSites collapses the stored per-product rows (Jira, Confluence) to one per cloud id,
// in first-seen order. Atlassian documents neither row order nor that every product's row carries
// the site's base URL, and the chosen row's URL becomes JiraCreds.Site (browse links), so a row
// whose URL has a path (a Confluence "/wiki" address) never beats a base-URL row. The stored rows
// stay as they are: siteScopes unions their scopes.
func uniqueJiraSites(rows []secrets.JiraSite) []secrets.JiraSite {
	var out []secrets.JiraSite
	at := map[string]int{}
	for _, st := range rows {
		i, ok := at[st.CloudID]
		if !ok {
			at[st.CloudID] = len(out)
			out = append(out, st)
		} else if hasURLPath(out[i].URL) && !hasURLPath(st.URL) {
			out[i] = st
		}
	}
	return out
}

func hasURLPath(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && strings.Trim(u.Path, "/") != ""
}

type jiraConnReq struct {
	Site  string `json:"site"`
	Email string `json:"email"`
	Token string `json:"token"`
}

// normalizeJiraSite trims a pasted site URL to "https://host" — people paste the URL
// they were looking at (".../jira/software/projects/PROJ/boards/1"), and every request
// we build appends its own path.
func normalizeJiraSite(raw string) (string, error) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return "", fmt.Errorf("site is required")
	}
	if !strings.Contains(v, "://") {
		v = "https://" + v
	}
	u, err := url.Parse(v)
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("site must be a URL like https://example.atlassian.net")
	}
	if u.Scheme != "https" {
		// Over http the Basic credentials (email + token) travel in the clear, and the
		// peer is Atlassian Cloud, so there is no reason to accept anything but https.
		return "", fmt.Errorf("site must use https")
	}
	return u.Scheme + "://" + u.Host, nil
}

// handlePutJiraConn stores the connection — but only after Jira accepts it.
//
// The credentials are verified against GET /rest/api/3/myself before saving. Three
// fields (site / email / token) are three chances to typo, and without this check the
// first sign of a bad paste is an error on a rail row minutes later, which reads as
// "the feature is broken" rather than "the token is wrong".
func handlePutJiraConn(w http.ResponseWriter, r *http.Request) {
	var req jiraConnReq
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	site, err := normalizeJiraSite(req.Site)
	if err != nil {
		httpx.WriteErr(w, http.StatusBadRequest, errCodeConnJiraFields, err.Error())
		return
	}
	email := strings.TrimSpace(req.Email)
	token := strings.TrimSpace(req.Token)
	if email == "" || token == "" {
		httpx.WriteErr(w, http.StatusBadRequest, errCodeConnJiraFields, "enter the account email and an API token")
		return
	}
	creds := &secrets.JiraCreds{Site: site, Email: email, Token: token}
	account, err := jiraAccount(creds)
	if err != nil {
		httpx.WriteErr(w, http.StatusBadRequest, errCodeConnJiraRejected, err.Error())
		return
	}
	creds.Account = account
	storeJiraConn(w, func(s *secrets.Data) error { s.Jira = creds; return nil })
}

// storeJiraConn applies a deliberate change to the Jira connection under the store lock and
// answers with the resulting status. A Load ... Save pair would let Save's rotated-token
// guard take the change for a stale snapshot whenever another write lands in between.
func storeJiraConn(w http.ResponseWriter, fn func(*secrets.Data) error) {
	var out *secrets.Data
	err := secrets.Update(func(s *secrets.Data) error {
		if err := fn(s); err != nil {
			return err
		}
		out = s
		return nil
	})
	if errors.Is(err, errJiraSiteGone) {
		httpx.WriteErr(w, http.StatusConflict, "conflict", err.Error())
		return
	}
	if err != nil {
		httpx.WriteErr(w, http.StatusInternalServerError, "store_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, jiraStatus(out))
}

// errJiraSiteGone means the OAuth connection or the chosen site disappeared between the
// read and the write (a disconnect or reconnect meanwhile).
var errJiraSiteGone = errors.New("the Jira connection changed meanwhile; pick the site again")

// handleJiraOAuthStore — PUT /connections/jira/oauth, called by the CP at the end of the
// code grant (control-plane/internal/connectsrv). The CP forwards the tokens and forgets them; everything
// that turns them into a usable connection happens here, where the token is allowed to
// live.
//
// Resolving the sites is part of storing. A 3LO token addresses a site by cloud id, so
// a connection without one cannot make a single API call — saving the tokens and
// resolving later would leave a card that says "connected" next to a rail that 401s.
func handleJiraOAuthStore(w http.ResponseWriter, r *http.Request) {
	var req struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int64  `json:"expires_in"`
	}
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.AccessToken) == "" {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_request", "access_token is required")
		return
	}
	exp := req.ExpiresIn
	if exp <= 0 {
		exp = 3600
	}
	c := &secrets.JiraCreds{
		AuthKind: "oauth", AccessToken: req.AccessToken, RefreshToken: req.RefreshToken,
		Expiry: time.Now().Unix() + exp,
	}
	sites, err := jirax.AccessibleSites(c)
	if err != nil {
		httpx.WriteErr(w, http.StatusBadGateway, errCodeConnJiraRejected, err.Error())
		return
	}
	if len(sites) == 0 {
		// The authorization succeeded yet covers no site: either the app is missing
		// scopes or the account belongs to no Jira site. Neither is fixed by connecting
		// again, so say that instead of storing a connection.
		httpx.WriteErr(w, http.StatusBadGateway, errCodeConnJiraRejected,
			"the authorization covers no Jira site (check the app's scopes and the account's site access)")
		return
	}
	c.Sites = sites
	first := uniqueJiraSites(sites)[0]
	c.CloudID = first.CloudID
	c.Site = first.URL
	if me, err := jiraMyself(c); err == nil {
		c.Account, c.Login = me.DisplayName, me.EmailAddress
	}
	storeJiraConn(w, func(s *secrets.Data) error { s.Jira = c; return nil })
}

// handlePutJiraSite — PUT /connections/jira/site {cloudId}. One authorization can cover
// several Jira sites and only the member knows which one holds their work, so the choice
// is theirs rather than "whichever came first".
func handlePutJiraSite(w http.ResponseWriter, r *http.Request) {
	var req struct {
		CloudID string `json:"cloudId"`
	}
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	s, err := secrets.Load()
	if err != nil {
		httpx.WriteErr(w, http.StatusInternalServerError, "store_failed", err.Error())
		return
	}
	if s.Jira == nil || s.Jira.AuthKind != "oauth" {
		httpx.WriteErr(w, http.StatusBadRequest, "not_connected", "Jira is not connected with OAuth")
		return
	}
	want := strings.TrimSpace(req.CloudID)
	for _, st := range uniqueJiraSites(s.Jira.Sites) {
		if st.CloudID != want {
			continue
		}
		// The display name can differ per site (another tenant's Jira is another persona).
		// Asked on a copy and outside the store lock: it is a network call, and the store
		// must stay writable for a renewal meanwhile.
		probe := *s.Jira
		probe.CloudID, probe.Site = st.CloudID, st.URL
		me, merr := jiraMyself(&probe)
		storeJiraConn(w, func(d *secrets.Data) error {
			if d.Jira == nil || d.Jira.AuthKind != "oauth" {
				return errJiraSiteGone
			}
			// The row is read again from the store: a reconnect meanwhile may have dropped the
			// site or changed its URL.
			url, ok := jiraSiteURL(d.Jira, st.CloudID)
			if !ok {
				return errJiraSiteGone
			}
			d.Jira.CloudID, d.Jira.Site = st.CloudID, url
			if merr == nil {
				d.Jira.Account, d.Jira.Login = me.DisplayName, me.EmailAddress
			}
			return nil
		})
		return
	}
	httpx.WriteErr(w, http.StatusBadRequest, "bad_request", "that site is not in this authorization")
}

func jiraSiteURL(c *secrets.JiraCreds, cloudID string) (string, bool) {
	for _, st := range uniqueJiraSites(c.Sites) {
		if st.CloudID == cloudID {
			return st.URL, true
		}
	}
	return "", false
}

func handleDeleteJiraConn(w http.ResponseWriter, r *http.Request) {
	if err := secrets.Update(func(s *secrets.Data) error { s.Jira = nil; return nil }); err != nil {
		httpx.WriteErr(w, http.StatusInternalServerError, "store_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"disconnected": "jira"})
}

// jiraAccount returns the display name behind the credentials (GET /rest/api/3/myself),
// and is what makes "connect" mean "these credentials work".
func jiraAccount(c *secrets.JiraCreds) (string, error) {
	me, err := jiraMyself(c)
	return me.DisplayName, err
}

type jiraMe struct {
	DisplayName  string `json:"displayName"`
	EmailAddress string `json:"emailAddress"`
}

// jiraMyself is GET /rest/api/3/myself, with its errors phrased for the connection card.
func jiraMyself(c *secrets.JiraCreds) (jiraMe, error) {
	var me jiraMe
	body, status, err := jirax.Request(c, "GET", jirax.APIBase(c)+"/rest/api/3/myself", nil)
	if err != nil {
		return me, fmt.Errorf("could not reach %s", jirax.APIBase(c))
	}
	switch {
	case status == http.StatusOK:
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		if c.AuthKind != "oauth" {
			// Scoped tokens only work through api.atlassian.com, which this path does not use.
			return me, fmt.Errorf("Jira rejected the credentials. If this is a token made with \"Create API token with scopes\", create a classic one with \"Create API token\" instead")
		}
		return me, fmt.Errorf("Jira rejected the credentials")
	case status == http.StatusNotFound:
		// A 404 usually means the host exists but is not a Jira, or the URL is wrong.
		return me, fmt.Errorf("no Jira REST API at %s", jirax.APIBase(c))
	default:
		return me, fmt.Errorf("Jira answered %d", status)
	}
	if json.Unmarshal(body, &me) != nil {
		return jiraMe{}, fmt.Errorf("unexpected answer from %s", jirax.APIBase(c))
	}
	return me, nil
}
