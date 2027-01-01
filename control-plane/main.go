// Command control-plane is the Phase 1 MVP Control Plane: it serves the static
// Console, drives the per-user Workspace via the local Docker Runtime adapter,
// and proxies REST + the terminal WebSocket through to the Workspace Agent.
// The dev shape is single-user with authentication bypassed; see docs/11-phase1-plan.md.
package main

import (
	"bufio"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"github.com/k-k1/agent-fleet/control-plane/internal/memosrv"
	"github.com/k-k1/agent-fleet/control-plane/internal/routepolicysrv"
	"github.com/k-k1/agent-fleet/control-plane/internal/sshsrv"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/adminnotice"
	"github.com/k-k1/agent-fleet/control-plane/internal/auth"
	"github.com/k-k1/agent-fleet/control-plane/internal/datalayout"
	"github.com/k-k1/agent-fleet/control-plane/internal/egresssrv"
	"github.com/k-k1/agent-fleet/control-plane/internal/envx"
	"github.com/k-k1/agent-fleet/control-plane/internal/gitfsck"
	"github.com/k-k1/agent-fleet/control-plane/internal/githubapp"
	"github.com/k-k1/agent-fleet/control-plane/internal/identitycheck"
	"github.com/k-k1/agent-fleet/control-plane/internal/mcpcatalogsrv"
	"github.com/k-k1/agent-fleet/control-plane/internal/pushsrv"
	"github.com/k-k1/agent-fleet/control-plane/internal/runtime"
	"github.com/k-k1/agent-fleet/control-plane/internal/schedlimit"
	"github.com/k-k1/agent-fleet/control-plane/internal/schedsrv"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
	"github.com/k-k1/agent-fleet/control-plane/internal/writegate"
	"github.com/k-k1/agent-fleet/control-plane/internal/wslistener"
)

// buildVersion is stamped by the release pipeline via
// `-ldflags "-X main.buildVersion=<v>"` (docs/log/35 §35.6.1); dev builds stay "dev".
// Surfaced in the startup log and GET /api/version (authenticated).
var buildVersion = "dev"

type config struct {
	addr       string
	consoleDir string
	mgr        *manager
	// The git providers' OAuth apps are NOT here. Since docs/log/71 they are per-tenant
	// rows read from the database at the moment a member presses "connect"
	// (tenant_git_oauth.go); BITBUCKET_OAUTH_KEY/SECRET and the workspace's
	// GITHUB_OAUTH_CLIENT_ID are not read at all, not even as a fallback.
	publicBaseURL string // external base, e.g. https://host (for redirect_uri)
	// CP-native OIDC login (AUTH=oauth) — replaces oauth2-proxy. See oauth.go /
	// oauth_oidc.go. Google keeps its historical env names and is one instance of
	// the generic OIDC client (docs/log/61 §61.6).
	googleClientID     string
	googleClientSecret string
	cookieSecret       []byte        // HMAC key for the signed session cookie
	cookieSecure       bool          // Secure flag (true behind https Funnel)
	sessionTTL         time.Duration // session cookie lifetime
	legacyCookieUntil  time.Time     // with cookiePurposeKeys on: end of the window unlabelled cookies still verify
	cookiePurposeKeys  bool          // AF_COOKIE_PURPOSE_KEYS: issue per-purpose labelled cookies (oauth.go)
	allowEmails        map[string]bool
	allowDomains       map[string]bool // allowed email domains (lowercased, no leading @)
	allowEmailsFile    string          // emails.txt-style allowlist, read live per callback
	// Enabled login providers, in login-page display order, plus the id lookup the
	// callback resolves state against. Built by buildLoginProviders/setProviders.
	providers    []auth.LoginProvider
	providerByID map[string]auth.LoginProvider
	autostart    bool // P3-9: on-demand start of a stopped workspace on intentful access
	// Egress observation (docs/log/20 M2, log-only). egressToken authenticates the
	// forward proxy's POST /internal/egress; egressDedup collapses would-block audit
	// rows to one per (day, host). Both empty/nil unless egress is configured.
	egressToken string
	egressDedup *egresssrv.AuditDedup
	// egressProxyAddr mirrors AF_EGRESS_PROXY_ADDR: set = workspace containers are
	// actually routed through the forward proxy. The member-facing check reports it as
	// `configured` so the Console only warns about unreachable MCP hosts on deployments
	// where egress really is constrained (docs/log/48 §9).
	egressProxyAddr string
	// egressInfra mirrors AF_EGRESS_INFRA_CIDRS: the stack's own source ranges, which egress
	// attribution reports as infrastructure (ADR 0122, addendum 2026-10-24).
	egressInfra []netip.Prefix
	// egressEventRetention mirrors AF_EGRESS_EVENT_RETENTION_DAYS: how long raw egress events
	// and the address intervals that attribute them are kept (internal/egresssrv/purge.go). 0 = forever.
	egressEventRetention time.Duration
	// TTS read-aloud (docs/log/24 + ADR0013): base URL of the VOICEVOX engine the CP calls
	// directly. In dev the CP runs on the host and reaches docker's published
	// 127.0.0.1:50021; on AWS the fixed ECS + Cloud Map DNS name is injected (Phase 2).
	voicevoxURL string
	// previewDomain mirrors manager.previewDomain (AF_PREVIEW_DOMAIN) — the parent of
	// the per-start preview subdomains (docs/log/81). Empty = host-mode preview is off.
	previewDomain string
	// Per-deployment favicon/PWA colour and app-name label (brand.go): AF_BRAND_* as the
	// boot value, the Admin modal's stored choice on top of it. nil = the assets ship
	// exactly as built.
	brand *brandResolver
	// engineReg is set by buildMux once registerEngineRoutes has built it, so
	// registerEventsRoutes (called right after) can wire the SAME registry into the `engines`
	// SSE stream (ADR 0084 decision 1) instead of building a second one. nil on every request
	// this field is read from BEFORE that assignment — there are none; buildMux orders the two
	// calls for exactly this reason.
	engineReg *engineRegistry
	// mcpCatalog is the MCP catalog (ADR 0150), nil when AF_MCP_CATALOG turns it off, and
	// mcpCatalogChecker its daily status check, run by main and woken by the routes.
	mcpCatalog        mcpcatalogsrv.Catalog
	mcpCatalogChecker *mcpcatalogsrv.Checker
	// mcpCatalogFeatured is the featured list (ADR 0150 decision 4), run by main: the daily fetch
	// of mcporigin's shortlist and the tenants' automatic apply. nil, and not run, with the
	// catalog off.
	mcpCatalogFeatured *mcpcatalogsrv.Featured
}

