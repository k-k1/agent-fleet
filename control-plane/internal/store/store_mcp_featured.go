package store

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
)

// MCPShortlistSource is the id of the one shortlist the deployment takes in: mcporigin's.
const MCPShortlistSource = "mcporigin"

// MCPShortlistFetch is the deployment's copy of mcporigin's shortlist (ADR 0150 decision 4):
// the newest publication that passed validation, and how the latest attempt went. Body is the
// JSON of the featured list it offers (mcpcatalog.FeaturedList), Digest its digest, GeneratedAt
// its publication time and FetchedAt the attempt that stored it; all four are empty or zero
// before the first success. VerifiedDigest binds verification to the copy, including across
// writes by a Control Plane that does not know this column. AttemptAt and LastError are the
// latest attempt by its start time, LastError "" when it succeeded, else a failure code
// (MCPFailureCode). Times are Unix milliseconds.
type MCPShortlistFetch struct {
	Body, Digest   string
	GeneratedAt    int64
	FetchedAt      int64
	AttemptAt      int64
	LastError      string
	VerifiedDigest string
}

// CanApply gates both the change set and the transactional apply. After a failed verified
// attempt the tenant keeps its applied list until a fetch confirms a publication again.
func (f MCPShortlistFetch) CanApply(requireVerified bool) bool {
	return f.Digest != "" && (!requireVerified || (f.VerifiedDigest == f.Digest && f.LastError == ""))
}

// MCPShortlistOutcome is what became of a fetched publication.
type MCPShortlistOutcome int

const (
	// MCPShortlistStored: replaces the copy with a newer or newly verified publication.
	MCPShortlistStored MCPShortlistOutcome = iota
	// MCPShortlistSame: the copy's own publication again (same time, same digest).
	MCPShortlistSame
	// MCPShortlistOlder: older than the copy, which stays. The attempt is recorded as failed
	// with MCPShortlistNotNewerCode: it did not confirm the copy (ADR 0150 decision 4 refuses an
	// older publication), so the copy is not counted as fresh and the retry comes sooner.
	MCPShortlistOlder
	// MCPShortlistConflict: the copy's publication time with other content. The copy stays and
	// the attempt is recorded as failed with MCPShortlistConflictCode.
	MCPShortlistConflict
)

// MCPShortlistConflictCode is the failure an MCPShortlistConflict records: a publication with
// the copy's generatedAt and other content.
const MCPShortlistConflictCode = "conflict"

// MCPShortlistNotNewerCode is the failure an MCPShortlistOlder records; mcpcatalog.FailureKind
// gives the same code for an older publication refused before the store.
const MCPShortlistNotNewerCode = "not-newer"

// MCPFeaturedHead is one tenant's featured-list state. Digest is "" while the tenant holds
// no list. AppliedBy is the identity that applied it, or MCPFeaturedAuto.
type MCPFeaturedHead struct {
	Digest         string
	GeneratedAt    int64
	SpecVersion    string
	ProminenceList string
	AppliedAt      int64
	AppliedBy      string
	AutoApply      bool
	AutoErrorAt    int64
	AutoError      string
}

// MCPFeaturedAuto is the AppliedBy of an automatic apply.
const MCPFeaturedAuto = "auto"

// Held reports whether the tenant holds a list.
func (h MCPFeaturedHead) Held() bool { return h.Digest != "" }

// MCPFeaturedRemoteRow is one remote of a tenant's applied list, in Position order. URL is
// mcporigin's redacted form, URLUnchanged its evidence that the form is the Registry's URL as
// listed. RelativeTo and ListedBy are JSON, "" when absent; ReadAt is 0 when mcporigin had not
// read the remote.
type MCPFeaturedRemoteRow struct {
	Position      int
	Name, Version string
	Title         string
	RemoteIndex   int
	URL           string
	URLUnchanged  bool
	Tier          string
	RelativeTo    string
	UnconfirmedBy string
	WarningBy     string
	IssuerHost    string
	ReadAt        int64
	ListedBy      string
}

