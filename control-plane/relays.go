package main

// relays.go — the CP's relays to the Workspace Agent as one table (ADR 0124 Phase 2).
//
// A relay is one row in a relays_<domain>.go file: the route, whether a success is audited and
// with what target, and whether the CP signs it as the member's (member_origin.go). The mux
// registration, auditActionTarget and the signed-route maps are all derived from the rows, so a
// new relay is one line in one place.
//
// Relays that need a wrapper (restLoginFlow, the held stream proxy, a CP handler that forwards
// after its own checks) are registered by hand in routes.go; their row is marked wrapped and only
// declares the audit and the signing.

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/assistfacts"
	"github.com/k-k1/agent-fleet/control-plane/internal/mcpcatalog"
	"github.com/k-k1/agent-fleet/control-plane/internal/mcpsignin"
	"github.com/k-k1/agent-fleet/control-plane/internal/mcpsrv"
)

// relaySigning is whether the CP marks a relayed request as the member's (ADR 0113).
type relaySigning uint8

const (
	unsigned relaySigning = iota
	// signBody buffers the body and signs it.
	signBody
	// signHash spools a multipart upload too large to buffer and signs its hash.
	signHash
)

// relayAudit classifies a relayed request as an auditable change (M1 audit, docs/log/20 §A /
// §E.1). ok=false records nothing. The target is taken from the URL only (path value or query),
// never the request body, so no secret is read (docs §A.6).
type relayAudit func(r *http.Request) (action, target string, ok bool)

// relayOutcome reports from a 2xx answer's body whether the call did the change its row audits.
// An answer it cannot read, or one larger than the proxy buffers, counts as no.
type relayOutcome func(body []byte) bool

// relayAnswerAudit takes an audit's target and detail from the Agent's 2xx answer, for a change
// whose URL does not say what it was about. It reads only fields the Agent puts there for the
// audit, and keeps each only in its expected shape.
type relayAnswerAudit func(body []byte) (target, detail string)

// agentRelay is one CP route forwarded to the Workspace Agent with /api stripped.
type agentRelay struct {
	route string     // "METHOD /api/path", exactly as registered and as in testdata/routes.golden
	audit relayAudit // nil: a success is not audited
	// auditIf, when set, holds the audit until the Agent's 2xx answer says the call changed
	// something: a sign-in step is polled until it is done, and a pending answer is a 200 too.
	auditIf relayOutcome
	// auditAnswer, when set, holds the audit until the Agent's 2xx answer and replaces the row's
	// target and detail with what it reads there.
	auditAnswer relayAnswerAudit
	// auditReceipt deduplicates a committed action when the Agent replays its answer.
	auditReceipt bool
	// auditAnswerBudget can extend a detached answer for a longer Agent operation.
	auditAnswerBudget time.Duration
	sign              relaySigning // the method and path must be literal: signing looks the request path up
	// passive: sent by the Console on its own and not by a press, so it is no activity that keeps the
	// workspace running, like a background GET, and it creates no
	// workspace and is refused unless one is running.
	passive bool
	wrapped bool // registered by hand in routes.go; the row only declares audit and signing
}

// relayTables is every relay table. A table missing here is neither registered nor consulted.
var relayTables = [][]agentRelay{
	sessionRelays, chatRelays, assistantRelays, imagegenRelays, memoRelays, repoRelays,
	settingsRelays, memoryRelays, connectionRelays,
}

// registerAgentRelays registers every row that is not wrapped on the plain relay.
func registerAgentRelays(mux *http.ServeMux, cfg config) {
	proxy := newAgentProxyAPI(cfg.mgr)
	rest := proxy.withResolved(proxy.rest)
	// restLoginFlow for its check: while a deployment rolls, two Agent processes can answer, and the
	// later write of the two would take back what the other recorded.
	passive := proxy.withExisting(proxy.restLoginFlow)
	for _, table := range relayTables {
		for _, rl := range table {
			if rl.passive {
				mux.HandleFunc(rl.route, passive)
			} else if !rl.wrapped {
				mux.HandleFunc(rl.route, rest)
			}
		}
	}
}