func main() {
	// Subcommand: `control-plane egress-proxy` runs the log-only forward proxy
	// (docs/log/20 M2) instead of the CP server, reusing this same image/binary.
	if len(os.Args) > 1 && os.Args[1] == "egress-proxy" {
		egresssrv.RunProxy()
		return
	}
	// Subcommand: `control-plane egress-agent` runs the agent on the egress gateway (ADR
	// 0122 decision 4, internal/egressagent): Squid's policy files from the CP, and Squid's
	// log shipped to the CP from a file offset.
	if len(os.Args) > 1 && os.Args[1] == "egress-agent" {
		egresssrv.RunAgent()
		return
	}
	// Subcommand: `control-plane egress-relay` hands the gateway's intercepted port 443 to
	// Squid as explicit CONNECTs (internal/egressagent.Relay).
	if len(os.Args) > 1 && os.Args[1] == "egress-relay" {
		egresssrv.RunRelay()
		return
	}
	// Subcommand: `control-plane drawio-preseed` fills the stencil cache ahead of
	// time (docs/log/65 §65.5.5). It runs where the cache lives and reuses the embedded
	// manifest, so it cannot drift from what the server will verify against.
	if len(os.Args) > 1 && os.Args[1] == "drawio-preseed" {
		runDrawioPreseed(os.Args[2:])
		return
	}
	// Subcommand: `control-plane efs-home-op` is the inside of the stack's home-ops task on
	// Fargate (internal/runtime/home_task.go): Recreate, Clean home and Destroy on an EFS
	// home the CP itself cannot mount. It reuses this image so the keep-list is the CP's own.
	if len(os.Args) > 1 && os.Args[1] == "efs-home-op" {
		runEFSHomeOp()
		return
	}
	// Subcommand: `control-plane rewrap-keys [--dry-run]` re-seals the values stored before the
	// switch to the KMS custodian (rewrap_keys.go). It reads the CP's own environment.
	if len(os.Args) > 1 && os.Args[1] == "rewrap-keys" {
		runRewrapKeys(os.Args[2:])
		return
	}
	// Subcommand: `control-plane advance-bridge-epochs [--yes]` invalidates every bridge token
	// once (bridge_epoch_cmd.go).
	if len(os.Args) > 1 && os.Args[1] == "advance-bridge-epochs" {
		runAdvanceBridgeEpochs(os.Args[2:])
		return
	}
	// Subcommand: `control-plane home-dek-status` counts the homes on their own credential-store
	// key (home_dek_status.go). Read-only.
	if len(os.Args) > 1 && os.Args[1] == "home-dek-status" {
		runHomeDEKStatus(os.Args[2:])
		return
	}
	// Subcommand: `control-plane identity-email-check` lists multi-tenant identities whose
	// address may not have come from the person's own login (internal/identitycheck). Read-only.
	if len(os.Args) > 1 && os.Args[1] == "identity-email-check" {
		st, where, err := openRewrapStore()
		if err != nil {
			log.Printf("identity-email-check: open the metadata store: %v", err)
			os.Exit(2)
		}
		log.Printf("identity-email-check: %s", where)
		rc := identitycheck.Print(context.Background(), st, os.Stdout, sanitizeUser)
		st.Close()
		os.Exit(rc)
	}

	// Subcommand: `control-plane suspend-teams-permissions` is the step after restoring the
	// database outside deploy/compose/restore.sh (teams_permission.go).
	if len(os.Args) > 1 && os.Args[1] == "suspend-teams-permissions" {
		runSuspendTeamsPermissions()
		return
	}

	portBase, _ := strconv.Atoi(envx.Or("WS_AGENT_PORT", "7700"))
	mgr := &manager{
		rts:         map[string]cachedRT{},
		image:       envx.Or("WS_IMAGE", "agent-fleet/workspace:m3"),
		dataRoot:    envx.Or("WS_DATA", "/tmp/af-data"),
		agentHost:   envx.Or("WS_AGENT_HOST", "127.0.0.1"),
		memory:      envx.Or("WS_MEMORY", "1g"),
		memMaxBytes: mustMemBytes(os.Getenv("AF_MAX_WORKSPACE_MEM")), // 0 = no extra hard ceiling
		cpuMaxUnits: envx.Ceiling("AF_MAX_WORKSPACE_CPU", defaultMaxWorkspaceCPUUnits),
		diskMaxGB:   envx.Ceiling("AF_MAX_WORKSPACE_DISK_GB", defaultMaxWorkspaceDiskGB),

		sessionCmd:  os.Getenv("WS_SESSION_CMD"),        // empty => claude
		extraEnv:    envx.SplitCSV(os.Getenv("WS_ENV")), // KEY=VAL,KEY=VAL -> container -e
		portBase:    portBase,
		devUser:     envx.Or("DEV_USER", "dev"),
		emailHeader: envx.Or("AUTH_EMAIL_HEADER", "X-Forwarded-Email"),
		// P3-2: provisioning policy + deployment super-admins.
		provisionMode: envx.Or("AF_PROVISION", "auto"), // auto | invite
		superAdmins:   envx.EmailSet(os.Getenv("SUPER_ADMIN_EMAILS")),
		// P3-9: live activity tracking for idle-stop.
		conns: newConnRegistry(),
	}
	// dev (fixed id, no auth) | proxy (oauth2-proxy header) | oauth (CP-native login); no default (#3485).
	var authErr error
	if mgr.authMode, authErr = auth.ResolveMode(os.Getenv("AUTH"), envx.Or("AF_RUNTIME", "local"),
		os.Getenv(auth.AllowInsecureDevAuthEnv), os.Getenv("PUBLIC_BASE_URL")); authErr != nil {
		log.Fatalf("auth mode: %v", authErr)
	}
	// The operator's credential ceiling (ADR 0138 D9c): an unparsable value stops the start.
	if err := routepolicysrv.LoadCeiling(); err != nil {
		log.Fatalf("route policy: %v", err)
	}
	// Recorded only once this process is about to serve (recordThenServe below): a background
	// loop's policy read must not record it earlier.
	releaseCeiling := routepolicysrv.HoldCeiling()
	// GITHUB_OAUTH_CLIENT_ID is deliberately NOT injected into the workspace any more
	// (docs/log/71 §71.5). The GitHub device flow moved into the CP, where the app can be
	// read per tenant from the database; container env is fixed at container start and
	// is implemented once per runtime, so a per-tenant value delivered that way would
	// have needed all four runtimes plumbed and a workspace restart to take effect. The
	// env var still exists for GitHub SIGN-IN (oauth_github.go) — a different feature.
	// Deployment master key for at-rest credential encryption (A3). Per-user
	// subkeys are derived from its SHA-256 and injected as AF_SECRET_KEY. Unset
	// => no encryption (dev: Agent stores secrets as plaintext JSON).
	if err := checkTokenSignVersion(); err != nil {
		log.Fatalf("token signing version: %v", err)
	}
	if mk := os.Getenv("AF_MASTER_KEY"); mk != "" {
		mgr.master32 = masterDigest(mk)
	}
	// Envelope key custodian (ADR 0005): local by default, KMS on AWS. A misconfigured
	// kms stops the CP here rather than starting one that cannot open what it stored.
	{
		kind := envx.Or("AF_KEY_CUSTODIAN", "local")
		c, err := newKeyCustodian(context.Background(), kind, mgr.master32, os.Getenv)
		if err != nil {
			log.Fatalf("key custodian: %v", err)
		}
		if c != nil {
			mgr.custodian = c
			log.Printf("key custodian: %s", kind)
		}
		random, err := homeDEKModeRandom(os.Getenv("AF_WORKSPACE_DEK"), kind)
		if err != nil {
			log.Fatalf("workspace DEK: %v", err)
		}
		mgr.homeDEKRandom = random && c != nil
		if mgr.homeDEKRandom {
			log.Printf("workspace DEK: random per home")
		}
	}
	if mgr.plaintextSecrets() {
		log.Printf(plaintextSecretsLog, mgr.authMode)
	}
	weakMaster, weakCookie := weakKeyChecks(mgr.authMode, os.Getenv("AF_MASTER_KEY"), os.Getenv("AF_COOKIE_SECRET"))
	if err := weakKeyRefusal(mgr.authMode, weakMaster, weakCookie); err != nil {
		log.Fatalf("deployment keys: %v", err)
	}

	// MetadataStore (P3-1, docs/13): SQLite is the source of truth for the
	// tenant/user/workspace records. Migrate, ensure the default tenant, then
	// backfill existing on-disk users so the live deployment is wrapped as the
	// default tenant without recreating containers.
	// Postgres (AF_DATABASE_URL) is the RDS backend for a redeployable ECS CP whose
	// state must outlive task replacement (P3-7 stage 3a); SQLite is the on-prem default.
	dbPath := envx.Or("AF_DB", filepath.Join(mgr.dataRoot, datalayout.DBFile))
	var st *store.SQL
	var err error
	if dburl := store.PGURLFromEnv(); dburl != "" {
		if st, err = store.OpenPostgres(dburl); err != nil {
			log.Fatalf("open postgres: %v", err)
		}
		log.Printf("metadata store: postgres")
	} else {
		// Create the DB's parent directory so a bare first start works: with WS_DATA not
		// yet created (a plain container, or a native first run) sqlite cannot create the
		// file and the CP dies on the spot. A real deployment mounts that directory, which
		// is why it never surfaces there (docs/log/35 P1).
		if mkerr := os.MkdirAll(filepath.Dir(dbPath), 0o755); mkerr != nil {
			log.Printf("WARN: create db dir %s: %v", filepath.Dir(dbPath), mkerr)
		}
		if st, err = store.OpenSQLite(dbPath); err != nil {
			log.Fatalf("open db %s: %v", dbPath, err)
		}
	}
	ctx := context.Background()
	if err := st.Migrate(ctx); err != nil {
		log.Fatalf("db migrate: %v", err)
	}
	if err := suspendTeamsAfterRestore(ctx, st, mgr.dataRoot); err != nil {
		log.Fatalf("suspend the permissions of a restored database: %v", err)
	}
	reconcileSSMSignIns(ctx, st)
	mgr.store = st
	mgr.push = pushsrv.New(st)
	mgr.initGitDataGuard()
	logOrphanGitRepos(ctx, st, mgr.dataRoot)
	if len(mgr.master32) > 0 && mgr.custodian != nil {
		mgr.plaintextSealed.init(st)
		if n := mgr.plaintextSealed.count(); n > 0 {
			log.Printf(plaintextSealedLog, n)
		}
	}
	mgr.tenantLogin = newTenantLoginCache(st)
	// Tenant-defined login providers (docs/log/61 §61.11). Unlike the env providers built
	// below, this set is read from the database on demand, so approving a subsidiary's
	// IdP needs no restart (decision 29).
	mgr.tenantIdP = auth.NewTenantIdPRegistry(st, mgr.openTenantSecret)
	if dt, err := st.EnsureDefaultTenant(ctx); err != nil {
		log.Fatalf("ensure default tenant: %v", err)
	} else {
		mgr.defaultTenantID = dt.ID // used by rootedDataDir to detect flat paths
	}
	// SUPER_ADMIN_EMAILS is the single source of truth for the deployment role,
	// and this is where removing somebody from it takes effect (docs/log/61 §61.10.7 +
	// ADR0043 decision 24). UpsertIdentity only ever upgrades, on purpose — it is called
	// with roleHint="" from addMembership / cleanHome / stopWorkspace, so demoting
	// there would strip an operator the moment anyone added a member. And a
	// login-time sync would never reach the case that matters: the person who left
	// does not log in again. A startup pass lines up exactly with the documented
	// handover, which is "edit the env, restart CP".
	if demoted, err := st.DemoteSuperAdmins(ctx, superAdminEmailList()); err != nil {
		log.Printf("WARNING: super_admin sync: %v", err)
	} else if len(demoted) > 0 {
		log.Printf("super_admin revoked (not in SUPER_ADMIN_EMAILS): %s", strings.Join(demoted, ", "))
	}
	if err := mgr.backfill(ctx); err != nil {
		log.Printf("backfill warning: %v", err)
	}
	if _, _, err := schedlimit.ReleaseHeld(ctx, st, time.Now().UTC(), schedsrv.RetryWindow, nil); err != nil {
		log.Printf("WARNING: release held usage-limit resumes: %v", err)
	}

	// docs/log/20 M2 (egress, log-only): when a forward-proxy address is configured, route
	// every workspace container's HTTP(S) egress through it by injecting proxy env.
	// DEFAULT OFF — nothing changes unless AF_EGRESS_PROXY_ADDR is set. Must run BEFORE
	// the runtime factory below, which snapshots mgr.extraEnv by value. Attribution is
	// coarse in this first cut (shared env, no per-workspace identity; docs/log/20 §D.3).
	egressProxyAddr := os.Getenv("AF_EGRESS_PROXY_ADDR")
	if addr := egressProxyAddr; addr != "" {
		pu := "http://" + addr
		mgr.egressProxyEnv = []string{
			"http_proxy=" + pu, "https_proxy=" + pu, "HTTP_PROXY=" + pu, "HTTPS_PROXY=" + pu,
			"no_proxy=localhost,127.0.0.1,::1", "NO_PROXY=localhost,127.0.0.1,::1"}
		mgr.extraEnv = append(mgr.extraEnv, mgr.egressProxyEnv...)
		log.Printf("egress: routing workspace egress through proxy %s (log-only)", addr)
	}

	// Runtime port adapter (docs/09, P3-7): pick the deployment profile. Default
	// "local" (Docker Engine / compose, the on-prem target); "ecs" selects the AWS
	// adapter. Built here — after extraEnv/store/defaultTenantID are finalized —
	// because the docker factory captures those template fields by value.
	rtProfile := envx.Or("AF_RUNTIME", "local")
	rtFactory, err := newRuntimeFactory(rtProfile, mgr)
	if err != nil {
		log.Fatalf("runtime factory: %v", err)
	}
	mgr.rtFactory = rtFactory
	startDockerEgressFence(ctx, rtProfile)
	mgr.nativeRuntime = rtProfile == "native" || rtProfile == "wsl"
	if mgr.authDevInsecure() {
		log.Print(authDevLog)
	}
	if mgr.efsBackupMissing = efsBackupMissing(rtProfile, os.Getenv("AF_EFS_BACKUP")); mgr.efsBackupMissing {
		log.Print(efsBackupMissingLog)
	}

	publicBaseURL := os.Getenv("PUBLIC_BASE_URL")
	cookiePurposeKeys := cookiePurposeKeysFromEnv()
	if cookiePurposeKeys {
		log.Print("cookies: per-purpose keys on")
	} else {
		log.Print("cookies: single-key format (AF_COOKIE_PURPOSE_KEYS=0 opt-out; it goes away in a later release, https://agent-fleet.org/docs/operate/secure/deployment-keys/)")
	}
	// Internal git provider: the clone host workspaces authenticate against is the
	// public base's host (Caddy TLS terminus). Recorded on the manager so each
	// workspace start injects a token for it (docs/reference/internal-git-provider).
	mgr.internalGitHost = internalGitCredentialHost(publicBaseURL)
	// Where workspaces reach the CP by an internal address instead (ADR 0106 decision 8).
	mgr.internalBaseURL = strings.TrimRight(strings.TrimSpace(os.Getenv("AF_CP_INTERNAL_URL")), "/")
	if u, err := url.Parse(publicBaseURL); err == nil {
		wsAllowedOriginHost = u.Host // WS origin allowlist (checkWSOrigin)
	}
	// Full public base (scheme+host) for the in-container memo bridge (AF_CP_BASE_URL).
	mgr.publicBaseURL = strings.TrimRight(publicBaseURL, "/")
	// Whether SSH is served is settled here, ahead of every reconciler and request.
	mgr.ssh().InitServed(mgr.publicBaseURL)
	if _, refused := egresssrv.CPHosts(mgr.workspaceFacingURLs()...); len(refused) > 0 && egressProxyAddr != "" {
		log.Printf("WARNING: egress: %v not admitted as the CP's own host (not http(s), not one exact host, or an IPv6 literal): in enforce, workspaces cannot reach the CP there", refused)
	}
	// docs/log/81: the parent of the preview subdomains (e.g. pv.example.com). A leading
	// "." and upper case are normalised away so it can be compared — reading a slightly
	// mistyped setting charitably beats having the whole feature go dead.
	mgr.githubBuiltinOff = githubapp.BuiltinOff(os.Getenv("AF_GITHUB_BUILTIN_APPS"))
	mgr.previewDomain = strings.ToLower(strings.Trim(strings.TrimSpace(os.Getenv("AF_PREVIEW_DOMAIN")), "."))
	mgr.devIdPEnvOff = !envBool("AF_DEV_IDP", true)
	mgr.memoRepoSettings = envBool("AF_MEMO_QUEUE_REPO_SETTINGS", true)
	cfg := config{
		addr:          envx.Or("CP_ADDR", ":8080"),
		consoleDir:    envx.Or("CONSOLE_DIR", "./console"),
		publicBaseURL: publicBaseURL,
		mgr:           mgr,
		// CP-native OIDC login (AUTH=oauth). Google's env names are unchanged.
		googleClientID:     os.Getenv("GOOGLE_OAUTH_CLIENT_ID"),
		googleClientSecret: os.Getenv("GOOGLE_OAUTH_CLIENT_SECRET"),
		cookieSecret:       decodeKey(os.Getenv("AF_COOKIE_SECRET")),
		cookieSecure:       strings.HasPrefix(publicBaseURL, "https"),
		sessionTTL:         envx.DurationOr(os.Getenv("AF_SESSION_TTL"), 168*time.Hour),
		cookiePurposeKeys:  cookiePurposeKeys,
		legacyCookieUntil:  time.Now().Add(max(envx.DurationOr(os.Getenv("AF_SESSION_TTL"), 168*time.Hour), previewSessionTTL)),
		allowEmails:        envx.EmailSet(os.Getenv("AF_OAUTH_ALLOWED_EMAILS")),
		allowDomains:       envx.DomainSet(os.Getenv("AF_OAUTH_ALLOWED_DOMAINS")),
		allowEmailsFile:    os.Getenv("AF_OAUTH_ALLOWED_EMAILS_FILE"),
		// P3-9 auto-start (scale-to-zero counterpart): default on; AF_AUTOSTART=0
		// disables it so a stopped workspace only starts on an explicit start click.
		autostart: envBool("AF_AUTOSTART", true),
		// docs/log/20 M2 egress ingestion auth + audit dedup (empty token => endpoint 401s).
		egressToken: os.Getenv("AF_EGRESS_TOKEN"),
		egressDedup: &egresssrv.AuditDedup{},
		// Whether containers are actually routed through the proxy (docs/log/48 §9).
		egressProxyAddr:      egressProxyAddr,
		egressInfra:          egresssrv.ParseInfraCIDRs(os.Getenv("AF_EGRESS_INFRA_CIDRS")),
		egressEventRetention: egresssrv.ParseRetention(os.Getenv("AF_EGRESS_EVENT_RETENTION_DAYS")),
		// docs/log/24 TTS: the default is dev's docker-published endpoint (host loopback).
		voicevoxURL: envx.Or("AF_VOICEVOX_URL", "http://127.0.0.1:50021"),
		// docs/log/81: the parent of the preview subdomains. Empty = host-mode preview is
		// off — it cannot work without wildcard DNS and a wildcard certificate — and only
		// the path-based route remains.
		previewDomain: mgr.previewDomain,
		// brand.go: tells two deployments of the same image apart in a tab strip and on a
		// home screen. AF_BRAND_* is the boot value; the Admin modal's choice lives in
		// deployment_setting and wins over it, so this is a resolver, not a fixed value.
		brand: newBrandResolver(newBrandConfig(os.Getenv("AF_BRAND_COLOR"), os.Getenv("AF_BRAND_LABEL")), mgr.store),
	}

	mgr.brand = cfg.brand
	cfg.mcpCatalog = mcpcatalogsrv.FromEnv()
	cfg.mcpCatalogChecker = mcpcatalogsrv.NewChecker(mgr.store, cfg.mcpCatalog)
	go cfg.mcpCatalogChecker.Run(context.Background())
	cfg.mcpCatalogFeatured = mcpcatalogsrv.NewFeaturedFromEnv(mgr.store, cfg.mcpCatalog)
	// Outbound: one GET of mcporigin's /v0/shortlist.json a day per deployment (an hour after a
	// failure), and Registry reads of the versions a new publication lists. AF_MCP_CATALOG=off or
	// AF_MCP_CATALOG_FEATURED=off makes it nil, and Run returns at once.
	go cfg.mcpCatalogFeatured.Run(context.Background())

	// Tells tenant administrators before the client secret of an integration app (#6966) or of a
	// sign-in method (#7002) expires.
	go adminnotice.WatchOAuthSecrets(context.Background(), mgr.store)

	// P3-9 idle-stop (docs/log/19): a background reaper halts idle claude sessions
	// (tier 1) and stops cold workspaces (tier 2).
	//
	// The deployment defaults are ON — 1h for a session, 2h for the workspace. They used
	// to be 0 (off), which read as "safe by default" and was not: a workspace nobody had
	// touched since the night before was still running the next morning, and on the EC2
	// pool that also pins an m7i.large, because a slot only sleeps once its task is gone
	// (measured on a real deployment, 9.4h — docs/log/64 §64.26). Nothing is lost when they
	// fire: a halted claude session is resumable, and a stopped workspace restarts on the
	// next visit.
	//
	// A tenant admin overrides either one in the tenant's limits, INCLUDING "0" to turn
	// it off for that tenant (idleTimeout), and a deployment sets its own default in env.
	// AF_IDLE_SWEEP_INTERVAL=0 disables the reaper entirely — see intervalOff, which is
	// what makes that true (measured: it was not).
	// Presence grace (docs/log/75 P3): how much longer a terminal with no keystrokes still
	// counts as somebody being there. 0 disables it, i.e. back to "an open socket is
	// presence". Not per-tenant, because this is a constant about human attention rather
	// than a billing policy — how long until a stop actually happens is still
	// ws_idle_timeout. Resolved outside the if below: presence means the same thing on a
	// deployment where the reaper does not run.
	// Upper bound on one stretch of background work holding a Workspace awake (#2338); "0"
	// turns the bound off, hence intervalOff. Read outside the reaper block because the usage
	// sampler classifies rows by it too.
	bgDef := intervalOff(os.Getenv("AF_BACKGROUND_HOLD_MAX"), defaultBackgroundHoldMax)
	presenceGrace = intervalOff(os.Getenv("AF_PRESENCE_IDLE_TIMEOUT"), presenceGrace)
	if iv := intervalOff(os.Getenv("AF_IDLE_SWEEP_INTERVAL"), time.Minute); iv > 0 {
		// intervalOff, not parseDurationOr: now that the default is non-zero, "0" has to
		// mean OFF for the whole deployment. parseDurationOr treats any non-positive value
		// as "use the default", which would have silently turned an operator's explicit
		// off switch into 1h/2h — the same trap AF_IDLE_SWEEP_INTERVAL was in.
		sessDef := intervalOff(os.Getenv("AF_SESSION_IDLE_TIMEOUT"), time.Hour)
		// Default for a wait on a human decision (question, plan approval, permission, the
		// limit menu, expired auth). Unset means the session default: as a default there is
		// no reason to treat "walked away with a question open" better or worse than idle,
		// and folding one loses nothing (carry-over, docs/log/75 §75.6).
		interDef := intervalOff(os.Getenv("AF_INTERACTION_IDLE_TIMEOUT"), sessDef)
		wsDef := intervalOff(os.Getenv("AF_WS_IDLE_TIMEOUT"), 2*time.Hour)
		// Tier 3 (ecs-ec2 only): the deployment default for home hibernation. Kept in the
		// AF_ECS_EC2_* namespace and in seconds because that is where it started life, as
		// a setting of the pool sweeper; the trigger moved up here so a tenant can override
		// it (ADR 0045 decision 13-2). Still 0 = off by default.
		hibDef := time.Duration(runtime.EnvInt("AF_ECS_EC2_HIBERNATE_AFTER_SEC", 0)) * time.Second
		// Tier 4 (ecs-ec2 only): the deployment default for how often a home is copied
		// somewhere its AZ is not. Also 0 = off — a backup is cheap but not free, and a
		// deployment that has not thought about retention should not be paying for it.
		backupDef := time.Duration(runtime.EnvInt("AF_ECS_EC2_BACKUP_EVERY_SEC", 0)) * time.Second
		rp := newReaper(mgr, iv, sessDef, interDef, wsDef, hibDef, backupDef, bgDef)
		// Automatic image refresh (#3656): the quiet period a member who opted in waits
		// before a stale workspace is restarted. "0" turns it off for the deployment.
		rp.refreshDef = intervalOff(os.Getenv("AF_IMAGE_REFRESH_QUIET"), defaultImageRefreshQuiet)
		go rp.run(context.Background())
	}
	// Not behind AF_IDLE_SWEEP_INTERVAL: switching idle-stop off must not leave a removed
	// member's workspace running (member_removal.go).
	go mgr.runRemovedMemberSweep(context.Background(), removedMemberSweepInterval)
	// Egress attribution (ADR 0122, addendum 2026-10-24): only a deployment that ingests
	// egress events has anything to attribute, and the recorder costs orchestrator reads.
	if os.Getenv("AF_EGRESS_TOKEN") != "" {
		iv := envx.DurationOr(os.Getenv("AF_EGRESS_ADDRESS_INTERVAL"), time.Minute)
		go egresssrv.NewAddressRecorder(mgr.store, egressWorkspaces{mgr}, iv).Run(context.Background())
	}
	// Raw events are deleted whether or not this deployment still ingests: retention must not
	// depend on AF_EGRESS_TOKEN staying set.
	if cfg.egressEventRetention > 0 {
		purger := egresssrv.NewPurger(mgr.store, cfg.egressEventRetention)
		if raw := os.Getenv("AF_EGRESS_ARCHIVE_URL"); raw != "" {
			// A misconfigured archive stops the CP rather than falling back to deleting
			// events the operator asked to keep.
			sink, err := egresssrv.NewArchiveSink(context.Background(), raw)
			if err != nil {
				log.Fatalf("egress archive: %v", err)
			}
			purger.Archive = egresssrv.NewArchiver(mgr.store, sink)
			log.Printf("egress archive: raw events are archived per UTC day before the purge")
		}
		go purger.Run(context.Background())
	} else if os.Getenv("AF_EGRESS_ARCHIVE_URL") != "" {
		log.Printf("egress archive: ignored, AF_EGRESS_EVENT_RETENTION_DAYS=0 keeps raw events and nothing is purged")
	}
	// Home operations a CP restart interrupted (ecs, home_operation.go): their task may
	// still be running, and the step after it is owed. Not behind any switch either: an
	// unfinished record keeps the workspace from starting until it is finished.
	go mgr.runHomeOpReconciler(context.Background(), homeOpReconcileEvery)
	// The member inbox's state-table system rows and purge (ADR 0111 decision 9). Not
	// behind any switch: expired and orphaned bodies must go whether or not anyone reads them.
	go mgr.runInboxUpkeep(context.Background())

	// Golden snapshot auto-bake (ecs-ec2 only — ADR 0045 decision 9 / docs/log/64 §64.28).
	// The CP already refuses a golden stamped with another image; this is the CP acting
	// on what it knows instead of logging it and waiting for somebody to run
	// bake-golden.sh. Default ON: the failure it removes is a release nobody re-baked
	// for, and a feature that has to be switched on is a feature that stays off.
	//
	// It is deliberately NOT inside the reaper's `if` above: switching off idle-stop
	// must not also switch this off. goldenBakerFor returns nil on every profile that
	// does not seed homes from a shared snapshot, so no other deployment pays anything.
	if b := goldenBakerFor(mgr, envBool("AF_ECS_EC2_GOLDEN_AUTOBAKE", true)); b != nil {
		// Recorded, not re-read later: the pool screen has to say "switched off" rather
		// than leave "there is no golden and nothing is happening" unexplained (§64.30).
		mgr.autoBakeGolden = true
		go b.run(context.Background(), time.Duration(runtime.EnvInt("AF_ECS_EC2_GOLDEN_BAKE_SEC", 60))*time.Second)
	}

	// A first host-key pin a restart cut short is brought back by a loop of its own, since the
	// sampler and the reaper below can each be switched off.
	go mgr.ssh().RunHostKeyRecovery(context.Background())

	// Showback usage sampler (P3-9): credits running-seconds per workspace so the
	// admin usage view can attribute infra occupancy per tenant/member. Non-
	// destructive (DB writes only), so it is on by default; AF_USAGE_SAMPLE_INTERVAL=0
	// disables it.
	usageIV := intervalOff(os.Getenv("AF_USAGE_SAMPLE_INTERVAL"), 5*time.Minute)
	mgr.boostHours = boostHoursFor(st, usageIV)
	if iv := usageIV; iv > 0 {
		// Recorded before the goroutine starts: the heatmap API divides by it, and a
		// zero here would make every cell read as "ran the whole hour" (docs/log/83).
		mgr.usageInterval = iv
		sampler := newUsageSampler(mgr, iv)
		sampler.backgroundDef = bgDef
		// The ceiling on `starting` (start_deadline.go). 30 minutes is several times the
		// slowest launch that does converge — a Fargate cold pull, an ecs-ec2 slot built
		// from nothing — and only a launch that cannot converge reaches it. "0" = off.
		sampler.deadline = newStartDeadline(mgr, intervalOff(os.Getenv("AF_WORKSPACE_START_DEADLINE"), 30*time.Minute))
		// Off unless set (agent_silent_stop.go): stopping a workspace on the CP's own verdict
		// that its Agent is gone is an operator's decision. 30m is a sensible start.
		sampler.silentStop = newSilentStop(mgr, intervalOff(os.Getenv("AF_AGENT_SILENT_STOP_AFTER"), 0))
		go sampler.run(context.Background())
	}

	// Cloud cost (docs/log/67 + ADR 0048): the AWS invoice, attributed per member by cost
	// allocation tag. A different claim from the sampler above — that one counts
	// seconds on every runtime, this one reads real money and only where there is a
	// bill. No-op unless the runtime declares one (docker/native have no invoice).
	startCloudCostPoller(context.Background(), mgr)

	// Drain each running workspace's notification outbox on a timer so a question reaches the
	// Web Push sender with no Console open. Runs only while the sender exists.
	{
		iv := envx.DurationOr(os.Getenv("AF_NOTIFICATION_DRAIN_INTERVAL"), 15*time.Second)
		if startNotificationDrain(context.Background(), mgr, iv) {
			log.Printf("notification-drain: draining running workspaces every %s", iv)
		}
	}

	// docs/log/20 M5 (claude self-op audit, A stage 2): a sweeper that pulls each running
	// claude session's transcript and records Write/Edit/Bash into the audit ledger
	// (actor_kind=claude). OFF by default (AF_CLAUDE_AUDIT_INTERVAL=0) — it polls every
	// session, so it's opt-in; enable per deployment once validated.
	if iv := envx.DurationOr(os.Getenv("AF_CLAUDE_AUDIT_INTERVAL"), 0); iv > 0 {
		full := os.Getenv("AF_CLAUDE_AUDIT_BASH_FULL") == "1"
		go newClaudeAuditor(mgr, iv, full).run(context.Background())
		log.Printf("claude-audit: sweeping transcripts every %s (bash command lines: %s)", iv, map[bool]string{false: "program name only", true: "masked first line"}[full])
	}

	// receive.fsckObjects on existing internal repositories (#3493). Background and
	// failure-tolerant: a broken repository is logged and skipped, never fatal.
	// The root is read here, not inside the goroutine, and is the one the git server serves from.
	go gitfsck.Run(context.Background(), mgr.dataRoot)

	// Internal git maintenance (P2/P3): repack bare repos (`git gc --auto`) and prune
	// orphaned LFS objects, sequential — cheap on the shared host. Default 24h;
	// AF_GIT_GC_INTERVAL=0 disables it. AF_LFS_GC_GRACE (default 14d) protects
	// recently-uploaded LFS objects from pruning so GC never races an in-flight push.
	if iv := intervalOff(os.Getenv("AF_GIT_GC_INTERVAL"), 24*time.Hour); iv > 0 {
		grace := envx.DurationOr(os.Getenv("AF_LFS_GC_GRACE"), 14*24*time.Hour)
		go newGitGC(mgr.store, mgr.dataRoot, iv, grace).run(context.Background())
	}

	// Scheduled execution (docs/log/38 + ADR0021): a CP-resident scheduler watches the
	// wall clock and drives due schedules (cron/interval/once). ON by default with a
	// 1m tick (opt-out), so a schedule runs unless unattended delivery is disabled.
	// Set AF_SCHEDULER_INTERVAL=0 to hard-disable it (no timed wakes at all) on a
	// deployment where unattended workspace wakes are unwanted (cost/policy). A firing
	// schedule wakes a stopped workspace and injects a session unattended; the P2 wake
	// firer resolves the owner, applies the wake policy, holds a reaper keep-alive for
	// AF_SCHEDULE_SETTLE, and injects via create_session.
	if iv := intervalOff(os.Getenv("AF_SCHEDULER_INTERVAL"), time.Minute); iv > 0 {
		settle := envx.DurationOr(os.Getenv("AF_SCHEDULE_SETTLE"), 5*time.Minute)
		// How long a fire waits for the woken Agent. Defaults to agentBootBudget — the
		// SAME window the platform already grants a boot to say "starting" — because any
		// smaller number silently means "schedules do not fire on substrates that boot
		// slower than this". The old 90s default cut straight through the middle of
		// ecs-ec2's measured wake distribution (docs/log/38 ★7, docs/log/64):
		// waking a sleeping slot is ~110s and growing the pool ~135s, so a stopped
		// workspace's morning fire landed or dropped essentially at random.
		ready := envx.DurationOr(os.Getenv("AF_SCHEDULE_WAKE_TIMEOUT"), runtime.AgentBootBudget)
		// Per-schedule fire jitter (★2) spreads aligned cron times (everyone at 09:00)
		// so simultaneous wakes don't OOM the shared host. Default 2m; AF_SCHEDULE_JITTER=0
		// disables. Set before any schedule's next_run is computed so it takes effect.
		if strings.TrimSpace(os.Getenv("AF_SCHEDULE_JITTER")) == "0" {
			schedsrv.JitterMax = 0
		} else {
			schedsrv.JitterMax = envx.DurationOr(os.Getenv("AF_SCHEDULE_JITTER"), 2*time.Minute)
		}
		firer := schedsrv.NewWakeFirer(newScheduleCP(mgr), settle, ready)
		schedsrv.Running = true // so the operator API stops warning that fires never happen
		sched := schedsrv.New(mgr.store, firer, iv).WithGate(mgr.store, firer).WithQueue(memoQueueRunnerFor(mgr, firer)).WithAssistantWake(firer.AssistantWakes)
		sched.PendingLimitResumeID = firer.PendingLimitResumeID
		go sched.Run(context.Background())
		schedsrv.LogFirerNote(firer)
		log.Printf("scheduler: enabled (interval=%s settle=%s wake_timeout=%s jitter=%s)", iv, settle, ready, schedsrv.JitterMax)
	}
	// AF_MEMO_QUEUE_REPO_RECHECK reads each enabled queue's repository settings file again on this
	// interval, in running workspaces only, so the Console can say the file differs (#4881). Off
	// (0) by default: every read fetches origin's default branch in the member's workspace.
	if every := intervalOff(os.Getenv("AF_MEMO_QUEUE_REPO_RECHECK"), 0); every > 0 && mgr.memoRepoSettings {
		go memosrv.NewRepoRechecker(newMemoCP(mgr), every).Run(context.Background())
		log.Printf("memo queue repo settings: re-read every %s", every)
	}

	// Login providers (docs/log/61 §61.6): Google (historical env names) plus every id
	// listed in AF_OIDC_PROVIDERS. A provider with incomplete config is dropped
	// with a warning inside; only the unsafe multi-tenant Entra case errors, and
	// that is fatal below. Must run before buildMux — it captures cfg by value.
	provs, provErr := buildLoginProviders(cfg)
	cfg.setProviders(provs)
	if mgr.authMode == "oauth" {
		recheck := cfg
		mgr.bearerEntryAllowed = recheck.identityStillAllowed
	}
	patMax, patErr := parsePATMaxDays(os.Getenv("AF_PAT_MAX_DAYS"))
	if patErr != nil {
		log.Fatalf("control-plane: %v", patErr)
	}
	mgr.patMaxDays = patMax
	// The admin API validates a tenant's allowed_providers against this set, so a
	// rule can't name an IdP the deployment doesn't have (docs/log/61 §61.9.4).
	mgr.knownProviderIDs = map[string]bool{}
	for _, p := range provs {
		mgr.knownProviderIDs[p.ID()] = true
		// Stamp the realm on the logins this provider recorded before the column
		// existed (docs/log/61 §61.15). Here rather than in the migration because only
		// the set just built knows which id is which IdP — and rule 1.5 refuses to
		// act on a realm it had to guess. A failure is logged, never fatal: the
		// consequence is one join that falls back to today's behavior.
		if realm := auth.ProviderRealm(p); realm != "" {
			if err := mgr.store.FillProviderRealm(ctx, p.ID(), realm); err != nil {
				log.Printf("WARNING: recording the realm of login provider %q: %v", p.ID(), err)
			}
		}
	}

	mux := buildMux(cfg)

	// In oauth mode the CP is the edge (behind Funnel): gate every request on a
	// verified session. dev/proxy modes keep the prior behavior (no gate; proxy
	// trusts the upstream oauth2-proxy header).
	guarded := cfg.guard(mux)
	var handler http.Handler = guarded
	if cfg.mgr.authMode == "oauth" {
		if provErr != nil {
			log.Fatalf("AUTH=oauth: %v", provErr)
		}
		if !cfg.oauthConfigured() {
			log.Fatalf("AUTH=oauth requires AF_COOKIE_SECRET, PUBLIC_BASE_URL and at least one login provider " +
				"(GOOGLE_OAUTH_CLIENT_ID + GOOGLE_OAUTH_CLIENT_SECRET, AF_OIDC_PROVIDERS with AF_OIDC_<ID>_{ISSUER,CLIENT_ID,CLIENT_SECRET,TRUST}, " +
				"and/or GITHUB_OAUTH_CLIENT_ID + GITHUB_OAUTH_CLIENT_SECRET + AF_GITHUB_ALLOWED_ORGS)")
		}
		// "No allowlist" no longer means "nobody can sign in": since P3 the entry
		// gate also admits anyone on a tenant's roster or matching an auto-join
		// domain (docs/log/61 §61.9.6), which is the whole point of the invite-run
		// deployment — no AF_OAUTH_ALLOWED_* at all. So check the database before
		// warning, and only say "every login is denied" when that is actually true.
		if !cfg.hasDeploymentAllowlist() && !auth.AnyProviderAllowlist(cfg.providers) {
			hasRoster, err := mgr.store.AnyActiveMembership(ctx)
			// A tenant-defined provider carries its own (mandatory) domain list
			// (docs/log/61 §61.11), so an approved one is also a way in — counting it keeps
			// the warning from claiming "every login is denied" on a deployment that
			// runs entirely on a subsidiary's own IdP.
			if !hasRoster && err == nil {
				if rows, _, lerr := mgr.store.ListActiveTenantIdPs(ctx); lerr == nil && len(rows) > 0 {
					hasRoster = true
				}
			}
			switch {
			case err != nil:
				log.Printf("WARNING: could not check for existing memberships: %v", err)
			case hasRoster:
				log.Printf("login: no email allowlist configured — access is governed by tenant membership and auto_join_domains (docs/log/61 §61.9.6)")
			default:
				log.Printf("WARNING: AUTH=oauth with no allowlist (AF_OAUTH_ALLOWED_EMAILS / AF_OAUTH_ALLOWED_DOMAINS / AF_OAUTH_ALLOWED_EMAILS_FILE / AF_OIDC_<ID>_ALLOWED_EMAILS / AF_OIDC_<ID>_ALLOWED_DOMAINS / AF_GITHUB_ALLOWED_ORGS) and no tenant membership or auto_join_domains — every login is denied")
			}
		}
		ids := make([]string, 0, len(cfg.providers))
		for _, p := range cfg.providers {
			ids = append(ids, p.ID())
		}
		log.Printf("login providers: %s", strings.Join(ids, ", "))
		handler = cfg.authGate(guarded)
	} else if provErr != nil {
		log.Printf("WARNING: login provider config rejected (AUTH=%s so it is unused): %v", cfg.mgr.authMode, provErr)
	}

	// Ask the runtime what it will really run rather than printing the docker default:
	// on ECS the image comes from AF_ECS_WORKSPACE_IMAGE, and a banner naming the wrong
	// one is worse than no banner when somebody is trying to tell which build is live.
	wsImage := cfg.mgr.image
	if f, ok := cfg.mgr.rtFactory.(interface{ WorkspaceImage() string }); ok {
		if img := f.WorkspaceImage(); img != "" {
			wsImage = img
		}
	}
	log.Printf("control-plane %s on %s (console=%s, ws image=%s, auth=%s, runtime=%s)", buildVersion, cfg.addr, cfg.consoleDir, wsImage, cfg.mgr.authMode, rtProfile)
	log.Print("edge: " + clientIPBanner())
	if b := cfg.brand.get(context.Background()); b.active() {
		log.Printf("brand: colour=%s (%s) label=%q", b.colorName, b.hex, b.label)
	}
	// Host-mode preview (docs/log/81). The dispatcher sits OUTSIDE authGate (the preview
	// hosts carry their own handshake cookie, and going through the gate would bounce
	// them to the login page) and OUTSIDE gzip/etag (what it relays is the user's app,
	// not the CP's JSON). A Host that does not parse as {slug}-{port}.<domain> — the
	// Console's own, and the ALB health check's — passes straight through.
	if cfg.previewDomain != "" {
		if len(cfg.cookieSecret) == 0 {
			// The handshake token and the preview cookie are signed with this key.
			// With no key they are signed with an empty one, i.e. forgeable.
			log.Printf("WARNING: AF_PREVIEW_DOMAIN is set without AF_COOKIE_SECRET — preview sign-in cannot be trusted")
		}
		if cfg.publicBaseURL == "" {
			log.Printf("WARNING: AF_PREVIEW_DOMAIN is set without PUBLIC_BASE_URL — the preview handshake has no Console origin to bounce to")
		}
		log.Printf("preview subdomains: *.%s (ports are per-workspace; default %v)", cfg.previewDomain, defaultPreviewPorts)
	}
	// Development OIDC IdP (ADR 0116): say plainly what this deployment serves, because an
	// identity provider that mints tokens for any signed-in member must never be on by accident.
	switch {
	case mgr.devIdPEnvOff:
		log.Printf("development OIDC IdP: locked off by AF_DEV_IDP=0 (the admin setting is ignored)")
	case cfg.publicBaseURL == "":
		log.Printf("WARNING: PUBLIC_BASE_URL is not set — the development OIDC IdP has no Console origin to live on and stays off")
	default:
		if iss := mgr.devIdPIssuer(context.Background()); iss != "" {
			log.Printf("WARNING: serving a development OIDC IdP at %s until a super admin turns it off in the admin modal (workspaces opt in individually; never trust this issuer in production)", iss)
		} else {
			log.Printf("development OIDC IdP: turned off in the admin modal")
		}
	}
	// The preview dispatcher reads the client IP resolved by the listener for the
	// tenant network check, so it must sit inside withClientIP (docs/log/66 §66.6).
	served := newPreviewHostAPI(cfg).dispatch(gzipMiddleware(etagJSON(writegate.FrameHeaders(handler))))
	// The workspace-only listener (ADR 0106 decision 8). Unset = no second port, today's
	// behaviour.
	wsAddr := strings.TrimSpace(os.Getenv("AF_CP_INTERNAL_LISTEN"))
	if wsAddr != "" {
		if wslistener.OnEveryInterface(rtProfile, wsAddr) {
			log.Printf("WARNING: AF_CP_INTERNAL_LISTEN=%s binds every interface of this docker host, so the workspace listener is reachable from the LAN as well as from workspaces — bind the docker0 gateway address instead (09 §9.3)", wsAddr)
		}
	} else if mgr.internalBaseURL != "" {
		log.Printf("WARNING: AF_CP_INTERNAL_URL is set without AF_CP_INTERNAL_LISTEN — workspaces are sent to an address this CP does not serve")
	}
	// Background du children must not outlive the CP: on a signal, cancel them (killing du)
	// and then exit as the default handler would have.
	go func() {
		sigc := make(chan os.Signal, 1)
		signal.Notify(sigc, os.Interrupt, syscall.SIGTERM)
		sig := <-sigc
		stopDiskRefresh()
		// The featured list's fetch and Registry reads end with the process, not after it:
		// cancelled here, waited on briefly.
		cfg.mcpCatalogFeatured.Shutdown(5 * time.Second)
		// Provided routes stop admitting and let admitted calls finish (bounded) before exit.
		drainProvidedRoutes()
		code := 130
		if sig == syscall.SIGTERM {
			code = 143
		}
		os.Exit(code)
	}()
	srv := &http.Server{Addr: cfg.addr, Handler: mainListenerHandler(served, mgr), ReadHeaderTimeout: 10 * time.Second}
	err = recordThenServe(ctx, (&net.ListenConfig{}).Listen, cfg.addr, wsAddr,
		func(ctx context.Context) error {
			if err := recordCeiling(ctx, st); err != nil {
				return err // still held: this process exits, and no policy read may record instead
			}
			releaseCeiling()
			return nil
		},
		func(ln net.Listener) { serveWorkspaceListener(ln, mux, cfg.mgr) },
		func(ln net.Listener) error {
			log.Printf("listening on %s", ln.Addr())
			return srv.Serve(ln)
		})
	log.Fatalf("control-plane: %v", err)
}