// MCPFeaturedStore keeps the shortlist copy and each tenant's applied featured list. Every
// tenant statement carries tenant_id.
//
// The audit rows these writes take are built by the caller from the operation and metadata
// (digests, publication times, counts, on or off): never a URL, a request body or the text of
// a fetch error, which can carry a URL. An audit row for another tenant than the one written is
// refused (ErrMCPFeaturedAuditTenant) and nothing is written.
//
// The failures kept (the copy's last_error, a tenant's auto_error) are codes, never an error's
// text, for the same reason: the caller passes mcpcatalog.FailureKind(err), and anything that is
// not of a code's shape (MCPFailureCode) is refused (ErrMCPFailureCode) and nothing is written.
type MCPFeaturedStore interface {
	// GetMCPShortlistFetch reads the deployment's copy; found is false before any attempt.
	GetMCPShortlistFetch(ctx context.Context) (f MCPShortlistFetch, found bool, err error)
	// RecordMCPShortlistFetch records a validated publication fetched by the attempt started at
	// attemptAt. The copy moves to it when it is newer or when it replaces an unverified
	// copy of the same generation. The attempt's result replaces the recorded one only
	// when no later-started attempt is recorded.
	RecordMCPShortlistFetch(ctx context.Context, body, digest string, generatedAt, attemptAt int64, verified bool) (MCPShortlistOutcome, error)
	// RecordMCPShortlistFetchFailure records the failure code of an attempt started at
	// attemptAt, unless a later-started attempt is recorded. The copy stays.
	RecordMCPShortlistFetchFailure(ctx context.Context, attemptAt int64, code string) error

	// GetTenantMCPFeatured reads a tenant's head and its applied remotes in order. A tenant
	// with no row has the zero head and no remotes.
	GetTenantMCPFeatured(ctx context.Context, tenantID string) (MCPFeaturedHead, []MCPFeaturedRemoteRow, error)
	// ApplyTenantMCPFeatured replaces the tenant's list in one step with head's publication
	// and rows, only while the deployment's copy is still that publication (head.Digest, read
	// and held locked until the commit) and passes the verification requirement, the list the tenant
	// holds has digest base ("" = none held), and the publication is newer than the held one. An
	// automatic apply (auto) also needs the tenant to hold a list and still have the automatic apply
	// on, read under the same lock; its AppliedBy
	// is MCPFeaturedAuto, and a manual one names an identity. Otherwise nothing changes and the
	// error says why. AutoApply and the automatic apply's failure in head are not written; a
	// successful apply clears that failure. audit is written in the same transaction.
	ApplyTenantMCPFeatured(ctx context.Context, tenantID, base string, auto, requireVerified bool, head MCPFeaturedHead, rows []MCPFeaturedRemoteRow, audit AuditLog) error
	// SetTenantMCPFeaturedAuto turns the automatic apply on or off for the tenant, with the
	// audit row audit builds from the value it replaced, in one transaction, and returns that
	// value.
	SetTenantMCPFeaturedAuto(ctx context.Context, tenantID string, on bool, audit func(before bool) AuditLog) (before bool, err error)
	// RecordTenantMCPFeaturedAutoError records the failure code of an automatic apply, started
	// at at, against the held list with digest saw, only while the tenant still holds that list,
	// applies automatically, and has no failure recorded from a later-started attempt: an old
	// attempt's failure never lands on a list applied since, after the switch went off, or over
	// a newer failure. recorded says whether it was.
	RecordTenantMCPFeaturedAutoError(ctx context.Context, tenantID, saw string, at int64, code string) (recorded bool, err error)
	// ListTenantsMCPFeaturedAuto lists the tenants that hold a list and apply automatically.
	ListTenantsMCPFeaturedAuto(ctx context.Context) ([]string, error)
}

var (
	// ErrMCPFeaturedBaseChanged: the tenant's list is not the one the change set was computed
	// against. The change set is computed again (ADR 0150 decision 4).
	ErrMCPFeaturedBaseChanged = errors.New("the tenant's featured list changed meanwhile")
	// ErrMCPFeaturedPublicationMoved: the deployment's copy is no longer the publication being
	// applied. The change set is computed again.
	ErrMCPFeaturedPublicationMoved = errors.New("the shortlist copy changed meanwhile")
	// ErrMCPFeaturedNotNewer: the publication is no newer than the list the tenant holds.
	ErrMCPFeaturedNotNewer = errors.New("the publication is not newer than the tenant's featured list")
	// ErrMCPFeaturedAutoOff: an automatic apply for a tenant that holds no list, or whose
	// automatic apply is off by now.
	ErrMCPFeaturedAutoOff = errors.New("the tenant's featured list is not applied automatically")
	// ErrMCPFeaturedAuditTenant: the audit row names another tenant than the one written.
	ErrMCPFeaturedAuditTenant = errors.New("the audit row is for another tenant")
	// ErrMCPFailureCode: a failure to record that is not a code (MCPFailureCode).
	ErrMCPFailureCode = errors.New("a recorded failure must be a code, never an error's text")
)

