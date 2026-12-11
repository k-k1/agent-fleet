package zabbixmcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

// zabbixClient is a read-only client of the Zabbix JSON-RPC API for the `mcp-run zabbix`
// server (#6132). It speaks the 5.0 / 5.2 dialect only: user.login takes `user` (renamed
// `username` in 5.4) and the session id travels as `auth` in the request body (6.4 moved it to
// a header). A server of another version is refused at the first call rather than half-served.
//
// Read-only is enforced here, in rpc, not by the Zabbix user's rights or by the tool layer:
// whatever a tool or a model asks for, a method outside zabbixMethodAllowed never leaves the
// process. The member is told to use a read-only Zabbix user too; this is the second lock.
type zabbixClient struct {
	endpoint string
	user     string
	password string
	http     *http.Client

	mu       sync.Mutex
	auth     string   // session id from user.login, "" while logged out
	verified bool     // apiinfo.version answered a supported version
	sids     []string // every session id issued, for redacting tool answers
	nextID   int
}

// zabbixReadMethodRe is the shape of every API method that only reads: `<object>.get`.
var zabbixReadMethodRe = regexp.MustCompile(`^[a-z]+\.get$`)

// zabbixSessionMethods are the only non-read methods rpc sends, and only the client itself
// calls them: they open and close the API session.
var zabbixSessionMethods = map[string]bool{"apiinfo.version": true, "user.login": true, "user.logout": true}

// zabbixMaxBody caps one API answer. An unbounded history.get could otherwise fill the
// memory of a shared, memory-constrained host.
const zabbixMaxBody = 16 << 20

var errZabbixMethodRefused = errors.New("only read methods (<object>.get) may be called")

// zabbixMethodReadOnly reports whether method may be sent on a caller's behalf.
func zabbixMethodReadOnly(method string) bool { return zabbixReadMethodRe.MatchString(method) }

func zabbixMethodAllowed(method string) bool {
	return zabbixMethodReadOnly(method) || zabbixSessionMethods[method]
}

// ZabbixFrontendURL normalizes what a member pasted into the frontend's base URL: the query
// and fragment are dropped (a page URL's, which would otherwise swallow the API file name or
// carry a token into the stored and displayed URL) and so is a trailing page such as
// zabbix.php or api_jsonrpc.php, so the API path is built on a directory.
//
// The result always ends in "/", and a path that ends in "/" is a directory whose last
// segment is never taken for a page. That keeps normalizing a stored base a no-op, even for a
// directory named like a page (/team.php/).
func ZabbixFrontendURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", err
	}
	u.RawQuery, u.Fragment, u.RawFragment, u.ForceQuery = "", "", "", false
	// Segments are cut on the escaped path: the decoded one turns %2F into a separator, which
	// a proxy may route to another instance.
	ep := u.EscapedPath()
	if !strings.HasSuffix(ep, "/") {
		segs := strings.Split(ep, "/")
		// The page test runs on the decoded segment (index%2Ephp is index.php).
		last, err := url.PathUnescape(segs[len(segs)-1])
		if err != nil {
			return "", err
		}
		if strings.HasSuffix(strings.ToLower(last), ".php") {
			segs = segs[:len(segs)-1]
		}
		ep = strings.Join(segs, "/") + "/"
	}
	if u.Path, err = url.PathUnescape(ep); err != nil {
		return "", err
	}
	u.RawPath = ep
	return u.String(), nil
}

// zabbixEndpoint appends the API file to a stored frontend base. It does not normalize again:
// the base was normalized when it was stored.
func zabbixEndpoint(base string) string {
	b := strings.TrimSpace(base)
	// A stored base ends in "/": the API file goes right after it, with the path kept as it
	// is (/api_jsonrpc.php/ stays a directory, // stays two separators).
	if strings.HasSuffix(b, "/") {
		return b + "api_jsonrpc.php"
	}
	if strings.HasSuffix(b, "/api_jsonrpc.php") {
		return b
	}
	return b + "/api_jsonrpc.php"
}

// zabbixLoginGrace is how long a login in flight may still finish after the server was told to
// stop. The logout after it has its own timeout (zabbix_run.go).
const zabbixLoginGrace = 3 * time.Second

// errZabbixRedirect stops a redirect: following one would resend the login body (the
// password) or the session id to wherever the frontend points, http or another host included.
var errZabbixRedirect = errors.New("redirect refused")

func newZabbixClient(url, user, password string) *zabbixClient {
	return &zabbixClient{
		endpoint: zabbixEndpoint(url),
		user:     user,
		password: password,
		http: &http.Client{
			Timeout: 60 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return errZabbixRedirect
			},
		},
	}
}

// zabbixAPIError is an error object the API answered with.
type zabbixAPIError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    string `json:"data"`
}

func (e *zabbixAPIError) Error() string {
	if e.Data != "" {
		return fmt.Sprintf("zabbix: %s %s", e.Message, e.Data)
	}
	return "zabbix: " + e.Message
}

// sessionLost reports whether the error means the session id is no longer valid, which a
// fresh login cures: Zabbix ends idle sessions, and an administrator can end any.
func (e *zabbixAPIError) sessionLost() bool {
	d := strings.ToLower(e.Data + " " + e.Message)
	return strings.Contains(d, "re-login") || strings.Contains(d, "not authorised") || strings.Contains(d, "not authorized")
}