// recordTimeout bounds recordThenServe up to the serving. A var for tests.
var recordTimeout = 30 * time.Second

// recordThenServe binds the listeners (wsAddr "" = no workspace listener), runs record, which
// stores this process's operator ceiling, and only then serves; it returns why it stopped. From
// that record on an older Control Plane still serving a different ceiling answers every policy
// read 503 (#4711), so every check of the start, the binds included, comes before it: a process
// that failed one after it would leave nobody answering. Bounded by recordTimeout, because a bound
// port accepts connections nobody serves yet: neither a database nor a name lookup that never
// answers may keep it so. serveWorkspace must not block.
func recordThenServe(ctx context.Context, listen func(ctx context.Context, network, addr string) (net.Listener, error), addr, wsAddr string,
	record func(context.Context) error, serveWorkspace func(net.Listener), serve func(net.Listener) error) error {
	ctx, cancel := context.WithTimeout(ctx, recordTimeout)
	defer cancel()
	ln, err := listen(ctx, "tcp", addr)
	if err != nil {
		return err
	}
	defer ln.Close()
	var wsLn net.Listener
	if wsAddr != "" {
		if wsLn, err = listen(ctx, "tcp", wsAddr); err != nil {
			return fmt.Errorf("workspace listener (AF_CP_INTERNAL_LISTEN=%s): %w", wsAddr, err)
		}
		defer wsLn.Close()
	}
	if err := record(ctx); err != nil {
		return fmt.Errorf("route policy: %w", err)
	}
	if wsLn != nil {
		serveWorkspace(wsLn)
	}
	return serve(ln)
}