// relayIndex is the rows by route. relayMatcher holds the same patterns, to find the row of a
// request that no mux has served (a unit test's hand-built request carries no Pattern).
var relayIndex, relayMatcher = indexRelays()

func indexRelays() (map[string]agentRelay, *http.ServeMux) {
	index := map[string]agentRelay{}
	matcher := http.NewServeMux()
	for _, table := range relayTables {
		for _, rl := range table {
			if _, dup := index[rl.route]; dup {
				panic("relay listed twice: " + rl.route)
			}
			index[rl.route] = rl
			matcher.HandleFunc(rl.route, func(http.ResponseWriter, *http.Request) {})
		}
	}
	return index, matcher
}

// relayFor is the row r was routed to. The method must match the row's own: a GET pattern also
// serves HEAD, which no row declares.
func relayFor(r *http.Request) (agentRelay, bool) {
	pattern := r.Pattern
	if pattern == "" {
		_, pattern = relayMatcher.Handler(r)
	}
	rl, ok := relayIndex[pattern]
	if !ok {
		return agentRelay{}, false
	}
	method, _, _ := strings.Cut(rl.route, " ")
	return rl, method == r.Method
}

// auditActionTarget classifies a proxied request as an auditable CHANGE operation by its relay
// row. Read-only and other non-mutating calls return ok=false.
func auditActionTarget(r *http.Request) (action, target string, ok bool) {
	rl, found := relayFor(r)
	if !found || rl.audit == nil {
		return "", "", false
	}
	return rl.audit(r)
}

// auditGated reports whether r's row holds its audit until the answer says it stored something.
func auditGated(r *http.Request) relayOutcome {
	rl, found := relayFor(r)
	if !found {
		return nil
	}
	return rl.auditIf
}

// auditKeepsAnswer holds the Agent round trip across a browser disconnect.
func auditKeepsAnswer(r *http.Request) bool {
	rl, found := relayFor(r)
	return found && rl.detachedBudget() > 0
}

func (rl agentRelay) detachedBudget() time.Duration {
	if rl.auditAnswer == nil && !rl.auditReceipt {
		return 0
	}
	if rl.auditAnswerBudget > 0 {
		return rl.auditAnswerBudget
	}
	return detachedAnswerBudget
}

var auditReceiptID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

func auditReceiptFromAnswer(body []byte) string {
	var out struct {
		Receipt string `json:"audit_receipt"`
	}
	if json.Unmarshal(body, &out) != nil || !auditReceiptID.MatchString(out.Receipt) {
		return ""
	}
	return out.Receipt
}

// signedRelayRoutes are the routes signed as the member's, and the hashed subset of them, keyed
// by "METHOD path" as memberOriginRoute looks a request up.
func signedRelayRoutes() (signed, hashed map[string]bool) {
	signed, hashed = map[string]bool{}, map[string]bool{}
	for _, table := range relayTables {
		for _, rl := range table {
			switch rl.sign {
			case signHash:
				hashed[rl.route] = true
				signed[rl.route] = true
			case signBody:
				signed[rl.route] = true
			}
		}
	}
	return signed, hashed
}

// --- audit targets ---------------------------------------------------------------

// auditAs records action with the target target gives (none when nil).
func auditAs(action string, target func(*http.Request) string) relayAudit {
	return func(r *http.Request) (string, string, bool) {
		if target == nil {
			return action, "", true
		}
		return action, target(r), true
	}
}

// auditByName records action with the {name} path value (a repository or session) as the
// target, and nothing when the request carries no name.
func auditByName(action string) relayAudit {
	return func(r *http.Request) (string, string, bool) {
		name := r.PathValue("name")
		return action, name, name != ""
	}
}

// query is the target taken verbatim from one query parameter.
func query(key string) func(*http.Request) string {
	return func(r *http.Request) string { return r.URL.Query().Get(key) }
}