// mcpFailureCodeRe is the shape of a failure code: lower-case words and digits joined by "-"
// ("timeout", "http-503"). No URL, address or quoted value fits it.
var mcpFailureCodeRe = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// MCPFailureCode reports whether code may be recorded as a failure.
func MCPFailureCode(code string) bool { return len(code) <= 64 && mcpFailureCodeRe.MatchString(code) }

const mcpShortlistCols = `body, digest, generated_at, fetched_at, attempt_at, last_error, verified_digest`

func scanMCPShortlist(row scanner) (MCPShortlistFetch, error) {
	var f MCPShortlistFetch
	err := row.Scan(&f.Body, &f.Digest, &f.GeneratedAt, &f.FetchedAt, &f.AttemptAt, &f.LastError, &f.VerifiedDigest)
	return f, err
}

func (s *SQL) GetMCPShortlistFetch(ctx context.Context) (MCPShortlistFetch, bool, error) {
	f, err := scanMCPShortlist(s.db.QueryRowContext(ctx,
		`SELECT `+mcpShortlistCols+` FROM mcp_shortlist_fetch WHERE id=?`, MCPShortlistSource))
	if errors.Is(err, sql.ErrNoRows) {
		return MCPShortlistFetch{}, false, nil
	}
	return f, err == nil, err
}

// lockMCPShortlistFetch makes the copy's row if it is missing and returns it locked: the two
// orders (the copy's publication time, the attempts' start time) are decided on what the row
// holds, so two attempts finishing together never both win.
func (s *SQL) lockMCPShortlistFetch(ctx context.Context) (*sqlTx, MCPShortlistFetch, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, MCPShortlistFetch{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO mcp_shortlist_fetch (id) VALUES(?) ON CONFLICT(id) DO NOTHING`, MCPShortlistSource); err != nil {
		tx.Rollback()
		return nil, MCPShortlistFetch{}, err
	}
	lock := ""
	if s.dialect == "postgres" {
		lock = " FOR UPDATE"
	}
	f, err := scanMCPShortlist(tx.QueryRowContext(ctx,
		`SELECT `+mcpShortlistCols+` FROM mcp_shortlist_fetch WHERE id=?`+lock, MCPShortlistSource))
	if err != nil {
		tx.Rollback()
		return nil, MCPShortlistFetch{}, err
	}
	return tx, f, nil
}

func (s *SQL) RecordMCPShortlistFetch(ctx context.Context, body, digest string, generatedAt, attemptAt int64, verified bool) (MCPShortlistOutcome, error) {
	tx, f, err := s.lockMCPShortlistFetch(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var out MCPShortlistOutcome
	result := ""
	switch {
	case f.Digest != "" && generatedAt < f.GeneratedAt:
		out = MCPShortlistOlder
		result = MCPShortlistNotNewerCode
	case f.Digest == "" || generatedAt > f.GeneratedAt || (verified && f.VerifiedDigest != f.Digest):
		out = MCPShortlistStored
		f.Body, f.Digest, f.GeneratedAt, f.FetchedAt = body, digest, generatedAt, attemptAt
		f.VerifiedDigest = ""
		if verified {
			f.VerifiedDigest = digest
		}
	case digest == f.Digest:
		out = MCPShortlistSame
		if attemptAt >= f.AttemptAt {
			f.VerifiedDigest = ""
			if verified {
				f.VerifiedDigest = digest
			}
		}
	default:
		out = MCPShortlistConflict
		result = MCPShortlistConflictCode
	}
	if attemptAt >= f.AttemptAt {
		f.AttemptAt, f.LastError = attemptAt, result
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE mcp_shortlist_fetch SET body=?, digest=?, generated_at=?, fetched_at=?, attempt_at=?, last_error=?, verified_digest=? WHERE id=?`,
		f.Body, f.Digest, f.GeneratedAt, f.FetchedAt, f.AttemptAt, f.LastError, f.VerifiedDigest, MCPShortlistSource); err != nil {
		return 0, err
	}
	return out, tx.Commit()
}