// recordCeiling records the ceiling under a revision of its own, so a change of it reaches every
// member's effective revision (ADR 0138 D9, D12). Unrecorded, the start stops.
func recordCeiling(ctx context.Context, st store.Store) error {
	err := routepolicysrv.SyncCeiling(ctx, st)
	if errors.Is(err, routepolicysrv.ErrCeilingSuperseded) {
		log.Printf("route policy: a newer Control Plane recorded another operator ceiling; this one is being replaced and answers policy reads as retryable")
		return nil
	}
	return err
}

// superAdminEmailList returns SUPER_ADMIN_EMAILS as a slice (the manager keeps the
// same value as a lookup set). Read once at startup — unlike the allowlist file it
// is NOT live-read, so changing it takes a CP restart, which is also when the
// revocation pass above runs.
func superAdminEmailList() []string {
	var out []string
	for e := range envx.EmailSet(os.Getenv("SUPER_ADMIN_EMAILS")) {
		out = append(out, e)
	}
	return out
}

// envBool parses a boolean env var (1/true/yes/on = true, 0/false/no/off = false);
// blank or unrecognized falls back to def.
func envBool(k string, def bool) bool { return envx.Bool(k, def) }

// cookiePurposeKeysFromEnv is on unless AF_COOKIE_PURPOSE_KEYS is explicitly 0/false/no/off
// (ECS: CookiePurposeKeys=0). An empty value, which is what an untouched ECS parameter passes,
// is the default: on.
func cookiePurposeKeysFromEnv() bool { return envBool("AF_COOKIE_PURPOSE_KEYS", true) }