// rpc sends one request. auth is "" for the methods that must go without it (apiinfo.version
// is refused with one). The caller holds mu.
func (c *zabbixClient) rpc(ctx context.Context, method string, params any, auth string) (json.RawMessage, error) {
	if !zabbixMethodAllowed(method) {
		return nil, fmt.Errorf("%s: %w", method, errZabbixMethodRefused)
	}
	c.nextID++
	req := map[string]any{"jsonrpc": "2.0", "method": method, "params": params, "id": c.nextID}
	if auth != "" {
		req["auth"] = auth
	}
	body, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	hr, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	hr.Header.Set("Content-Type", "application/json-rpc")
	res, err := c.http.Do(hr)
	if errors.Is(err, errZabbixRedirect) {
		return nil, fmt.Errorf("zabbix: %s answered with a redirect, which is not followed; enter the URL the frontend redirects to", c.endpoint)
	}
	if err != nil {
		return nil, fmt.Errorf("zabbix: %w", err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, zabbixMaxBody+1))
	if err != nil {
		return nil, fmt.Errorf("zabbix: read answer: %w", err)
	}
	if len(raw) > zabbixMaxBody {
		return nil, fmt.Errorf("zabbix: the answer to %s is larger than %d MiB; narrow the query or lower the limit", method, zabbixMaxBody>>20)
	}
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("zabbix: HTTP %d from %s", res.StatusCode, c.endpoint)
	}
	var out struct {
		Result json.RawMessage `json:"result"`
		Error  *zabbixAPIError `json:"error"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("zabbix: %s did not answer JSON-RPC (is the URL the Zabbix frontend?)", c.endpoint)
	}
	if out.Error != nil {
		return nil, out.Error
	}
	return out.Result, nil
}

// zabbixSupported reports whether this client speaks the server's dialect.
func zabbixSupported(version string) bool {
	return strings.HasPrefix(version, "5.0.") || strings.HasPrefix(version, "5.2.")
}

// login checks the version once, then opens a session. The caller holds mu.
func (c *zabbixClient) login(ctx context.Context) error {
	if !c.verified {
		raw, err := c.rpc(ctx, "apiinfo.version", []any{}, "")
		if err != nil {
			return err
		}
		var v string
		if err := json.Unmarshal(raw, &v); err != nil {
			return errors.New("zabbix: apiinfo.version did not answer a version string")
		}
		if !zabbixSupported(v) {
			return fmt.Errorf("zabbix: server version %s is not supported; this connection supports Zabbix 5.0 and 5.2", v)
		}
		c.verified = true
	}
	// The version check may have taken the time a stop arrived in: no login is sent after it.
	if err := ctx.Err(); err != nil {
		return err
	}
	// A login already sent is let finish for a short while after ctx ends: cancelled between
	// the server's commit and the answer, it would leave a live session nobody logs out.
	lctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), c.http.Timeout)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { time.AfterFunc(zabbixLoginGrace, cancel) })
	defer stop()
	raw, err := c.rpc(lctx, "user.login", map[string]string{"user": c.user, "password": c.password}, "")
	var ae *zabbixAPIError
	if errors.As(err, &ae) {
		// The API's own text is not passed on: a gateway in front of Zabbix may echo the
		// request, password included, and this text reaches the model.
		// The user name is left out too: quoted, it would not match a redaction of the same
		// text.
		return errors.New("zabbix: the login was refused (wrong user or password, a blocked or disabled user, or no API access for its group)")
	}
	if err != nil {
		return fmt.Errorf("zabbix: the login failed: %w", err)
	}
	var sid string
	if err := json.Unmarshal(raw, &sid); err != nil || sid == "" {
		return errors.New("zabbix: login answered no session id")
	}
	c.auth = sid
	c.sids = append(c.sids, sid)
	return nil
}

// Get calls a read method, logging in first when needed and once more when the session was
// lost since.
func (c *zabbixClient) Get(ctx context.Context, method string, params any) (json.RawMessage, error) {
	if !zabbixMethodReadOnly(method) {
		return nil, fmt.Errorf("%s: %w", method, errZabbixMethodRefused)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for attempt := 0; ; attempt++ {
		if c.auth == "" {
			// No new login once the server is stopping.
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if err := c.login(ctx); err != nil {
				return nil, err
			}
		}
		raw, err := c.rpc(ctx, method, params, c.auth)
		var ae *zabbixAPIError
		if err != nil && errors.As(err, &ae) && ae.sessionLost() {
			// Forget the dead id every time, not only on the first try: kept, it would be sent
			// first by the next call and again by logout.
			c.auth = ""
			if attempt == 0 {
				continue
			}
		}
		return raw, err
	}
}

// secrets returns the values a tool answer must never carry: the password and every session
// id issued so far.
func (c *zabbixClient) secrets() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string{c.password}, c.sids...)
}

// Logout ends the session, so idle sessions do not pile up in the Zabbix database for every
// conversation that used the server. Best effort. timeout starts once the lock is held, so a
// login still being collected (zabbixLoginGrace) does not eat into it.
func (c *zabbixClient) Logout(timeout time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.auth == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	_, _ = c.rpc(ctx, "user.logout", []any{}, c.auth)
	c.auth = ""
}