// queryShaped is a query hint the Console repeats for the audit, kept only when keep accepts its
// shape: the Agent never reads it, so anything else is recorded as an empty target.
func queryShaped(key string, keep func(string) string) func(*http.Request) string {
	return func(r *http.Request) string { return keep(r.URL.Query().Get(key)) }
}

// auditConnection records a credential write under the connection's name; target (nil: none)
// names what the write is about, from the URL only.
func auditConnection(kind, verb string, target func(*http.Request) string) relayAudit {
	return auditAs("connection."+kind+"."+verb, target)
}

var (
	// auditHostRe is a git host with an optional port: no userinfo, path or query can pass.
	auditHostRe = regexp.MustCompile(`^[A-Za-z0-9.-]{1,253}(:[0-9]{1,5})?$`)
	// spaceFolderRe is the shape of a space's folder name (spacex.ValidFolder's alphabet and its 48-character limit).
	spaceFolderRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,47}$`)
	// workProjectIDRe is the shape of a project's id (projectx.newID).
	workProjectIDRe = regexp.MustCompile(`^prj_[0-9a-f]{16}$`)
	// auditEnvNameRe is the Agent's own shape for a provider key's environment variable name.
	auditEnvNameRe = regexp.MustCompile(`^[A-Z][A-Z0-9_]{1,63}$`)
	// auditOpsConnIDRe is the Agent's own shape for the id of one of several ops connections
	// (secrets.ValidOpsConnID).
	auditOpsConnIDRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)
)

// pathShaped is one path value, kept only when it matches re: anything else is recorded as an
// empty target, never as given.
func pathShaped(key string, re *regexp.Regexp) func(*http.Request) string {
	return func(r *http.Request) string {
		if v := r.PathValue(key); re.MatchString(v) {
			return v
		}
		return ""
	}
}

// workProjectWritten reads the id of the project (ADR 0158) from the Agent's answer to a write.
func workProjectWritten(body []byte) (target, detail string) {
	var out struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(body, &out) == nil && workProjectIDRe.MatchString(out.ID) {
		target = out.ID
	}
	return target, ""
}

// projectSessionResumed reads which session of a paused project was started from the Agent's answer.
func projectSessionResumed(body []byte) (target, detail string) {
	var out struct {
		Session string `json:"session"`
	}
	if json.Unmarshal(body, &out) == nil && auditSessionNameRe.MatchString(out.Session) {
		target = out.Session
	}
	return target, ""
}

// conversationResetTyped: a reset is a change only when the request typed the command, not when it
// asked or was refused.
func conversationResetTyped(body []byte) bool {
	var out struct {
		Typed bool `json:"typed"`
	}
	return json.Unmarshal(body, &out) == nil && out.Typed
}

// auditMCPServer records a change to an MCP server registered under the id in the URL (the
// body carries env and header values, which are never read).
func auditMCPServer(verb string) relayAudit {
	return auditAs("mcp.server."+verb, pathShaped("id", mcpsignin.ServerIDRe))
}

var (
	// mcpToolNameRe is an MCP tool name (the specification's 1-128 characters of letters,
	// digits, '_', '-', '.', and '/' some servers use as a namespace).
	mcpToolNameRe = regexp.MustCompile(`^[A-Za-z0-9_./-]{1,128}$`)
	// auditSessionNameRe is the Agent's session slug (session.ValidName).
	auditSessionNameRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,40}$`)
)

// catalogIssuerConfirmed reads the Agent's answer to an issuer confirmation: the definition's id
// as the target, the issuer it recorded as the detail, by host and hash only
// (mcpcatalog.AuditIssuer). A field out of shape is left out.
func catalogIssuerConfirmed(body []byte) (target, detail string) {
	var out struct {
		ID         string `json:"id"`
		CatalogRef *struct {
			Issuer string `json:"issuer"`
		} `json:"catalogRef"`
	}
	if json.Unmarshal(body, &out) != nil {
		return "", "unknown"
	}
	if mcpsignin.ServerIDRe.MatchString(out.ID) {
		target = out.ID
	}
	detail = "issuer=unknown"
	if r := out.CatalogRef; r != nil && catalogIssuerRe.MatchString(r.Issuer) {
		detail = mcpcatalog.AuditIssuer(r.Issuer)
	}
	return target, detail
}