// decodeKey reads a cookie/HMAC key: base64 (std or url, padded or raw) if it
// decodes, else the raw bytes. Empty => nil (oauth mode then fails the config
// check rather than running with a zero-length key).
func decodeKey(s string) []byte {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		if b, err := enc.DecodeString(s); err == nil && len(b) >= 16 {
			return b
		}
	}
	return []byte(s)
}

// intervalOff is parseDurationOr for the settings where an explicit "0" means OFF rather
// than "use the default". parseDurationOr cannot say that: it falls back on anything that
// is not a POSITIVE duration, so AF_IDLE_SWEEP_INTERVAL=0 — documented right where it is
// read as "disables the reaper entirely" — quietly gave the 1-minute default instead
// (measured: the reaper logged interval=1m0s with the variable set to 0).
//
// Garbage still falls back. A misspelled value should not silently switch a sweep off;
// only a duration the operator actually wrote as non-positive does.
func intervalOff(s string, def time.Duration) time.Duration {
	if d, err := time.ParseDuration(strings.TrimSpace(s)); err == nil {
		return d
	}
	return def
}

func mainListenerHandler(next http.Handler, mgr *manager) http.Handler {
	return mgr.refusePublicDevAuth(withClientIP(logRequests(next)))
}

const publicDevAuthRefusal = "AUTH=dev has no authentication and refuses public requests or malformed forwarding headers. Use a private connection or configure AUTH=oauth or AUTH=proxy."

