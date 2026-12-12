package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// MCPServerRow is one tenant-distributed MCP server definition (docs/log/48 P4 +
// ADR0031). It is deliberately NOT the agent's full ServerDef: there is no Command /
// Args / Env, because a tenant-distributed stdio server would be an admin running an
// arbitrary command in every member's container. The table has no such columns either,
// so the refusal cannot be relaxed by editing one validation branch.
//
// HeadersEnc is the header map sealed by the tenant key custodian (KeyRef names the
// key), or plaintext JSON with an empty KeyRef on a deployment with no master key —
// the same degradation the Agent's secret store makes in dev. Targets and Kinds are
// comma lists on the wire to the DB ("assistant,session"; empty Kinds = every kind).
//
// UserSecret=1 distributes the URL and the header NAMES only: each member supplies the
// values into their own encrypted store (docs/log/48 §5.2). It exists because a token in a
// distributed header is readable in plaintext by every member of the tenant, which
// container isolation cannot prevent.
type MCPServerRow struct {
	ID, TenantID        string
	Name, Label         string
	Transport           string // always "http" — stdio is refused (ADR0031 decision 2)
	URL                 string
	HeadersEnc, KeyRef  string
	Targets, Kinds      string
	TimeoutMS           int
	Enabled, UserSecret bool
	Auth                string // "" or "oauth" (ADR 0119): an oauth row has no headers
	// The tenant's pre-registered client for an oauth row; OAuthSecretEnc is sealed under
	// OAuthKeyRef like HeadersEnc, and empty for a public client.
	OAuthIssuer, OAuthClientID  string
	OAuthSecretEnc, OAuthKeyRef string
	// OAuthScopes is the scope list of an oauth row's sign-in, space-separated; "" = none of its
	// own (ADR 0146 decision 2).
	OAuthScopes string
	Elicitation string // "" or "relay"; relay is opt-in for OAuth definitions
	// GroupLabel names the shared sign-in group the definition is in, for display only (#5474);
	// "" = unnamed. Grouping never reads it.
	GroupLabel string
	// KeepGroupLabel makes UpdateMCPServer leave the column as it is in the database at that moment
	// instead of writing GroupLabel (not stored).
	KeepGroupLabel bool
	// DailyCallLimit is the tool calls each member may make through the relay a day, 0 = none
	// (ADR 0149 decision 5). An oauth row only.
	DailyCallLimit int64
	// KeepDailyCallLimit is KeepGroupLabel for DailyCallLimit, decided against the row's auth at
	// the moment of the write: a row that was not oauth then has no limit to keep (not stored).
	KeepDailyCallLimit bool
	// Revision is raised by every update of the row and distributed with it, so an Agent's adopted
	// revision can be compared with it. Set by the store; a write never takes it from the caller.
	Revision int64
	// LimitRevision is the revision at which the limit in force (DailyCallLimit of an enabled OAuth
	// row, 0 otherwise) last changed, 0 = never limited. Set by the store.
	LimitRevision int64
	// Catalog is the definition's MCP catalog reference (ADR 0150 decision 6), Registry "" for
	// none. Only CreateMCPServers writes it; UpdateMCPServerSaved never takes it from the caller
	// and refuses a save that changes the URL, the auth, the member-credential choice (UserSecret)
	// or the OAuth issuer of a row that has one
	// (ErrMCPServerCatalogPinned), except a client issuer set to exactly the pin's or cleared.
	// AdoptMCPServerCatalog moves all of them at once.
	Catalog              MCPServerCatalog
	CreatedBy            string
	CreatedAt, UpdatedAt string
}

// MCPServerCatalog is a tenant definition's MCP catalog reference: the Registry entry, version and
// remote it came from, the URL that remote named, and the authorization server the administrator's
// connection test selected (Issuer, in full) or that it found none (NoOAuth). VerdictAt is the
// mcporigin publication the distribution judged by; IssuerPending an issuer reported as changed and
// not yet confirmed.
type MCPServerCatalog struct {
	Registry, Name, Version string
	RemoteIndex             int
	URL, Issuer             string
	NoOAuth                 bool
	VerdictAt               string
	IssuerPending           string
	// PinGen is the pin's generation (migration 0194): set by the store, never by a caller. It
	// grows whenever the pin's URL or authorization server moves, never returns to a value it had.
	PinGen int64
}