// catalogIssuerRe is an issuer fit for an audit row: an https URL of bounded length, no spaces or
// control characters.
var catalogIssuerRe = regexp.MustCompile(`^https://[!-~]{1,400}$`)

// assistantAnswered names the session a press on an option answered, and says when it is not known
// whether the answer arrived. The words of the question and the answer stay out of the audit.
func assistantAnswered(body []byte) (target, detail string) {
	var out struct {
		Session string `json:"session"`
		State   string `json:"state"`
	}
	if json.Unmarshal(body, &out) != nil || !assistfacts.SessionName.MatchString(out.Session) {
		return "", "assistant"
	}
	if out.State != "sent" {
		return out.Session, "assistant (outcome unknown)"
	}
	return out.Session, "assistant"
}

// assistantStarted names the session a press on the Assistant's "Start" made.
func assistantStarted(body []byte) (target, detail string) {
	var out struct {
		Session string `json:"session"`
	}
	if json.Unmarshal(body, &out) != nil || !assistfacts.SessionName.MatchString(out.Session) {
		return "", "assistant"
	}
	return out.Session, "assistant"
}

// elicitationAnswered reads the Agent's answer to a held MCP call's confirmation: the target is
// "<server id> <tool>", the detail the member's choice ("accept" or "decline") and the session
// the call came from. Never the call's arguments or the choices themselves: the Agent does not
// return them. A field out of shape is left out, never recorded as given.
func elicitationAnswered(body []byte) (target, detail string) {
	var out struct {
		ServerID string `json:"serverId"`
		Tool     string `json:"tool"`
		Session  string `json:"session"`
		Action   string `json:"action"`
		Post     *struct {
			Team    string `json:"team"`
			Channel string `json:"channel"`
			Root    string `json:"root"`
			Files   int    `json:"files"`
		} `json:"post"`
	}
	if json.Unmarshal(body, &out) != nil {
		// A half-read answer is not evidence of the choice.
		return "", "unknown"
	}
	server, tool := "", ""
	if mcpsignin.ServerIDRe.MatchString(out.ServerID) {
		server = out.ServerID
	}
	if mcpToolNameRe.MatchString(out.Tool) {
		tool = out.Tool
	}
	if server != "" || tool != "" {
		target = strings.TrimSpace(server + " " + tool)
	}
	switch out.Action {
	case "accept", "decline":
		detail = out.Action
	default:
		detail = "unknown"
	}
	if auditSessionNameRe.MatchString(out.Session) {
		detail += " session=" + out.Session
	}
	// Where a Teams post goes (ADR 0154 decision 6).
	if p := out.Post; p != nil {
		for _, f := range [][2]string{{"team", p.Team}, {"channel", p.Channel}, {"root", p.Root}} {
			if teamsPlaceRe.MatchString(f[1]) {
				detail += " " + f[0] + "=" + f[1]
			}
		}
		if p.Files > 0 {
			detail += " files=" + strconv.Itoa(p.Files)
		}
	}
	return target, detail
}

// teamsPlaceRe fits the ids of a Teams team, channel and message.
var teamsPlaceRe = regexp.MustCompile(`^[A-Za-z0-9:@._-]{1,250}$`)

// storedSignin reads a sign-in step's answer: the Agent says {"stored": true} only for the call
// that consumed a live flow. "connected" alone is not enough: an already-signed-in workspace
// answers it to every poll, with or without a flow, and a pending or failed poll says false.
func storedSignin(body []byte) bool {
	var out struct {
		Stored bool `json:"stored"`
	}
	return json.Unmarshal(body, &out) == nil && out.Stored
}