func (mgr *manager) refusePublicDevAuth(next http.Handler) http.Handler {
	if mgr.authMode != "dev" {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if reason := devAuthRefusalReason(r); reason != "" {
			mgr.publicDevAuthWarning.Do(func() {
				log.Printf("WARNING: AUTH=dev refused a request (%s)", reason)
			})
			http.Error(w, publicDevAuthRefusal, http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w}
		next.ServeHTTP(sw, r)
		log.Printf("%s %s %d %s", r.Method, loggedURI(r.URL), sw.code(), time.Since(start).Round(time.Millisecond))
	})
}

// secretQueryKeys are query parameters that carry a credential wherever they appear: an
// authorization code, a state, a client secret or a token. An app on a preview host receives
// its OAuth callback (?code=…&state=…) on a path nobody here can predict, so the redaction is by
// parameter name and not only by path. The Agent keeps the same list (httpx.secretQueryKeys);
// both are compared with scripts/fixtures/secret-query-keys.txt by their tests.
var secretQueryKeys = map[string]bool{
	"code": true, "state": true, "client_secret": true, "client_assertion": true,
	"access_token": true, "id_token": true, "refresh_token": true, "token": true, "t": true,
	"code_verifier": true, "session_state": true,
}

// loggedURI is the request URI as the access log may record it. The whole query goes on an
// OAuth or dev-IdP path; elsewhere only the credential-bearing parameters. The path is
// always the escaped form: a decoded path can carry control characters that split one log
// entry into several, and this runs before authentication.
func loggedURI(u *url.URL) string {
	if u.RawQuery == "" {
		return u.RequestURI()
	}
	ep := u.EscapedPath()
	if strings.Contains(u.Path, "oauth") || u.Path == devIdPPath || strings.HasPrefix(u.Path, devIdPPath+"/") ||
		strings.HasPrefix(u.Path, sshsrv.LoginPath) {
		return ep + "?<redacted>"
	}
	// The login page keeps where to go back to in "next": for the SSH sign-in that holds the
	// device's key and name, which are not for a log.
	if u.Path == "/login" || strings.HasPrefix(u.Path, "/login/") {
		q, err := url.ParseQuery(u.RawQuery)
		if err != nil {
			return ep + "?<redacted>"
		}
		for _, nx := range q["next"] {
			if sshsrv.NextIsLogin(nx) {
				return ep + "?<redacted>"
			}
		}
	}
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return ep + "?<redacted>"
	}
	hit := false
	for k := range q {
		if secretQueryKeys[strings.ToLower(k)] {
			q.Set(k, "<redacted>")
			hit = true
		}
	}
	// The preview entry routes carry the previewed app's own query inside "next"
	// (redirectToSubdomain moves it there), so the top-level names above do not see it.
	if u.Path == previewOwnOpenPath || u.Path == previewOpenPath {
		// Every value, not the first: a repeated "next" must not smuggle one past the check.
		for i, nx := range q["next"] {
			if j := strings.Index(nx, "?"); j >= 0 {
				q["next"][i] = nx[:j] + "?<redacted>"
				hit = true
			}
		}
	}
	if !hit {
		return u.RequestURI()
	}
	return ep + "?" + q.Encode()
}