// MCPServerStore is the tenant-distributed MCP server registry (docs/log/48 P4 +
// ADR0031). Rows are tenant-scoped: every mutation carries tenant_id in the WHERE so a
// tenant_admin of one tenant can never reach another's definitions even if an id leaks.
// HeadersEnc is stored and returned as opaque ciphertext — decryption is the handler's
// job (mcp_server.go), which keeps the crypto out of the SQL layer.
type MCPServerStore interface {
	ListMCPServers(ctx context.Context, tenantID string) ([]MCPServerRow, error)
	GetMCPServer(ctx context.Context, tenantID, id string) (MCPServerRow, bool, error)
	CreateMCPServer(ctx context.Context, row MCPServerRow) error
	CreateMCPServers(ctx context.Context, tenantID string, rows []MCPServerRow) (conflict string, err error)
	UpdateMCPServer(ctx context.Context, row MCPServerRow) error
	UpdateMCPServerSaved(ctx context.Context, row MCPServerRow) (MCPServerSaved, error)
	AdoptMCPServerCatalog(ctx context.Context, a MCPServerAdopt) (revision int64, err error)
	ConfirmMCPServerCatalogIssuer(ctx context.Context, c MCPServerIssuerConfirm) (revision int64, err error)
	ReportMCPServerCatalogIssuer(ctx context.Context, r MCPServerIssuerReport) (pending bool, err error)
	LabelMCPServers(ctx context.Context, tenantID string, targets []MCPGroupLabelTarget) (ok bool, err error)
	DeleteMCPServer(ctx context.Context, tenantID, id string) error
}

// ErrMCPServerNameTaken means another definition in the tenant uses the name, ignoring case.
var ErrMCPServerNameTaken = errors.New("MCP server name already exists")

// ErrMCPServerCatalogPinned means the save would change the URL, the auth, the member-credential
// choice or the OAuth issuer of a definition the MCP catalog pinned: what its reference describes
// and who holds its credential. It is removed and added again.
var ErrMCPServerCatalogPinned = errors.New("MCP server definition is pinned by the catalog")

// ErrMCPServerNotFound means the definition is not in the tenant.
var ErrMCPServerNotFound = errors.New("MCP server definition not found")

// ErrMCPServerChanged means the definition's revision is no longer the one the write was decided
// on: another save came first.
var ErrMCPServerChanged = errors.New("MCP server definition changed")

// ErrMCPServerAdoptOther means an adoption names a definition that is not pinned to the same
// Registry entry.
var ErrMCPServerAdoptOther = errors.New("MCP server definition is not from this catalog entry")

// ErrMCPServerAdoptClient means an adoption would move a definition with a registered client off
// that client's issuer.
var ErrMCPServerAdoptClient = errors.New("MCP server definition's client is registered at another issuer")

// ErrMCPServerAdoptHeaders means an adoption would move a definition that carries headers, static
// or supplied by each member: the catalog's connection test ran without them, and their values
// were given for the old address, so they never follow the definition to a new one.
var ErrMCPServerAdoptHeaders = errors.New("MCP server definition carries headers")

// ErrMCPServerNotPinnedOAuth means an issuer confirmation names a definition that is not pinned to
// an OAuth issuer at its own URL: one never distributed, one pinned to no OAuth, or one whose
// reference is stale (another URL than the definition's).
var ErrMCPServerNotPinnedOAuth = errors.New("MCP server definition is not pinned to an OAuth issuer")

// ErrMCPServerIssuerUnchanged means an issuer confirmation names the issuer the definition is
// already pinned to.
var ErrMCPServerIssuerUnchanged = errors.New("MCP server definition is already pinned to this issuer")

// ErrMCPServerNotTenantAdmin means the write's actor no longer administers the tenant when the
// write runs: demoted, removed, or no longer a platform operator.
var ErrMCPServerNotTenantAdmin = errors.New("actor is not an administrator of the tenant")

// ErrMCPTenantNotFound means the tenant disappeared before the definition could be saved.
var ErrMCPTenantNotFound = errors.New("MCP server tenant not found")

// MaxTenantMCPServers bounds the definitions one tenant distributes. An Agent reports every
// tenant definition with calls on a date, and the CP's bound on a report's body (mcpcalls) is
// sized for a full window of this many: past it, a report could be cut short and refused whole.
const MaxTenantMCPServers = 500

// ErrMCPServerLimit means the save would take the tenant past MaxTenantMCPServers.
var ErrMCPServerLimit = errors.New("too many MCP server definitions in the tenant")

// --- Tenant-distributed MCP servers (docs/log/48 P4 + ADR0031) ----------------------
//
// Every statement carries tenant_id, including the ones that already have the primary
// key in the WHERE. An id is opaque but not secret (it travels to the Console and into
// each member's cache), so scoping by tenant is what actually stops a tenant_admin of
// one tenant from reaching another's row by guessing or replaying an id.