func (s *SQL) RecordMCPShortlistFetchFailure(ctx context.Context, attemptAt int64, code string) error {
	if !MCPFailureCode(code) {
		return ErrMCPFailureCode
	}
	tx, f, err := s.lockMCPShortlistFetch(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if attemptAt < f.AttemptAt {
		return tx.Commit()
	}
	if _, err := tx.ExecContext(ctx, `UPDATE mcp_shortlist_fetch SET attempt_at=?, last_error=? WHERE id=?`,
		attemptAt, code, MCPShortlistSource); err != nil {
		return err
	}
	return tx.Commit()
}

const mcpFeaturedHeadCols = `digest, generated_at, spec_version, prominence_list, applied_at, applied_by, auto_apply, auto_error_at, auto_error`

func scanMCPFeaturedHead(row scanner) (MCPFeaturedHead, error) {
	var h MCPFeaturedHead
	var auto int
	err := row.Scan(&h.Digest, &h.GeneratedAt, &h.SpecVersion, &h.ProminenceList, &h.AppliedAt, &h.AppliedBy, &auto, &h.AutoErrorAt, &h.AutoError)
	h.AutoApply = auto != 0
	return h, err
}

func (s *SQL) GetTenantMCPFeatured(ctx context.Context, tenantID string) (MCPFeaturedHead, []MCPFeaturedRemoteRow, error) {
	// One transaction, so the head and the remotes are of the same apply.
	var opts *sql.TxOptions
	if s.dialect == "postgres" {
		// Read committed, Postgres's default, may see the head of one apply and the remotes of
		// the next.
		opts = &sql.TxOptions{Isolation: sql.LevelRepeatableRead}
	}
	tx, err := s.db.BeginTx(ctx, opts)
	if err != nil {
		return MCPFeaturedHead{}, nil, err
	}
	defer tx.Rollback()
	h, err := scanMCPFeaturedHead(tx.QueryRowContext(ctx, `SELECT `+mcpFeaturedHeadCols+` FROM tenant_mcp_featured WHERE tenant_id=?`, tenantID))
	if errors.Is(err, sql.ErrNoRows) {
		return MCPFeaturedHead{}, nil, nil
	}
	if err != nil {
		return MCPFeaturedHead{}, nil, err
	}
	rows, err := tx.QueryContext(ctx,
		`SELECT position, name, version, title, remote_index, url, url_unchanged, tier, relative_to, unconfirmed_by, warning_by,
		   issuer_host, read_at, listed_by
		 FROM tenant_mcp_featured_remote WHERE tenant_id=? ORDER BY position`, tenantID)
	if err != nil {
		return MCPFeaturedHead{}, nil, err
	}
	defer rows.Close()
	var out []MCPFeaturedRemoteRow
	for rows.Next() {
		var r MCPFeaturedRemoteRow
		var unchanged int
		if err := rows.Scan(&r.Position, &r.Name, &r.Version, &r.Title, &r.RemoteIndex, &r.URL, &unchanged, &r.Tier, &r.RelativeTo,
			&r.UnconfirmedBy, &r.WarningBy, &r.IssuerHost, &r.ReadAt, &r.ListedBy); err != nil {
			return MCPFeaturedHead{}, nil, err
		}
		r.URLUnchanged = unchanged != 0
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return MCPFeaturedHead{}, nil, err
	}
	return h, out, tx.Commit()
}

func (s *SQL) ApplyTenantMCPFeatured(ctx context.Context, tenantID, base string, auto, requireVerified bool, head MCPFeaturedHead, rows []MCPFeaturedRemoteRow, audit AuditLog) error {
	if head.Digest == "" {
		return errors.New("store: a featured list without a digest")
	}
	if auto != (head.AppliedBy == MCPFeaturedAuto) || head.AppliedBy == "" {
		return errors.New("store: an automatic apply is applied by \"auto\", a manual one by an identity")
	}
	if audit.TenantID != tenantID {
		return ErrMCPFeaturedAuditTenant
	}
	// The tenant lock that definition saves and tenant deletion take: an apply never lands in
	// a tenant being deleted, and two applies to one tenant, or an apply and the switch, go one
	// after the other.
	tx, err := s.beginMCPServerWrite(ctx, tenantID)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	held, err := scanMCPFeaturedHead(tx.QueryRowContext(ctx, `SELECT `+mcpFeaturedHeadCols+` FROM tenant_mcp_featured WHERE tenant_id=?`, tenantID))
	switch {
	case errors.Is(err, sql.ErrNoRows):
		held = MCPFeaturedHead{}
	case err != nil:
		return err
	}
	// The automatic apply was decided on a list of tenants read earlier: the switch may have
	// gone off since. The first list is always an admin's.
	if auto && !(held.Held() && held.AutoApply) {
		return ErrMCPFeaturedAutoOff
	}
	if held.Digest != base {
		return ErrMCPFeaturedBaseChanged
	}
	if held.Held() && head.GeneratedAt <= held.GeneratedAt {
		return ErrMCPFeaturedNotNewer
	}
	// The copy is read last, under a shared lock held until the commit: a fetch storing a newer
	// publication (an exclusive lock) waits for this commit, or this apply sees it and is
	// refused, while applies to other tenants read the copy side by side. A fetch never takes a
	// tenant lock, so the two orders cannot deadlock.
	lock := ""
	if s.dialect == "postgres" {
		lock = " FOR SHARE"
	}
	var copy MCPShortlistFetch
	switch err := tx.QueryRowContext(ctx, `SELECT digest, last_error, verified_digest FROM mcp_shortlist_fetch WHERE id=?`+lock,
		MCPShortlistSource).Scan(&copy.Digest, &copy.LastError, &copy.VerifiedDigest); {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return err
	}
	if copy.Digest != head.Digest || !copy.CanApply(requireVerified) {
		return ErrMCPFeaturedPublicationMoved
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO tenant_mcp_featured (tenant_id, digest, generated_at, spec_version, prominence_list, applied_at, applied_by)
		 VALUES(?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(tenant_id) DO UPDATE SET digest=excluded.digest, generated_at=excluded.generated_at,
		   spec_version=excluded.spec_version, prominence_list=excluded.prominence_list, applied_at=excluded.applied_at,
		   applied_by=excluded.applied_by, auto_error_at=0, auto_error=''`,
		tenantID, head.Digest, head.GeneratedAt, head.SpecVersion, head.ProminenceList, head.AppliedAt, head.AppliedBy); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM tenant_mcp_featured_remote WHERE tenant_id=?`, tenantID); err != nil {
		return err
	}
	for _, r := range rows {
		unchanged := 0
		if r.URLUnchanged {
			unchanged = 1
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO tenant_mcp_featured_remote (tenant_id, position, name, version, title, remote_index, url, url_unchanged, tier,
			   relative_to, unconfirmed_by, warning_by, issuer_host, read_at, listed_by)
			 VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			tenantID, r.Position, r.Name, r.Version, r.Title, r.RemoteIndex, r.URL, unchanged, r.Tier,
			r.RelativeTo, r.UnconfirmedBy, r.WarningBy, r.IssuerHost, r.ReadAt, r.ListedBy); err != nil {
			return err
		}
	}
	if err := insertAuditRow(ctx, tx, audit); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *SQL) SetTenantMCPFeaturedAuto(ctx context.Context, tenantID string, on bool, audit func(before bool) AuditLog) (bool, error) {
	v := 0
	if on {
		v = 1
	}
	// The tenant lock, as for an apply: the row is never made for a tenant being deleted, and
	// an automatic apply sees the switch either before or after this write, never during it.
	tx, err := s.beginMCPServerWrite(ctx, tenantID)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var before int
	switch err := tx.QueryRowContext(ctx, `SELECT auto_apply FROM tenant_mcp_featured WHERE tenant_id=?`, tenantID).Scan(&before); {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return false, err
	}
	a := audit(before != 0)
	if a.TenantID != tenantID {
		return false, ErrMCPFeaturedAuditTenant
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO tenant_mcp_featured (tenant_id, auto_apply) VALUES(?, ?)
		 ON CONFLICT(tenant_id) DO UPDATE SET auto_apply=excluded.auto_apply`, tenantID, v); err != nil {
		return false, err
	}
	if err := insertAuditRow(ctx, tx, a); err != nil {
		return false, err
	}
	return before != 0, tx.Commit()
}

func (s *SQL) RecordTenantMCPFeaturedAutoError(ctx context.Context, tenantID, saw string, at int64, code string) (bool, error) {
	if !MCPFailureCode(code) {
		return false, ErrMCPFailureCode
	}
	if saw == "" {
		return false, nil
	}
	// One statement, so the conditions and the write are one step on both dialects.
	res, err := s.db.ExecContext(ctx,
		`UPDATE tenant_mcp_featured SET auto_error_at=?, auto_error=?
		 WHERE tenant_id=? AND digest=? AND auto_apply<>0 AND auto_error_at<=?`,
		at, code, tenantID, saw, at)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

func (s *SQL) ListTenantsMCPFeaturedAuto(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT tenant_id FROM tenant_mcp_featured WHERE auto_apply<>0 AND digest<>'' ORDER BY tenant_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}