// removedAny reads a worktree-output answer: true only when it lists at least one removed
// directory, so a dry run or a refusal leaves no "deleted" record.
func removedAny(body []byte) bool {
	var out struct {
		Removed []json.RawMessage `json:"removed"`
	}
	return json.Unmarshal(body, &out) == nil && len(out.Removed) > 0
}

// auditFSFilePut records a file save under the path fsFilePut checked and put in the context;
// without one nothing is recorded.
func auditFSFilePut(r *http.Request) (string, string, bool) {
	target, ok := r.Context().Value(fsPutAuditTargetContextKey{}).(string)
	return "fs.file.put", target, ok && target != ""
}

func auditFSRename(r *http.Request) (string, string, bool) {
	q := r.URL.Query()
	return "fs.rename", q.Get("from") + " → " + q.Get("to"), true
}

// auditRepoJobCancel names the import job by the id in the URL alone.
func auditRepoJobCancel(r *http.Request) (string, string, bool) {
	return "repo.job.cancel", strings.TrimPrefix(r.URL.Path, "/api/repo-jobs/"), true
}

// auditAutoSync records the member's part in what the Agent memory switch does by itself: the
// action, and the direction of a wake.
func auditAutoSync(r *http.Request) (string, string, bool) {
	q := r.URL.Query()
	return "memory.auto_sync", auditAutoSyncHint(q.Get("action"), q.Get("to")), true
}

// auditAWSLogin classifies the af-aws-exec Console login by its path, as gcpLoginAudit does for
// Google Cloud: a profile row's press or log-out names the profile, a request's press or cancel
// names the request id with the Console's profile hint. The code never passes through here.
func auditAWSLogin(r *http.Request) (string, string, bool) {
	p := r.URL.Path
	name := r.PathValue("name")
	switch {
	case strings.HasPrefix(p, "/api/aws-login/profiles/") && strings.HasSuffix(p, "/logout"):
		return "aws.logout", "profile: " + name, true
	case strings.HasPrefix(p, "/api/aws-login/profiles/") && strings.HasSuffix(p, "/start"):
		// Matched before the request form, which would take "profiles" for an id.
		return "aws.login.start", "profile: " + name, true
	case strings.HasPrefix(p, "/api/aws-login/") && strings.HasSuffix(p, "/start"):
		return "aws.login.start", awsLoginAuditTarget(p, r.URL.Query()), true
	case strings.HasPrefix(p, "/api/aws-login/") && strings.HasSuffix(p, "/cancel"):
		return "aws.login.cancel", awsLoginAuditTarget(p, r.URL.Query()), true
	}
	return "", "", false
}

// auditAWSConfirm records the member's answer to a "confirm before use" request (ADR 0126
// decision 5). The id is from the path; the profile and the session are only the Console's
// hints (the Agent decides from the id alone), so they are labelled as such.
func auditAWSConfirm(r *http.Request) (string, string, bool) {
	p, q := r.URL.Path, r.URL.Query()
	id, verb, _ := strings.Cut(strings.TrimPrefix(p, "/api/aws-confirm/"), "/")
	switch verb {
	case "approve", "deny":
		return "aws.use." + verb, id + " (profile hint: " + q.Get("profile") + ", session hint: " + q.Get("session") + ")", true
	}
	return "", "", false
}

// awsLoginAuditTarget names an AWS login request by its id, with the profile hint the
// Console sends.
func awsLoginAuditTarget(p string, q url.Values) string {
	id, _, _ := strings.Cut(strings.TrimPrefix(p, "/api/aws-login/"), "/")
	return id + " (profile hint: " + q.Get("profile") + ")"
}

// auditGCPLogin is gcpLoginAudit (ADR 0107 decision 3) on the request's own path and query.
func auditGCPLogin(r *http.Request) (string, string, bool) {
	return gcpLoginAudit(r, r.URL.Path, r.URL.Query())
}