// statusWriter captures the response status for the access log.
//
// Why it exists: a public deployment is found by vulnerability scanners within hours
// (measured on the dev deployment — 172 probes for /actuator/heapdump, /.env and friends in
// the first 9 hours), and the log could not answer the only question that matters about
// them: was that a 401 or a 200? Every line looked identical.
//
// It forwards the two optional interfaces the CP actually depends on. A wrapper that
// hides them does not show up as a bad log line — it shows up as an SSE stream that
// never streams (Flusher) or a terminal that never connects (Hijacker).
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) code() int {
	if w.status == 0 {
		return http.StatusOK // handler wrote nothing explicit; net/http sends 200
	}
	return w.status
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *statusWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hj, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, fmt.Errorf("connection does not support hijacking")
	}
	// The response never gets a status through WriteHeader after this point; the
	// upgrade IS the outcome, so record it as one instead of logging a bare 200.
	w.status = http.StatusSwitchingProtocols
	return hj.Hijack()
}

// Unwrap lets http.NewResponseController reach the connection through this wrapper (read
// deadlines, flushing); without it those calls answer ErrNotSupported.
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// writeGatePolicy wires internal/writegate to this package's registry and origin rule. Exemptions
// come from the authGate registry (routes.go) so a newly exempted route is never also CSRF-checked
// by a stale copy of the list, and no cookie-authenticated route can be exempt by omission.
var writeGatePolicy = writegate.Policy{Exempt: isAuthExempt, SameOrigin: checkWSOrigin, Multipart: multipartUploadRoute}