const mcpServerCols = `SELECT id, tenant_id, name, label, transport, url, headers_enc, key_ref,
	targets, kinds, timeout_ms, enabled, user_secret, auth, oauth_issuer, oauth_client_id, oauth_secret_enc, oauth_key_ref, oauth_scopes, elicitation, group_label,
	daily_call_limit, revision, limit_revision, catalog_registry, catalog_name, catalog_version, catalog_remote_index,
	catalog_url, catalog_issuer, catalog_no_oauth, catalog_verdict_at, catalog_issuer_pending, catalog_pin_gen, created_by, created_at, updated_at FROM mcp_server`

func scanMCPServer(row scanner) (MCPServerRow, error) {
	var m MCPServerRow
	var enabled, userSecret, noOAuth int
	c := &m.Catalog
	err := row.Scan(&m.ID, &m.TenantID, &m.Name, &m.Label, &m.Transport, &m.URL, &m.HeadersEnc, &m.KeyRef,
		&m.Targets, &m.Kinds, &m.TimeoutMS, &enabled, &userSecret, &m.Auth, &m.OAuthIssuer, &m.OAuthClientID, &m.OAuthSecretEnc, &m.OAuthKeyRef, &m.OAuthScopes,
		&m.Elicitation, &m.GroupLabel, &m.DailyCallLimit, &m.Revision, &m.LimitRevision, &c.Registry, &c.Name, &c.Version, &c.RemoteIndex,
		&c.URL, &c.Issuer, &noOAuth, &c.VerdictAt, &c.IssuerPending, &c.PinGen, &m.CreatedBy, &m.CreatedAt, &m.UpdatedAt)
	m.Enabled = enabled != 0
	m.UserSecret = userSecret != 0
	c.NoOAuth = noOAuth != 0
	return m, err
}