var (
	auditArchiveIDRe = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,80}$`)
	auditBranchRe    = regexp.MustCompile(`^[A-Za-z0-9._/@+-]{1,200}$`)
	auditDaysRe      = regexp.MustCompile(`^[0-9]{1,5}$`)
)

// auditArchiveByID records a cleanup-archive operation under the archive id in the URL; an id of
// an unexpected shape is recorded as an empty target, never as given.
func auditArchiveByID(action string) relayAudit {
	return func(r *http.Request) (string, string, bool) {
		id := r.PathValue("id")
		if !auditArchiveIDRe.MatchString(id) {
			id = ""
		}
		return action, id, true
	}
}

// auditArchivePurgeOld records the bulk purge by the age threshold alone (digits only).
func auditArchivePurgeOld(r *http.Request) (string, string, bool) {
	days := r.URL.Query().Get("older_than_days")
	if !auditDaysRe.MatchString(days) {
		return "cleanup.archive.purge_old", "", true
	}
	return "cleanup.archive.purge_old", "older_than_days: " + days, true
}

// auditRepoBranchDelete records a branch removal as "<repo>: <branch>"; the branch comes from the
// query and is kept only when it is ref-shaped.
func auditRepoBranchDelete(r *http.Request) (string, string, bool) {
	name := r.PathValue("name")
	if name == "" {
		return "", "", false
	}
	q := r.URL.Query()
	target := name
	if b := q.Get("branch"); auditBranchRe.MatchString(b) {
		target = name + ": " + b
	}
	// The Agent also deletes the branch on origin for these two spellings, a far wider reach.
	if rm := q.Get("remote"); rm == "1" || rm == "true" {
		target += " (remote)"
	}
	return "repo.branch.delete", target, true
}

// auditSessionStart records a relaunch; fresh=1 starts a new conversation and sets the old one aside.
func auditSessionStart(r *http.Request) (string, string, bool) {
	name := r.PathValue("name")
	if r.URL.Query().Get("fresh") == "1" {
		name += " (fresh)"
	}
	return "session.start", name, r.PathValue("name") != ""
}

// codeMCPWatchDisabled is the refusal of a registration that marks an MCP server as a watch
// source while the tenant has not allowed it. The Console resolves it through err.<code>.
const codeMCPWatchDisabled = "mcp_watch_disabled"

// maxMCPBody bounds the registration body the gate reads.
const maxMCPBody = 1 << 20

// gateMCPWatch refuses a registration (POST /api/mcp-servers, PUT /api/mcp-servers/{id}) whose
// targets.watch is true while the member's tenant has the watch-sources switch off (ADR 0133 §8).
// A body that does not mark the server as a source, or does not parse, passes through unchanged:
// the Agent validates the rest, and enforces the switch itself. A switch that cannot be read is
// off.
func (cfg config) gateMCPWatch(next http.HandlerFunc) func(http.ResponseWriter, *http.Request, *resolved) {
	return func(w http.ResponseWriter, r *http.Request, res *resolved) {
		// Only the first value of the body decides, as on the Agent; the rest is forwarded as it came.
		prefix, err := io.ReadAll(io.LimitReader(r.Body, maxMCPBody+1))
		if err != nil {
			writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_request", "could not read the request body"})
			return
		}
		r.Body = struct {
			io.Reader
			io.Closer
		}{io.MultiReader(bytes.NewReader(prefix), r.Body), r.Body}
		watch, ok := mcpsrv.SetsWatchTarget(prefix)
		if !ok && len(prefix) > maxMCPBody {
			// A value that does not end within the limit cannot be judged: refused rather than passed.
			writeAPIErr(w, &apiError{http.StatusRequestEntityTooLarge, "payload_too_large", "the registration is too large"})
			return
		}
		if watch {
			on, err := cfg.mgr.store.GetTenantWatchSources(r.Context(), res.mv.TenantID)
			if err != nil || !on {
				writeAPIErr(w, &apiError{http.StatusForbidden, codeMCPWatchDisabled, "your tenant has not allowed MCP servers as watch sources"})
				return
			}
		}
		next(w, r)
	}
}