// guard puts the write checks in front of the mux. authGate goes around it, never inside: the user
// check compares with the identity header authGate sets.
func (c config) guard(mux http.Handler) http.Handler {
	// Invalidation of the shared sessions read sits on the mux itself (agent_sessions_share.go).
	return c.mgr.ssh().Gate(browserWriteGate(c.mgr.writeUserGate(c.mgr.invalidatesSessionsOnWrite(mux))))
}

// writeUserGate refuses a write made as another user than the one signed in (writegate.CheckUser).
func (m *manager) writeUserGate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The raw header, as whoami reports it: resolveIdentity has no email under AUTH=dev.
		if rej := writeGatePolicy.CheckUser(r, r.Header.Get(m.emailHeader)); rej != nil {
			writeAPIErr(w, &apiError{rej.Status, rej.Code, rej.Message})
			return
		}
		// Checked, so nothing behind this (a relay to the Agent included) has a use for the address.
		r.Header.Del(writegate.UserHeader)
		next.ServeHTTP(w, r)
	})
}

// browserWriteGate refuses cross-origin cookie-authenticated writes (see internal/writegate).
func browserWriteGate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if rej := writeGatePolicy.Check(r); rej != nil {
			writeAPIErr(w, &apiError{rej.Status, rej.Code, rej.Message})
			return
		}
		next.ServeHTTP(w, r)
	})
}

// multipartUploadRoutes are the cookie-authenticated routes that really read multipart/form-data,
// with {} standing for one path segment: the Console's file upload, pasted images and the memory
// bundle import. Every other /api/ write is JSON. A new upload route has to be added here, or it
// is refused with 415.
var multipartUploadRoutes = []string{
	"POST /api/fs/upload",
	"POST /api/sessions/{}/paste-image",
	"POST /api/chat/conversations/{}/paste-image",
	"POST /api/memos/paste-image",
	"POST /api/agents/memory/import",
}

func multipartUploadRoute(r *http.Request) bool {
	got := strings.Split(r.Method+" "+r.URL.Path, "/")
	for _, pat := range multipartUploadRoutes {
		want := strings.Split(pat, "/")
		if len(want) != len(got) {
			continue
		}
		ok := true
		for i := range want {
			if want[i] != "{}" && want[i] != got[i] || want[i] == "{}" && got[i] == "" {
				ok = false
				break
			}
		}
		if ok {
			return true
		}
	}
	return memberOriginHashedRoute(r)
}

// workspaceListenerHandler checks for public dev traffic before Edge
// strips the evidence. Every allowed route carries its own bearer token.
func workspaceListenerHandler(full *http.ServeMux, mgr *manager) http.Handler {
	handler := logRequests(gzipMiddleware(etagJSON(mgr.invalidatesSessionsOnWrite(wslistener.Only(full)))))
	return mgr.refusePublicDevAuth(wslistener.Edge(handler, mgr.emailHeader, withPeerIP))
}

// serveWorkspaceListener serves the workspace listener on ln, bound by recordThenServe. One that
// cannot bind or stops serving is fatal, like the main one: workspaces configured to call it would
// otherwise fail one feature at a time with nothing in the log saying why.
func serveWorkspaceListener(ln net.Listener, full *http.ServeMux, mgr *manager) {
	addr := ln.Addr().String()
	srv := &http.Server{Addr: addr, Handler: workspaceListenerHandler(full, mgr), ReadHeaderTimeout: 10 * time.Second}
	log.Printf("workspace listener on %s (%d routes, ADR 0106 decision 8)", addr, len(wslistener.Routes))
	go func() {
		if err := srv.Serve(ln); err != nil {
			log.Fatalf("workspace listener (AF_CP_INTERNAL_LISTEN=%s): %v", addr, err)
		}
	}()
}

// withPeerIP records the connection's own address as the client, whatever the hop count says.
func withPeerIP(r *http.Request) context.Context {
	return context.WithValue(r.Context(), clientIPKey{}, resolveClientIP(r, 0))
}