func (s *SQL) ListMCPServers(ctx context.Context, tenantID string) ([]MCPServerRow, error) {
	rows, err := s.db.QueryContext(ctx, mcpServerCols+` WHERE tenant_id=? ORDER BY name`, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MCPServerRow
	for rows.Next() {
		m, err := scanMCPServer(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *SQL) GetMCPServer(ctx context.Context, tenantID, id string) (MCPServerRow, bool, error) {
	m, err := scanMCPServer(s.db.QueryRowContext(ctx, mcpServerCols+` WHERE tenant_id=? AND id=?`, tenantID, id))
	if err == sql.ErrNoRows {
		return MCPServerRow{}, false, nil
	}
	return m, err == nil, err
}

func (s *SQL) CreateMCPServer(ctx context.Context, m MCPServerRow) error {
	name, err := s.CreateMCPServers(ctx, m.TenantID, []MCPServerRow{m})
	if name != "" {
		return ErrMCPServerNameTaken
	}
	return err
}

// CreateMCPServers publishes the entire set at once so members never see a partial preset.
func (s *SQL) CreateMCPServers(ctx context.Context, tenantID string, rows []MCPServerRow) (string, error) {
	tx, err := s.beginMCPServerWrite(ctx, tenantID)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	// Counted under the tenant's definition lock (beginMCPServerWrite), so two saves cannot both
	// pass it.
	var have int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM mcp_server WHERE tenant_id=?`, tenantID).Scan(&have); err != nil {
		return "", err
	}
	if have+len(rows) > MaxTenantMCPServers {
		return "", ErrMCPServerLimit
	}
	for _, row := range rows {
		res, err := s.insertMCPServer(ctx, tx, tenantID, row)
		if err != nil {
			return "", err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return "", err
		}
		if n == 0 {
			return row.Name, nil
		}
	}
	return "", tx.Commit()
}

func (s *SQL) beginMCPServerWrite(ctx context.Context, tenantID string) (*sqlTx, error) {
	tx, err := s.beginTenantMCPMutation(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	var exists bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM tenant WHERE id=?)`, tenantID).Scan(&exists)
	if err != nil || !exists {
		_ = tx.Rollback()
		if err != nil {
			return nil, err
		}
		return nil, ErrMCPTenantNotFound
	}
	return tx, nil
}

// beginTenantMCPMutation serializes definition saves and tenant deletion. Postgres uses a
// separate lock namespace so tenant deletion does not change its row-lock order relative to
// other tenant operations. READ COMMITTED sees the winner's rows after waiting for its lock.
// SQLite acquires the database writer lock before reading the tenant or any of its children.
func (s *SQL) beginTenantMCPMutation(ctx context.Context, tenantID string) (*sqlTx, error) {
	var opts *sql.TxOptions
	lock := `UPDATE tenant SET status=status WHERE id=?`
	key := tenantID
	if s.dialect == "postgres" {
		opts = &sql.TxOptions{Isolation: sql.LevelReadCommitted}
		lock = `SELECT pg_advisory_xact_lock(hashtextextended(?, 0))`
		key = "af:mcp-tenant:" + tenantID
	}
	tx, err := s.db.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, lock, key); err != nil {
		_ = tx.Rollback()
		return nil, err
	}
	return tx, nil
}

// Server names use ASCII. Keep case folding independent of the database locale.
func (s *SQL) mcpServerNameSQL() string {
	if s.dialect == "postgres" {
		return `lower(name COLLATE "C")`
	}
	return `lower(name)`
}

func (s *SQL) insertMCPServer(ctx context.Context, tx *sqlTx, tenantID string, m MCPServerRow) (sql.Result, error) {
	return tx.ExecContext(ctx,
		`INSERT INTO mcp_server(id, tenant_id, name, label, transport, url, headers_enc, key_ref,
		   targets, kinds, timeout_ms, enabled, user_secret, auth, oauth_issuer, oauth_client_id, oauth_secret_enc, oauth_key_ref, oauth_scopes,
		   elicitation, group_label, daily_call_limit, limit_revision, catalog_registry, catalog_name, catalog_version,
		   catalog_remote_index, catalog_url, catalog_issuer, catalog_no_oauth, catalog_verdict_at, catalog_issuer_pending,
		   catalog_pin_gen, created_by, created_at, updated_at)
		 SELECT ?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?
		 WHERE NOT EXISTS (SELECT 1 FROM mcp_server WHERE tenant_id=? AND `+s.mcpServerNameSQL()+`=?)
		 ON CONFLICT(tenant_id, name) DO NOTHING`,
		m.ID, tenantID, m.Name, m.Label, m.Transport, m.URL, m.HeadersEnc, m.KeyRef,
		m.Targets, m.Kinds, m.TimeoutMS, b2i(m.Enabled), b2i(m.UserSecret), m.Auth, m.OAuthIssuer, m.OAuthClientID, m.OAuthSecretEnc, m.OAuthKeyRef, m.OAuthScopes,
		m.Elicitation, m.GroupLabel, m.DailyCallLimit, limitRevisionAtCreate(m), m.Catalog.Registry, m.Catalog.Name, m.Catalog.Version,
		m.Catalog.RemoteIndex, m.Catalog.URL, m.Catalog.Issuer, b2i(m.Catalog.NoOAuth), m.Catalog.VerdictAt, m.Catalog.IssuerPending,
		firstPinGen(m.Catalog), m.CreatedBy, m.CreatedAt, m.UpdatedAt,
		tenantID, strings.ToLower(m.Name))
}

// firstPinGen is the pin generation a new row starts at: 1 with a catalog reference, 0 without.
func firstPinGen(c MCPServerCatalog) int64 {
	if c.Registry == "" {
		return 0
	}
	return 1
}

// MCPGroupLabelTarget is one definition of a set that should be labeled, with what it must still
// look like when the label is written. Had is the label it carried when it was read: a target
// that already has one is only re-checked, never written.
type MCPGroupLabelTarget struct {
	ID, Name, URL, OAuthIssuer, OAuthClientID, Had, Label string
	// Absent turns the target into a guard: no row with this name, URL, issuer and client may exist
	// when the write happens (a service of the same run that was not selected and must stay so).
	Absent bool
}

// LabelMCPServers sets group_label on the targets that have none, all or none. Under the tenant's
// mutation lock it re-validates the whole snapshot, labeled targets included: a row whose id, name,
// URL, OAuth issuer and client, or label no longer match (or that is gone) makes ok false and rolls
// everything back. Only the label column is written, so a concurrent edit of anything else is
// never overwritten.
func (s *SQL) LabelMCPServers(ctx context.Context, tenantID string, targets []MCPGroupLabelTarget) (bool, error) {
	tx, err := s.beginMCPServerWrite(ctx, tenantID)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	now := NowTS()
	for _, t := range targets {
		var n int
		if t.Absent {
			if err = tx.QueryRowContext(ctx,
				`SELECT COUNT(*) FROM mcp_server WHERE tenant_id=? AND `+s.mcpServerNameSQL()+`=? AND url=? AND auth='oauth'
				   AND oauth_issuer=? AND oauth_client_id=?`,
				tenantID, strings.ToLower(t.Name), t.URL, t.OAuthIssuer, t.OAuthClientID).Scan(&n); err != nil {
				return false, err
			}
			if n != 0 {
				return false, nil
			}
			continue
		}
		if t.Had != "" {
			err = tx.QueryRowContext(ctx,
				`SELECT COUNT(*) FROM mcp_server WHERE tenant_id=? AND id=? AND name=? AND url=? AND auth='oauth'
				   AND oauth_issuer=? AND oauth_client_id=? AND group_label=?`,
				tenantID, t.ID, t.Name, t.URL, t.OAuthIssuer, t.OAuthClientID, t.Had).Scan(&n)
		} else {
			var res sql.Result
			if res, err = tx.ExecContext(ctx,
				`UPDATE mcp_server SET group_label=?, revision=revision+1, updated_at=?
				 WHERE tenant_id=? AND id=? AND name=? AND url=? AND auth='oauth'
				   AND oauth_issuer=? AND oauth_client_id=? AND group_label=''`,
				t.Label, now, tenantID, t.ID, t.Name, t.URL, t.OAuthIssuer, t.OAuthClientID); err == nil {
				var affected int64
				affected, err = res.RowsAffected()
				n = int(affected)
			}
		}
		if err != nil {
			return false, err
		}
		if n != 1 {
			return false, nil
		}
	}
	return true, tx.Commit()
}

func (s *SQL) UpdateMCPServer(ctx context.Context, m MCPServerRow) error {
	_, err := s.UpdateMCPServerSaved(ctx, m)
	return err
}

// limitRevisionAtCreate is a new row's limit_revision: its first revision when it starts with a
// limit in force. A limit is in force only on an enabled OAuth row, the only one distributed with
// it, so enabling or disabling a limited row changes it as much as a new value does.
func limitRevisionAtCreate(m MCPServerRow) int64 {
	if m.Enabled && m.Auth == "oauth" && m.DailyCallLimit != 0 {
		return 1
	}
	return 0
}

// MCPServerSaved are the columns of an updated row the store decides rather than the caller: the
// label and limit a Keep flag left as they were, and the revision.
type MCPServerSaved struct {
	GroupLabel     string
	DailyCallLimit int64
	Revision       int64
}

// UpdateMCPServerSaved is UpdateMCPServer answering with what this write stored, read in the same
// statement: a re-read after it could return another admin's later save.
func (s *SQL) UpdateMCPServerSaved(ctx context.Context, m MCPServerRow) (MCPServerSaved, error) {
	var saved MCPServerSaved
	tx, err := s.beginMCPServerWrite(ctx, m.TenantID)
	if err != nil {
		return saved, err
	}
	defer tx.Rollback()
	// A catalog reference is never cleared here: the Agent keeps a pin when a definition arrives at
	// the same URL without one (an older or incomplete answer), so a reference the CP dropped while
	// the URL stayed would leave the Agent on the old pin and the bridge on the loose rules. A save
	// that would move what the pin describes (the URL as stored, the auth, the OAuth issuer) or who
	// holds the credential (the member-credential choice, which the Console locks with them) is
	// refused instead: the administrator adopts another version through the catalog, or removes
	// the definition and adds it again. A client registered at exactly the pinned issuer, or none,
	// keeps the pin's server: the bridge serves only a client at the pin.
	var pinned int
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM mcp_server WHERE tenant_id=? AND id=? AND catalog_registry<>''
		   AND (url<>? OR auth<>? OR user_secret<>? OR (oauth_issuer<>? AND ?<>'' AND ?<>catalog_issuer))`,
		m.TenantID, m.ID, m.URL, m.Auth, b2i(m.UserSecret), m.OAuthIssuer, m.OAuthIssuer, m.OAuthIssuer).Scan(&pinned); err != nil {
		return saved, err
	}
	if pinned != 0 {
		return saved, ErrMCPServerCatalogPinned
	}
	err = tx.QueryRowContext(ctx,
		`UPDATE mcp_server SET name=?, label=?, transport=?, url=?, headers_enc=?, key_ref=?,
		   targets=?, kinds=?, timeout_ms=?, enabled=?, user_secret=?, auth=?,
		   oauth_issuer=?, oauth_client_id=?, oauth_secret_enc=?, oauth_key_ref=?, oauth_scopes=?, elicitation=?, group_label=CASE WHEN ?=1 THEN group_label ELSE ? END,
		   daily_call_limit=CASE WHEN ?=1 THEN (CASE WHEN auth='oauth' THEN daily_call_limit ELSE 0 END) ELSE ? END,
		   limit_revision=CASE WHEN (CASE WHEN ?=1 AND ?='oauth' THEN (CASE WHEN ?=1 THEN (CASE WHEN auth='oauth' THEN daily_call_limit ELSE 0 END) ELSE ? END) ELSE 0 END)
		     <> (CASE WHEN enabled<>0 AND auth='oauth' THEN daily_call_limit ELSE 0 END)
		     THEN revision+1 ELSE limit_revision END,
		   revision=revision+1, updated_at=?
		 WHERE tenant_id=? AND id=?
		 AND NOT EXISTS (SELECT 1 FROM mcp_server WHERE tenant_id=? AND id<>? AND `+s.mcpServerNameSQL()+`=?)
		 RETURNING group_label, daily_call_limit, revision`,
		m.Name, m.Label, m.Transport, m.URL, m.HeadersEnc, m.KeyRef,
		m.Targets, m.Kinds, m.TimeoutMS, b2i(m.Enabled), b2i(m.UserSecret), m.Auth,
		m.OAuthIssuer, m.OAuthClientID, m.OAuthSecretEnc, m.OAuthKeyRef, m.OAuthScopes, m.Elicitation, b2i(m.KeepGroupLabel), m.GroupLabel,
		b2i(m.KeepDailyCallLimit), m.DailyCallLimit, b2i(m.Enabled), m.Auth, b2i(m.KeepDailyCallLimit), m.DailyCallLimit,
		m.UpdatedAt,
		m.TenantID, m.ID, m.TenantID, m.ID, strings.ToLower(m.Name)).Scan(&saved.GroupLabel, &saved.DailyCallLimit, &saved.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		var exists bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM mcp_server WHERE tenant_id=? AND id=?)`, m.TenantID, m.ID).Scan(&exists); err != nil {
			return saved, err
		}
		if exists {
			return saved, ErrMCPServerNameTaken
		}
		return saved, tx.Commit()
	}
	if err != nil {
		return saved, err
	}
	return saved, tx.Commit()
}

func (s *SQL) DeleteMCPServer(ctx context.Context, tenantID, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM mcp_server WHERE tenant_id=? AND id=?`, tenantID, id)
	return err
}

// MCPServerAdopt is an administrator's adoption of another version of a pinned definition's
// catalog entry, in place (ADR 0150 decision 5): the URL, the auth, the client's issuer and the
// whole reference, decided against the definition at Revision.
type MCPServerAdopt struct {
	TenantID, ID string
	// Revision is the definition's revision the adoption was decided on.
	Revision    int64
	URL, Auth   string
	OAuthIssuer string
	Catalog     MCPServerCatalog
	UpdatedAt   string
}

// AdoptMCPServerCatalog writes a in one transaction and answers the new revision. Refused, with
// nothing written: a definition that is gone (ErrMCPServerNotFound), was saved since a.Revision
// (ErrMCPServerChanged), is not pinned to the same Registry and name (ErrMCPServerAdoptOther), or
// carries headers of either kind (ErrMCPServerAdoptHeaders), or has a registered client whose
// issuer a would change or whose OAuth it would end (ErrMCPServerAdoptClient). A pending issuer change ends with it: the new reference records what
// the administrator's fresh test selected. The limit's revision moves as UpdateMCPServerSaved moves
// it, when the limit in force changes with the auth.
func (s *SQL) AdoptMCPServerCatalog(ctx context.Context, a MCPServerAdopt) (int64, error) {
	tx, err := s.beginMCPServerWrite(ctx, a.TenantID)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var (
		revision         int64
		registry, name   string
		clientID, issuer string
		headersEnc       string
		userSecret       bool
	)
	err = tx.QueryRowContext(ctx,
		`SELECT revision, catalog_registry, catalog_name, oauth_client_id, oauth_issuer, headers_enc, user_secret<>0
		   FROM mcp_server WHERE tenant_id=? AND id=?`,
		a.TenantID, a.ID).Scan(&revision, &registry, &name, &clientID, &issuer, &headersEnc, &userSecret)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return 0, ErrMCPServerNotFound
	case err != nil:
		return 0, err
	case revision != a.Revision:
		return 0, ErrMCPServerChanged
	case registry == "" || registry != a.Catalog.Registry || name != a.Catalog.Name:
		return 0, ErrMCPServerAdoptOther
	case headersEnc != "" || userSecret:
		return 0, ErrMCPServerAdoptHeaders
	case clientID != "" && (a.Auth != "oauth" || a.OAuthIssuer != issuer):
		return 0, ErrMCPServerAdoptClient
	}
	c := a.Catalog
	var next int64
	err = tx.QueryRowContext(ctx,
		`UPDATE mcp_server SET url=?, auth=?, oauth_issuer=?,
		   catalog_registry=?, catalog_name=?, catalog_version=?, catalog_remote_index=?, catalog_url=?,
		   catalog_issuer=?, catalog_no_oauth=?, catalog_verdict_at=?, catalog_issuer_pending='',
		   catalog_pin_gen=CASE WHEN catalog_url<>? OR catalog_issuer<>? OR catalog_no_oauth<>?
		     THEN catalog_pin_gen+1 ELSE catalog_pin_gen END,
		   limit_revision=CASE WHEN (CASE WHEN enabled<>0 AND ?='oauth' THEN daily_call_limit ELSE 0 END)
		     <> (CASE WHEN enabled<>0 AND auth='oauth' THEN daily_call_limit ELSE 0 END)
		     THEN revision+1 ELSE limit_revision END,
		   revision=revision+1, updated_at=?
		 WHERE tenant_id=? AND id=? AND revision=?
		 RETURNING revision`,
		a.URL, a.Auth, a.OAuthIssuer,
		c.Registry, c.Name, c.Version, c.RemoteIndex, c.URL, c.Issuer, b2i(c.NoOAuth), c.VerdictAt,
		c.URL, c.Issuer, b2i(c.NoOAuth),
		a.Auth, a.UpdatedAt, a.TenantID, a.ID, a.Revision).Scan(&next)
	if err != nil {
		return 0, err
	}
	return next, tx.Commit()
}

// MCPServerIssuerConfirm is one administrator's confirmation of a pinned definition's reported
// issuer change: Issuer replaces the pin, at Revision, while it is still the pending one and
// ActorID still administers the tenant. Audit is written in the same transaction.
type MCPServerIssuerConfirm struct {
	TenantID, ID string
	Revision     int64
	Issuer       string
	ActorID      string
	UpdatedAt    string
	Audit        AuditLog
}

// MCPServerIssuerReport is a workspace's report that a sign-in to a pinned tenant definition found
// another issuer than the pin's: membership MembershipID of TenantID, definition ID at pin
// generation Gen, as read at Revision.
type MCPServerIssuerReport struct {
	TenantID, ID, MembershipID string
	Revision, Gen              int64
	Issuer                     string
	UpdatedAt                  string
	// Audit is written when the report sets the pending issuer, with the reporter's identity as
	// its actor.
	Audit AuditLog
}

// mcpIssuerReportable is the condition on mcp_server (args: revision, gen, issuer) under which a
// report of issuer counts: the definition as the caller read it, enabled, pinned to an OAuth
// issuer at its own URL, still at the generation the reporter's sign-in saw, whose pinned issuer
// is not issuer.
const mcpIssuerReportable = `revision=? AND enabled<>0 AND catalog_registry<>'' AND catalog_no_oauth=0 AND auth='oauth'
	AND catalog_url=url AND catalog_pin_gen=? AND catalog_issuer<>?`

// ReportMCPServerCatalogIssuer records r.Issuer as the pending issuer of the definition, in one
// transaction, when the reporter is an active member of the tenant, the definition is reportable
// (mcpIssuerReportable) and nothing is pending yet: the first report stands until an administrator
// ends it, by confirming an issuer (a new pin generation) or adopting a version (which clears it,
// with or without a new generation). So each definition takes at most one write and one audit row
// per generation and per adoption in it, however many members report and whatever they report: only
// an administrator's action lets a member's report be taken again. pending answers whether the
// definition, still reportable, holds r.Issuer as pending.
//
// The pending issuer is a hint for the administrator, never a gate: the confirmation trusts the
// administrator's own connection test (mcpcatalogsrv issuer_confirm.go), so a report cannot keep
// an administrator from restoring sign-in. The revision does not move, so a save meanwhile does
// not fail on a report. A definition saved since r.Revision answers ErrMCPServerChanged: the
// caller read it before the save, so its eligibility (the headers that open) is to be read again.
func (s *SQL) ReportMCPServerCatalogIssuer(ctx context.Context, r MCPServerIssuerReport) (bool, error) {
	tx, err := s.beginMCPServerWrite(ctx, r.TenantID)
	if errors.Is(err, ErrMCPTenantNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	lock := ""
	if s.dialect == "postgres" {
		lock = " FOR SHARE"
	}
	var active bool
	var identityID string
	err = tx.QueryRowContext(ctx, `SELECT status='active', identity_id FROM membership WHERE id=? AND tenant_id=?`+lock,
		r.MembershipID, r.TenantID).Scan(&active, &identityID)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && !active) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	// Eligibility is read with the pending issuer, so that an acknowledgement of one already held
	// answers as a write would: a disabled definition or a report of another generation answers
	// false whatever is pending.
	var revision int64
	var pending string
	var reportable bool
	err = tx.QueryRowContext(ctx, `SELECT revision, catalog_issuer_pending, CASE WHEN `+mcpIssuerReportable+` THEN 1 ELSE 0 END
		FROM mcp_server WHERE tenant_id=? AND id=?`, r.Revision, r.Gen, r.Issuer, r.TenantID, r.ID).
		Scan(&revision, &pending, &reportable)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return false, nil
	case err != nil:
		return false, err
	case revision != r.Revision:
		return false, ErrMCPServerChanged
	case !reportable:
		return false, nil
	case pending != "":
		return pending == r.Issuer, nil
	}
	res, err := tx.ExecContext(ctx, `UPDATE mcp_server SET catalog_issuer_pending=?, updated_at=?
		WHERE tenant_id=? AND id=? AND catalog_issuer_pending='' AND `+mcpIssuerReportable,
		r.Issuer, r.UpdatedAt, r.TenantID, r.ID, r.Revision, r.Gen, r.Issuer)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil || n != 1 {
		return false, err
	}
	// The member whose workspace reported, read under the fence.
	r.Audit.ActorID = identityID
	if err := insertAuditRow(ctx, tx, r.Audit); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

// ConfirmMCPServerCatalogIssuer moves a pinned definition's issuer to c.Issuer and ends the pending
// change, in one transaction, and answers the new revision. Refused, with nothing written: a
// definition that is gone (ErrMCPServerNotFound), was saved since c.Revision (ErrMCPServerChanged),
// is not pinned to an OAuth issuer at its own URL (ErrMCPServerNotPinnedOAuth), is pinned to c.Issuer
// already (ErrMCPServerIssuerUnchanged), or has a registered client at another
// issuer than c.Issuer (ErrMCPServerAdoptClient), which the pin would then never match. An actor
// who no longer administers the tenant is refused too (ErrMCPServerNotTenantAdmin): the role is
// read here, under a lock a demotion has to wait for, so a demotion either commits first and is
// seen, or commits after this write. The audit row commits or rolls back with the pin.
func (s *SQL) ConfirmMCPServerCatalogIssuer(ctx context.Context, c MCPServerIssuerConfirm) (int64, error) {
	tx, err := s.beginMCPServerWrite(ctx, c.TenantID)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if err := s.tenantAdminFence(ctx, tx, c.ActorID, c.TenantID); err != nil {
		return 0, err
	}
	var (
		revision                       int64
		registry, catURL, url, auth    string
		noOAuth                        bool
		pinned, clientID, clientIssuer string
	)
	err = tx.QueryRowContext(ctx,
		`SELECT revision, catalog_registry, catalog_url, url, auth, catalog_no_oauth<>0, catalog_issuer,
		   oauth_client_id, oauth_issuer FROM mcp_server WHERE tenant_id=? AND id=?`,
		c.TenantID, c.ID).Scan(&revision, &registry, &catURL, &url, &auth, &noOAuth, &pinned, &clientID, &clientIssuer)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return 0, ErrMCPServerNotFound
	case err != nil:
		return 0, err
	case revision != c.Revision:
		return 0, ErrMCPServerChanged
	case registry == "" || noOAuth || auth != "oauth" || catURL != url:
		return 0, ErrMCPServerNotPinnedOAuth
	// The pending issuer is not read: it is a member's report, a hint. What the administrator's own
	// connection test selected (the caller's c.Issuer) is what moves the pin.
	case pinned == c.Issuer:
		return 0, ErrMCPServerIssuerUnchanged
	case clientID != "" && clientIssuer != c.Issuer:
		return 0, ErrMCPServerAdoptClient
	}
	var next int64
	err = tx.QueryRowContext(ctx,
		`UPDATE mcp_server SET catalog_issuer=?, catalog_issuer_pending='', catalog_pin_gen=catalog_pin_gen+1,
		   revision=revision+1, updated_at=?
		 WHERE tenant_id=? AND id=? AND revision=?
		 RETURNING revision`,
		c.Issuer, c.UpdatedAt, c.TenantID, c.ID, c.Revision).Scan(&next)
	if err != nil {
		return 0, err
	}
	if err := insertAuditRow(ctx, tx, c.Audit); err != nil {
		return 0, err
	}
	return next, tx.Commit()
}

// tenantAdminFence refuses, inside tx, an actor who is neither a platform operator nor an active
// administrator of the tenant. On Postgres the rows read are locked FOR SHARE, so a concurrent
// role or status change waits for tx; SQLite's tx already holds the database writer lock.
func (s *SQL) tenantAdminFence(ctx context.Context, tx *sqlTx, actorID, tenantID string) error {
	lock := ""
	if s.dialect == "postgres" {
		lock = " FOR SHARE"
	}
	var role string
	err := tx.QueryRowContext(ctx, `SELECT role FROM identity WHERE id=?`+lock, actorID).Scan(&role)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return ErrMCPServerNotTenantAdmin
	case err != nil:
		return err
	case role == "super_admin":
		return nil
	}
	var mrole, status string
	err = tx.QueryRowContext(ctx, `SELECT role, status FROM membership WHERE identity_id=? AND tenant_id=?`+lock,
		actorID, tenantID).Scan(&mrole, &status)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return ErrMCPServerNotTenantAdmin
	case err != nil:
		return err
	case mrole != "tenant_admin" || status != "active":
		return ErrMCPServerNotTenantAdmin
	}
	return nil
}
