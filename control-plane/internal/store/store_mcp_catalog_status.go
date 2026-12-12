package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// MCPCatalogStatusKey names one Registry version an MCP catalog definition was made from.
type MCPCatalogStatusKey struct {
	Registry, Name, Version string
}

// MCPCatalogStatus is the daily status check's row for one key (ADR 0150 decision 1). Times
// are Unix milliseconds.
type MCPCatalogStatus struct {
	MCPCatalogStatusKey
	// Status, StatusMessage and StatusAt are the last successful read of the exact version
	// (the Registry's status, or "missing"), recorded even when the check's other reads fail.
	Status        string
	StatusMessage string
	StatusAt      int64
	// Snapshot is the last check whose reads all succeeded, as the catalog wrote it; "" before
	// the first. CheckedAt is when it was taken, 0 before the first.
	Snapshot  string
	CheckedAt int64
	// AttemptAt is the last read, successful or not; Failures counts the checks that failed
	// since the last whole one; NextAt is when the next read is due.
	AttemptAt int64
	Failures  int
	NextAt    int64
}

// MCPCatalogClaimBudget bounds what claims may make the Control Plane read.
type MCPCatalogClaimBudget struct {
	// PerMembership and PerTenant bound the claims a membership and a tenant hold; Rows bounds
	// the status rows a claim names. A row the tenants' pool admitted is counted there too, and
	// only there while no claim names it (TrackTenantMCPCatalogVersions), so a tenant's
	// administrators cannot use up the members' rows.
	PerMembership, PerTenant, Rows int
}

// MCPCatalogVersionUse is a tenant definition pinned to a catalog version, with its tenant's slug.
type MCPCatalogVersionUse struct {
	TenantID, TenantSlug, ServerID, Name, Label string
	// Count is how many definitions of the tenant pin the version, those not listed included.
	Count int
}

// MCPCatalogClaimed is one of a membership's claims, with its row as it stands.
type MCPCatalogClaimed struct {
	ClaimedAt int64
	Row       MCPCatalogStatus
}

// MCPCatalogVersionRead is a successful read of a key's exact version.
type MCPCatalogVersionRead struct{ Status, Message string }

// MCPCatalogCheck is the outcome of one check of a key.
type MCPCatalogCheck struct {
	// Version is the exact version's read, nil when it failed.
	Version *MCPCatalogVersionRead
	// Snapshot is the whole check, "" when any read failed.
	Snapshot string
	// StartedAt is when the exact version's read was sent: status_at and checked_at, so that
	// nothing read before a member's claim is dated after it. At is when the check ended
	// (attempt_at). NextAt is the next read.
	StartedAt, At, NextAt int64
	// ResetGone drops the version's gone-version deliveries (mcp_catalog_gone_notice) in the
	// transaction that records the check: the version is offered again, so a later deletion is a
	// new one. Both commit or neither does, or a deletion recorded as still current could be told
	// twice, or one that follows a recorded recovery not at all.
	ResetGone bool
}

// MCPCatalogStatusStore keeps the daily status check's rows and the claims on them. A row is
// shared by every membership that holds a definition of its version; a claim is one
// membership's, and dates what that member may see of the row.
type MCPCatalogStatusStore interface {
	// ClaimMCPCatalogStatus claims keys for membership (of tenant) at now and returns each
	// key's claimed_at; a key missing from the map is not claimed (over a budget, or a newer list
	// was acted on). The caller claims only what the Control Plane recorded the member adding:
	// the add itself (gen 0), or the list of generation gen that named keys with that evidence.
	// The latter claims nothing once a newer list was acted on (TouchMCPCatalogClaims): that list
	// decides. A claim is seen by gen, or by the add by the newest generation issued, so a list
	// already asked for when the add finished does not release it. seen_at and seen_gen only
	// move forward. A new claim is made
	// while the membership and the tenant hold fewer claims than their budgets and the table
	// holds fewer rows than its own, whether or not the key has a row, so that a refusal says
	// nothing about other members' versions. A new claim on a row with no failures makes it due
	// at now, so the claimer's first answer is a check made after the claim; a row waiting out
	// failures keeps its wait. Either way the key's row exists afterwards. The claims are made in
	// one transaction under the lock prune takes too, so concurrent claims never pass a budget
	// and a prune never deletes a row a claim is being made on. made counts the new claims.
	ClaimMCPCatalogStatus(ctx context.Context, membershipID, tenantID string, keys []MCPCatalogStatusKey, now, gen int64,
		b MCPCatalogClaimBudget) (claimedAt map[MCPCatalogStatusKey]int64, made int, err error)
	// BeginMCPCatalogList issues membership's next list generation, before its Agent is asked for
	// the list: a number larger than every one issued before, whatever any clock says.
	BeginMCPCatalogList(ctx context.Context, membershipID string, now int64) (gen int64, err error)
	// TouchMCPCatalogClaims reconciles membership's claims with the keys its Agent listed in the
	// list of generation gen: a listed claim is renewed (seen_at now, seen_gen gen, neither moved
	// back) and its row made again (due at now) if it went; a claim not listed and not seen by
	// gen or a newer generation is released. The lists of one membership are acted on one at a
	// time, newest wins: a list older than one already acted on changes nothing and only reads
	// the claims it lists. gen becomes the generation applied. It never claims a key: a listed key
	// without a claim is absent from the result. Its work is bounded by the membership's claims,
	// not by the list: one read of them with their rows, then one statement per claim renewed or
	// released, and per row made again. restored counts those rows.
	TouchMCPCatalogClaims(ctx context.Context, membershipID string, listed []MCPCatalogStatusKey, now, gen int64) (
		claimed map[MCPCatalogStatusKey]MCPCatalogClaimed, restored int, err error)
	// DueMCPCatalogStatus lists up to limit rows due at now (next_at <= now), the longest
	// overdue first.
	DueMCPCatalogStatus(ctx context.Context, now int64, limit int) ([]MCPCatalogStatus, error)
	// RecordMCPCatalogCheck stores one check of key in one statement, under the claims' lock
	// (shared), so a claim not yet committed is either seen by it or sees its outcome. A version read replaces
	// the status. A snapshot is a whole check: it replaces the last one and clears failures;
	// without one failures goes up by one and the last whole check is kept. The next read is
	// due at NextAt, except after a whole check started before a claim on the key was made:
	// that claimer cannot be shown it, so the row stays due at At.
	RecordMCPCatalogCheck(ctx context.Context, key MCPCatalogStatusKey, c MCPCatalogCheck) error
	// PruneMCPCatalogStatus deletes the claims last seen before seenBefore, ends the tenants'
	// admission of the rows no tenant definition names any more, drops the gone-version deliveries
	// of a tenant that no longer pins the version or a membership that is gone, then deletes the
	// rows neither a claim names nor the tenants' pool holds, and returns how many rows went.
	PruneMCPCatalogStatus(ctx context.Context, seenBefore int64) (int64, error)
	// TrackTenantMCPCatalogVersions admits into the tenants' pool, while it holds fewer than
	// maxRows rows, the versions of registry tenant definitions are pinned to (mcp_server's
	// catalog reference) that it does not hold, oldest definition first. It first ends the
	// admission of every other registry's rows: the checker cannot read them, so they would hold
	// slots the configured registry's definitions need, and the prune then deletes those no claim
	// names. a row is made for each, due at
	// now, or a row a member's claim made is marked. Only this admits, so a member's claim on a
	// pinned version takes no slot of the pool and leaves nothing it keeps once the claim goes: the
	// pool never holds more than maxRows, however claims come and go. A row admitted is never
	// displaced while a definition names it: at maxRows, a version first pinned later waits until
	// one goes, whichever tenant it is in (each tenant holds at most MaxTenantMCPServers). A tenant
	// definition is an administrator's own write, its evidence, so no claim is made. made counts
	// the rows admitted; full says the pool left versions out.
	TrackTenantMCPCatalogVersions(ctx context.Context, registry string, now int64, maxRows int) (made int, full bool, err error)
	// MCPCatalogVersionUses lists the definitions pinned to key of tenantIDs that are active, at
	// most perTenant of each, by tenant slug then definition name.
	MCPCatalogVersionUses(ctx context.Context, key MCPCatalogStatusKey, tenantIDs []string, perTenant int) ([]MCPCatalogVersionUse, error)
	// TenantMCPCatalogStatus answers the status rows the tenants' pool holds (tenant_admitted) for
	// the versions of registry the tenant's definitions pin, by key. A pinned version the pool
	// does not hold (it was full, or the definition is from another registry) has no entry.
	TenantMCPCatalogStatus(ctx context.Context, tenantID, registry string) (map[MCPCatalogStatusKey]MCPCatalogStatus, error)
	// TellMCPCatalogVersionGone tells tenantID's administrators that key is gone, each at most once
	// for as long as the tenant pins it: in one transaction, it records a delivery
	// (mcp_catalog_gone_notice) for every membership that is, in that same statement, an active
	// tenant_admin of the tenant, while the tenant is active and pins key, and has none; then it
	// inserts note(membershipID) for exactly those. told counts them.
	TellMCPCatalogVersionGone(ctx context.Context, key MCPCatalogStatusKey, tenantID string, at int64,
		note func(membershipID string) Notification) (told int, err error)
	// MCPCatalogVersionUntoldTenants lists, at most limit, the active tenants pinning key that have
	// an active tenant_admin not told it is gone: the ones a telling still has work for. The
	// tenant attempted longest ago comes first (never attempted before any), then by slug.
	MCPCatalogVersionUntoldTenants(ctx context.Context, key MCPCatalogStatusKey, limit int) ([]string, error)
	// MarkMCPCatalogGoneAttempt dates tenantID's telling of key at at, before it is made: a telling
	// that then times out still moves the tenant behind the others.
	MarkMCPCatalogGoneAttempt(ctx context.Context, key MCPCatalogStatusKey, tenantID string, at int64) error
	// RecordMCPCatalogAdd records that actor (in tenant) added key through the Control Plane, at
	// at: the evidence a claim is made on.
	RecordMCPCatalogAdd(ctx context.Context, tenantID, actorID string, key MCPCatalogStatusKey, at int64) error
	// MCPCatalogAdded returns which of keys actor (in tenant) added, each looked up by its own
	// registry, name and version, in keys' order, until want are found.
	MCPCatalogAdded(ctx context.Context, tenantID, actorID string, keys []MCPCatalogStatusKey, want int) (map[MCPCatalogStatusKey]bool, error)
}

const mcpCatalogStatusCols = `registry, name, version, status, status_message, status_at, snapshot, checked_at, attempt_at, failures, next_at`

func scanMCPCatalogStatus(sc interface{ Scan(...any) error }) (MCPCatalogStatus, error) {
	var r MCPCatalogStatus
	err := sc.Scan(&r.Registry, &r.Name, &r.Version, &r.Status, &r.StatusMessage, &r.StatusAt, &r.Snapshot,
		&r.CheckedAt, &r.AttemptAt, &r.Failures, &r.NextAt)
	return r, err
}

// mcpCatalogClaimLock is the lock the claims, their renewal, the checks' records and the prune
// share on Postgres. Claims take it exclusive: the budgets count rows across memberships, tenants
// and keys, which no row lock covers, and under read committed the counts read after it see
// every claim committed before it. The prune takes it exclusive, so it never deletes a row while
// a claim on it is not yet committed. Renewals and records take it shared: they go side by side,
// and none runs inside a claim or a prune, so a record never misses a claim made during its
// check. SQLite runs one writer at a time already.
func (s *SQL) mcpCatalogClaimLock(ctx context.Context, shared bool) (*sqlTx, error) {
	var opts *sql.TxOptions
	if s.dialect == "postgres" {
		opts = &sql.TxOptions{Isolation: sql.LevelReadCommitted}
	}
	tx, err := s.db.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	if s.dialect == "postgres" {
		fn := "pg_advisory_xact_lock"
		if shared {
			fn = "pg_advisory_xact_lock_shared"
		}
		if _, err := tx.ExecContext(ctx, `SELECT `+fn+`(hashtextextended(?, 0))`, "af:mcp-catalog-claim"); err != nil {
			tx.Rollback()
			return nil, err
		}
	}
	return tx, nil
}

// ensureMCPCatalogRow makes key's row, due at now, unless it exists; made says whether it did.
func ensureMCPCatalogRow(ctx context.Context, tx *sqlTx, k MCPCatalogStatusKey, now int64) (made bool, err error) {
	res, err := tx.ExecContext(ctx,
		`INSERT INTO mcp_catalog_status (registry, name, version, next_at) VALUES(?, ?, ?, ?)
		 ON CONFLICT(registry, name, version) DO NOTHING`, k.Registry, k.Name, k.Version, now)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

func (s *SQL) ClaimMCPCatalogStatus(ctx context.Context, membershipID, tenantID string, keys []MCPCatalogStatusKey, now, gen int64,
	b MCPCatalogClaimBudget) (map[MCPCatalogStatusKey]int64, int, error) {
	out := make(map[MCPCatalogStatusKey]int64, len(keys))
	if len(keys) == 0 {
		return out, 0, nil
	}
	tx, err := s.mcpCatalogClaimLock(ctx, false)
	if err != nil {
		return nil, 0, err
	}
	defer tx.Rollback()
	var issued, applied int64
	switch err := tx.QueryRowContext(ctx, `SELECT issued, applied FROM mcp_catalog_list WHERE membership_id=?`, membershipID).
		Scan(&issued, &applied); {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return nil, 0, err
	}
	seenGen := gen
	if gen == 0 {
		seenGen = issued
	} else if applied > gen {
		return out, 0, nil
	}
	var mine, tenant, rows int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM mcp_catalog_claim WHERE membership_id=?`, membershipID).Scan(&mine); err != nil {
		return nil, 0, err
	}
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM mcp_catalog_claim WHERE tenant_id=?`, tenantID).Scan(&tenant); err != nil {
		return nil, 0, err
	}
	// The rows a claim names: one only the tenants' pool holds takes no member's slot.
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM mcp_catalog_status st WHERE EXISTS (SELECT 1 FROM mcp_catalog_claim c
		WHERE c.registry=st.registry AND c.name=st.name AND c.version=st.version)`).Scan(&rows); err != nil {
		return nil, 0, err
	}
	made := 0
	for _, k := range keys {
		if _, done := out[k]; done {
			continue
		}
		var at int64
		err := tx.QueryRowContext(ctx,
			`UPDATE mcp_catalog_claim SET seen_at=CASE WHEN seen_at < ? THEN CAST(? AS BIGINT) ELSE seen_at END,
			   seen_gen=CASE WHEN seen_gen < ? THEN CAST(? AS BIGINT) ELSE seen_gen END
			 WHERE membership_id=? AND registry=? AND name=? AND version=? RETURNING claimed_at`,
			now, now, seenGen, seenGen, membershipID, k.Registry, k.Name, k.Version).Scan(&at)
		switch {
		case err == nil:
			// A claim always has its row; one a failure left without makes it again.
			if n, err := ensureMCPCatalogRow(ctx, tx, k, now); err != nil {
				return nil, 0, err
			} else if n {
				rows++
			}
			out[k] = at
			continue
		case !errors.Is(err, sql.ErrNoRows):
			return nil, 0, err
		}
		if mine >= b.PerMembership || tenant >= b.PerTenant || rows >= b.Rows {
			continue
		}
		var claimedBefore bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM mcp_catalog_claim WHERE registry=? AND name=? AND version=?)`,
			k.Registry, k.Name, k.Version).Scan(&claimedBefore); err != nil {
			return nil, 0, err
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO mcp_catalog_claim (membership_id, tenant_id, registry, name, version, claimed_at, seen_at, seen_gen)
			 VALUES(?, ?, ?, ?, ?, ?, ?, ?)`, membershipID, tenantID, k.Registry, k.Name, k.Version, now, now, seenGen); err != nil {
			return nil, 0, err
		}
		n, err := ensureMCPCatalogRow(ctx, tx, k, now)
		if err != nil {
			return nil, 0, err
		}
		if !claimedBefore {
			rows++
		}
		if !n {
			if _, err := tx.ExecContext(ctx,
				// Only a row with no failures is brought forward: claims must not undo the retry
				// waits every member shares.
				`UPDATE mcp_catalog_status SET next_at=? WHERE registry=? AND name=? AND version=? AND next_at > ? AND failures = 0`,
				now, k.Registry, k.Name, k.Version, now); err != nil {
				return nil, 0, err
			}
		}
		mine++
		tenant++
		made++
		out[k] = now
	}
	if s.afterMCPCatalogClaim != nil {
		s.afterMCPCatalogClaim()
	}
	return out, made, tx.Commit()
}

func (s *SQL) BeginMCPCatalogList(ctx context.Context, membershipID string, now int64) (int64, error) {
	var gen int64
	err := s.db.QueryRowContext(ctx, `INSERT INTO mcp_catalog_list (membership_id, issued, touched_at) VALUES(?, 1, ?)
		ON CONFLICT(membership_id) DO UPDATE SET issued=mcp_catalog_list.issued+1, touched_at=excluded.touched_at
		RETURNING issued`, membershipID, now).Scan(&gen)
	return gen, err
}

func (s *SQL) TouchMCPCatalogClaims(ctx context.Context, membershipID string, listed []MCPCatalogStatusKey, now, gen int64) (
	map[MCPCatalogStatusKey]MCPCatalogClaimed, int, error) {
	tx, err := s.mcpCatalogClaimLock(ctx, true)
	if err != nil {
		return nil, 0, err
	}
	defer tx.Rollback()
	// The membership's list row orders its lists: on Postgres its row lock makes them act one at
	// a time (the claims' lock is shared between them); SQLite runs one writer at a time already.
	lock := ""
	if s.dialect == "postgres" {
		lock = " FOR UPDATE"
	}
	var applied int64
	switch err := tx.QueryRowContext(ctx, `SELECT applied FROM mcp_catalog_list WHERE membership_id=?`+lock, membershipID).Scan(&applied); {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return nil, 0, err
	}
	stale := applied > gen
	type held struct {
		k       MCPCatalogStatusKey
		seenGen int64
		hasRow  bool
		c       MCPCatalogClaimed
	}
	q, err := tx.QueryContext(ctx, `SELECT c.registry, c.name, c.version, c.claimed_at, c.seen_gen,
		CASE WHEN s.registry IS NULL THEN 0 ELSE 1 END, COALESCE(s.status, ''), COALESCE(s.status_message, ''),
		COALESCE(s.status_at, 0), COALESCE(s.snapshot, ''), COALESCE(s.checked_at, 0), COALESCE(s.attempt_at, 0),
		COALESCE(s.failures, 0), COALESCE(s.next_at, 0)
		FROM mcp_catalog_claim c LEFT JOIN mcp_catalog_status s
		  ON s.registry=c.registry AND s.name=c.name AND s.version=c.version
		WHERE c.membership_id=?`, membershipID)
	if err != nil {
		return nil, 0, err
	}
	var all []held
	for q.Next() {
		var h held
		var hasRow int
		r := &h.c.Row
		if err := q.Scan(&h.k.Registry, &h.k.Name, &h.k.Version, &h.c.ClaimedAt, &h.seenGen, &hasRow, &r.Status, &r.StatusMessage,
			&r.StatusAt, &r.Snapshot, &r.CheckedAt, &r.AttemptAt, &r.Failures, &r.NextAt); err != nil {
			q.Close()
			return nil, 0, err
		}
		h.hasRow, r.MCPCatalogStatusKey = hasRow == 1, h.k
		all = append(all, h)
	}
	if err := q.Close(); err != nil {
		return nil, 0, err
	}
	if s.afterMCPCatalogTouchRead != nil {
		s.afterMCPCatalogTouchRead()
	}
	list := make(map[MCPCatalogStatusKey]bool, len(listed))
	for _, k := range listed {
		list[k] = true
	}
	out := make(map[MCPCatalogStatusKey]MCPCatalogClaimed)
	restored := 0
	for _, h := range all {
		k := h.k
		switch {
		case stale:
			if list[k] {
				out[k] = h.c
			}
			continue
		case !list[k]:
			// A claim seen by this generation or a newer one (an add that finished after this list
			// was asked for) is not this list's to release.
			if h.seenGen < gen {
				if _, err := tx.ExecContext(ctx, `DELETE FROM mcp_catalog_claim
					WHERE membership_id=? AND registry=? AND name=? AND version=? AND seen_gen < ?`,
					membershipID, k.Registry, k.Name, k.Version, gen); err != nil {
					return nil, 0, err
				}
			}
			continue
		}
		if _, err := tx.ExecContext(ctx, `UPDATE mcp_catalog_claim
			SET seen_at=CASE WHEN seen_at < ? THEN CAST(? AS BIGINT) ELSE seen_at END,
			  seen_gen=CASE WHEN seen_gen < ? THEN CAST(? AS BIGINT) ELSE seen_gen END
			WHERE membership_id=? AND registry=? AND name=? AND version=?`,
			now, now, gen, gen, membershipID, k.Registry, k.Name, k.Version); err != nil {
			return nil, 0, err
		}
		if !h.hasRow {
			made, err := ensureMCPCatalogRow(ctx, tx, k, now)
			if err != nil {
				return nil, 0, err
			}
			if made {
				restored++
			}
			h.c.Row = MCPCatalogStatus{MCPCatalogStatusKey: k, NextAt: now}
		}
		out[k] = h.c
	}
	if stale {
		return out, 0, tx.Commit()
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO mcp_catalog_list (membership_id, issued, applied, touched_at) VALUES(?, ?, ?, ?)
		ON CONFLICT(membership_id) DO UPDATE SET touched_at=excluded.touched_at,
		  applied=CASE WHEN mcp_catalog_list.applied < excluded.applied THEN excluded.applied ELSE mcp_catalog_list.applied END,
		  issued=CASE WHEN mcp_catalog_list.issued < excluded.issued THEN excluded.issued ELSE mcp_catalog_list.issued END`,
		membershipID, gen, gen, now); err != nil {
		return nil, 0, err
	}
	return out, restored, tx.Commit()
}

func (s *SQL) TenantMCPCatalogStatus(ctx context.Context, tenantID, registry string) (map[MCPCatalogStatusKey]MCPCatalogStatus, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+mcpCatalogStatusCols+` FROM mcp_catalog_status WHERE registry=? AND tenant_admitted<>0
		 AND EXISTS (SELECT 1 FROM mcp_server m WHERE m.tenant_id=? AND m.catalog_registry=mcp_catalog_status.registry
		   AND m.catalog_name=mcp_catalog_status.name AND m.catalog_version=mcp_catalog_status.version)`, registry, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[MCPCatalogStatusKey]MCPCatalogStatus{}
	for rows.Next() {
		r, err := scanMCPCatalogStatus(rows)
		if err != nil {
			return nil, err
		}
		out[r.MCPCatalogStatusKey] = r
	}
	return out, rows.Err()
}

func (s *SQL) DueMCPCatalogStatus(ctx context.Context, now int64, limit int) ([]MCPCatalogStatus, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+mcpCatalogStatusCols+` FROM mcp_catalog_status WHERE next_at <= ?
		 ORDER BY next_at, registry, name, version LIMIT ?`, now, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MCPCatalogStatus
	for rows.Next() {
		r, err := scanMCPCatalogStatus(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *SQL) RecordMCPCatalogCheck(ctx context.Context, key MCPCatalogStatusKey, c MCPCatalogCheck) error {
	var set []string
	var args []any
	if v := c.Version; v != nil {
		set = append(set, `status=?, status_message=?, status_at=?`)
		args = append(args, v.Status, v.Message, c.StartedAt)
	}
	if strings.TrimSpace(c.Snapshot) != "" {
		set = append(set, `snapshot=?, checked_at=?, failures=0, attempt_at=?,
			next_at=CASE WHEN EXISTS (SELECT 1 FROM mcp_catalog_claim k WHERE k.registry=mcp_catalog_status.registry
			  AND k.name=mcp_catalog_status.name AND k.version=mcp_catalog_status.version AND k.claimed_at > ?) THEN CAST(? AS BIGINT) ELSE CAST(? AS BIGINT) END`)
		args = append(args, c.Snapshot, c.StartedAt, c.At, c.StartedAt, c.At, c.NextAt)
	} else {
		set = append(set, `failures=failures+1, attempt_at=?, next_at=?`)
		args = append(args, c.At, c.NextAt)
	}
	args = append(args, key.Registry, key.Name, key.Version)
	tx, err := s.mcpCatalogClaimLock(ctx, true)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE mcp_catalog_status SET `+strings.Join(set, ", ")+
		` WHERE registry=? AND name=? AND version=?`, args...); err != nil {
		return err
	}
	if c.ResetGone {
		for _, table := range []string{"mcp_catalog_gone_notice", "mcp_catalog_gone_attempt"} {
			if _, err := tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE registry=? AND name=? AND version=?`,
				key.Registry, key.Name, key.Version); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

func (s *SQL) PruneMCPCatalogStatus(ctx context.Context, seenBefore int64) (int64, error) {
	tx, err := s.mcpCatalogClaimLock(ctx, false)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM mcp_catalog_claim WHERE seen_at < ?`, seenBefore); err != nil {
		return 0, err
	}
	// A membership's generations go only with its last claim: numbering them again from 1 under
	// a claim seen by a larger one would keep it from ever being released.
	if _, err := tx.ExecContext(ctx, `DELETE FROM mcp_catalog_list WHERE touched_at < ? AND NOT EXISTS
		(SELECT 1 FROM mcp_catalog_claim c WHERE c.membership_id=mcp_catalog_list.membership_id)`, seenBefore); err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, mcpCatalogUnadmitSQL); err != nil {
		return 0, err
	}
	// A delivery stays only while its tenant pins the version and its membership exists; it
	// outlives the status row, which a registry move can take away and bring back.
	if _, err := tx.ExecContext(ctx, `DELETE FROM mcp_catalog_gone_notice WHERE NOT EXISTS (SELECT 1 FROM mcp_server p
		WHERE p.tenant_id=mcp_catalog_gone_notice.tenant_id AND p.catalog_registry=mcp_catalog_gone_notice.registry
		AND p.catalog_name=mcp_catalog_gone_notice.name AND p.catalog_version=mcp_catalog_gone_notice.version)
		OR NOT EXISTS (SELECT 1 FROM membership m WHERE m.id=mcp_catalog_gone_notice.membership_id)`); err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM mcp_catalog_gone_attempt WHERE NOT EXISTS (SELECT 1 FROM mcp_server p
		WHERE p.tenant_id=mcp_catalog_gone_attempt.tenant_id AND p.catalog_registry=mcp_catalog_gone_attempt.registry
		AND p.catalog_name=mcp_catalog_gone_attempt.name AND p.catalog_version=mcp_catalog_gone_attempt.version)`); err != nil {
		return 0, err
	}
	res, err := tx.ExecContext(ctx, mcpCatalogPruneRowsSQL)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	return n, tx.Commit()
}

// The prune's statements on the rows. Each asks, per row, about claims or definitions by an index
// lookup (mcp_catalog_claim_key; mcp_server_catalog_key, migration 0195), which a test checks on
// SQLite's plan.
const (
	// mcpCatalogUnadmitSQL ends the tenants' admission of the rows no tenant definition names.
	mcpCatalogUnadmitSQL = `UPDATE mcp_catalog_status SET tenant_admitted=0 WHERE tenant_admitted=1 AND NOT EXISTS
		(SELECT 1 FROM mcp_server m WHERE m.catalog_registry=mcp_catalog_status.registry
		AND m.catalog_name=mcp_catalog_status.name AND m.catalog_version=mcp_catalog_status.version)`
	// mcpCatalogPruneRowsSQL deletes the rows no claim names and the tenants' pool does not hold.
	mcpCatalogPruneRowsSQL = `DELETE FROM mcp_catalog_status WHERE tenant_admitted=0 AND NOT EXISTS (SELECT 1 FROM mcp_catalog_claim c
		WHERE c.registry=mcp_catalog_status.registry AND c.name=mcp_catalog_status.name AND c.version=mcp_catalog_status.version)`
)

func (s *SQL) TrackTenantMCPCatalogVersions(ctx context.Context, registry string, now int64, maxRows int) (int, bool, error) {
	// Under the lock prune takes, so a row made here is not deleted by a prune that read the
	// definitions before this one's.
	tx, err := s.mcpCatalogClaimLock(ctx, false)
	if err != nil {
		return 0, false, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE mcp_catalog_status SET tenant_admitted=0 WHERE tenant_admitted=1 AND registry <> ?`,
		registry); err != nil {
		return 0, false, err
	}
	var held int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM mcp_catalog_status WHERE tenant_admitted=1`).Scan(&held); err != nil {
		return 0, false, err
	}
	room := max(maxRows-held, 0)
	// One more than the room, to tell a full pool from one that had just enough.
	rows, err := tx.QueryContext(ctx, `SELECT m.catalog_registry, m.catalog_name, m.catalog_version FROM mcp_server m
		WHERE m.catalog_registry = ? AND NOT EXISTS (SELECT 1 FROM mcp_catalog_status st
		  WHERE st.registry=m.catalog_registry AND st.name=m.catalog_name AND st.version=m.catalog_version AND st.tenant_admitted=1)
		GROUP BY m.catalog_registry, m.catalog_name, m.catalog_version
		ORDER BY MIN(m.created_at), m.catalog_name, m.catalog_version LIMIT ?`, registry, room+1)
	if err != nil {
		return 0, false, err
	}
	var keys []MCPCatalogStatusKey
	for rows.Next() {
		var k MCPCatalogStatusKey
		if err := rows.Scan(&k.Registry, &k.Name, &k.Version); err != nil {
			rows.Close()
			return 0, false, err
		}
		keys = append(keys, k)
	}
	if err := rows.Close(); err != nil {
		return 0, false, err
	}
	if err := rows.Err(); err != nil {
		return 0, false, err
	}
	full := len(keys) > room
	if full {
		keys = keys[:room]
	}
	made := 0
	for _, k := range keys {
		// A row a member's claim made keeps its schedule; only the mark is set.
		res, err := tx.ExecContext(ctx, `INSERT INTO mcp_catalog_status (registry, name, version, next_at, tenant_admitted)
			VALUES(?, ?, ?, ?, 1) ON CONFLICT(registry, name, version) DO UPDATE SET tenant_admitted=1`,
			k.Registry, k.Name, k.Version, now)
		if err != nil {
			return 0, false, err
		}
		if n, err := res.RowsAffected(); err != nil {
			return 0, false, err
		} else if n > 0 {
			made++
		}
	}
	return made, full, tx.Commit()
}

func (s *SQL) MCPCatalogVersionUses(ctx context.Context, key MCPCatalogStatusKey, tenantIDs []string, perTenant int) ([]MCPCatalogVersionUse, error) {
	if len(tenantIDs) == 0 {
		return nil, nil
	}
	args := []any{key.Registry, key.Name, key.Version}
	for _, id := range tenantIDs {
		args = append(args, id)
	}
	args = append(args, perTenant)
	rows, err := s.db.QueryContext(ctx, `SELECT tenant_id, slug, id, name, label, n FROM (
		SELECT m.tenant_id, t.slug, m.id, m.name, m.label,
			ROW_NUMBER() OVER (PARTITION BY m.tenant_id ORDER BY m.name, m.id) AS r, COUNT(*) OVER (PARTITION BY m.tenant_id) AS n
		FROM mcp_server m JOIN tenant t ON t.id = m.tenant_id
		WHERE m.catalog_registry=? AND m.catalog_name=? AND m.catalog_version=? AND t.status='active'
		  AND m.tenant_id IN (`+strings.TrimSuffix(strings.Repeat("?,", len(tenantIDs)), ",")+`)) u
		WHERE r <= ? ORDER BY slug, name, id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MCPCatalogVersionUse
	for rows.Next() {
		var u MCPCatalogVersionUse
		if err := rows.Scan(&u.TenantID, &u.TenantSlug, &u.ServerID, &u.Name, &u.Label, &u.Count); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

func (s *SQL) TellMCPCatalogVersionGone(ctx context.Context, key MCPCatalogStatusKey, tenantID string, at int64,
	note func(membershipID string) Notification) (int, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	// Who is eligible must hold until the notices commit: a demotion, an offboarding, a disabled
	// tenant or the pin's removal is then either before the telling, and nobody is told, or after.
	var ids []string
	if s.dialect == "postgres" {
		ids, err = lockGoneRecipients(ctx, tx, key, tenantID, at)
	} else {
		// The INSERT is the transaction's first statement: it reads under the write lock, which
		// every such change also needs.
		ids, err = queryIDs(ctx, tx, `INSERT INTO mcp_catalog_gone_notice (registry, name, version, tenant_id, membership_id, told_at)
		SELECT ?, ?, ?, m.tenant_id, m.id, ? FROM membership m JOIN tenant t ON t.id = m.tenant_id
		WHERE m.tenant_id=? AND m.role='tenant_admin' AND m.status='active' AND t.status='active'
		  AND EXISTS (SELECT 1 FROM mcp_server p WHERE p.tenant_id=m.tenant_id AND p.catalog_registry=? AND p.catalog_name=? AND p.catalog_version=?)
		ON CONFLICT (registry, name, version, tenant_id, membership_id) DO NOTHING
		RETURNING membership_id`, key.Registry, key.Name, key.Version, at, tenantID, key.Registry, key.Name, key.Version)
	}
	if err != nil {
		return 0, err
	}
	var told []Notification
	for _, id := range ids {
		n := note(id)
		n.MembershipID = id
		inserted, err := insertNotification(ctx, tx, n)
		if err != nil {
			return 0, err
		}
		if inserted {
			told = append(told, n)
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	if s.onNotification != nil {
		for _, n := range told {
			s.onNotification(n)
		}
	}
	return len(ids), nil
}

// lockGoneRecipients records TellMCPCatalogVersionGone's deliveries on Postgres, where a statement
// reads a snapshot and locks nothing it only reads. The tenant, the exact pins and the admins'
// memberships are locked FOR SHARE, in that order: an UPDATE or DELETE of any of them waits for
// this commit, and one that committed while a lock waited is read back (READ COMMITTED re-checks
// a locked row's conditions). Only the memberships that lock returned are recorded: a later
// statement's snapshot could see an admin made meanwhile, whose row this does not hold.
func lockGoneRecipients(ctx context.Context, tx *sqlTx, key MCPCatalogStatusKey, tenantID string, at int64) ([]string, error) {
	tenant, err := queryIDs(ctx, tx, `SELECT id FROM tenant WHERE id=? AND status='active' FOR SHARE`, tenantID)
	if err != nil || len(tenant) == 0 {
		return nil, err
	}
	pins, err := queryIDs(ctx, tx, `SELECT id FROM mcp_server WHERE tenant_id=? AND catalog_registry=? AND catalog_name=?
		AND catalog_version=? ORDER BY id FOR SHARE`, tenantID, key.Registry, key.Name, key.Version)
	if err != nil || len(pins) == 0 {
		return nil, err
	}
	admins, err := queryIDs(ctx, tx, `SELECT id FROM membership WHERE tenant_id=? AND role='tenant_admin' AND status='active'
		ORDER BY id FOR SHARE`, tenantID)
	if err != nil {
		return nil, err
	}
	var told []string
	for _, id := range admins {
		got, err := queryIDs(ctx, tx, `INSERT INTO mcp_catalog_gone_notice (registry, name, version, tenant_id, membership_id, told_at)
			VALUES (?, ?, ?, ?, ?, ?) ON CONFLICT (registry, name, version, tenant_id, membership_id) DO NOTHING
			RETURNING membership_id`, key.Registry, key.Name, key.Version, tenantID, id, at)
		if err != nil {
			return nil, err
		}
		told = append(told, got...)
	}
	return told, nil
}

func (s *SQL) MarkMCPCatalogGoneAttempt(ctx context.Context, key MCPCatalogStatusKey, tenantID string, at int64) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO mcp_catalog_gone_attempt (registry, name, version, tenant_id, attempt_at)
		VALUES (?, ?, ?, ?, ?) ON CONFLICT (registry, name, version, tenant_id) DO UPDATE SET attempt_at=excluded.attempt_at`,
		key.Registry, key.Name, key.Version, tenantID, at)
	return err
}

func (s *SQL) MCPCatalogVersionUntoldTenants(ctx context.Context, key MCPCatalogStatusKey, limit int) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT t.id FROM tenant t
		LEFT JOIN mcp_catalog_gone_attempt a ON a.registry=? AND a.name=? AND a.version=? AND a.tenant_id=t.id
		WHERE t.status='active'
		AND EXISTS (SELECT 1 FROM mcp_server p WHERE p.tenant_id=t.id AND p.catalog_registry=? AND p.catalog_name=? AND p.catalog_version=?)
		AND EXISTS (SELECT 1 FROM membership m WHERE m.tenant_id=t.id AND m.role='tenant_admin' AND m.status='active'
			AND NOT EXISTS (SELECT 1 FROM mcp_catalog_gone_notice g WHERE g.registry=? AND g.name=? AND g.version=?
				AND g.tenant_id=t.id AND g.membership_id=m.id))
		ORDER BY COALESCE(a.attempt_at, 0), t.slug, t.id LIMIT ?`, key.Registry, key.Name, key.Version,
		key.Registry, key.Name, key.Version, key.Registry, key.Name, key.Version, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (s *SQL) RecordMCPCatalogAdd(ctx context.Context, tenantID, actorID string, key MCPCatalogStatusKey, at int64) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO mcp_catalog_added (tenant_id, actor_id, registry, name, version, added_at)
		VALUES(?, ?, ?, ?, ?, ?) ON CONFLICT(tenant_id, actor_id, registry, name, version) DO UPDATE SET added_at=excluded.added_at`,
		tenantID, actorID, key.Registry, key.Name, key.Version, at)
	return err
}

// mcpCatalogAddedChunk is how many keys one lookup names: three parameters each.
const mcpCatalogAddedChunk = 100

func (s *SQL) MCPCatalogAdded(ctx context.Context, tenantID, actorID string, keys []MCPCatalogStatusKey, want int) (map[MCPCatalogStatusKey]bool, error) {
	out := map[MCPCatalogStatusKey]bool{}
	for len(keys) > 0 && len(out) < want {
		n := min(len(keys), mcpCatalogAddedChunk)
		chunk := keys[:n]
		keys = keys[n:]
		args := []any{tenantID, actorID}
		vals := make([]string, len(chunk))
		for i, k := range chunk {
			vals[i] = "(?, ?, ?)"
			args = append(args, k.Registry, k.Name, k.Version)
		}
		// Each key is a lookup on the primary key: the member's other adds, however many, are
		// never read.
		rows, err := s.db.QueryContext(ctx, `SELECT registry, name, version FROM mcp_catalog_added
			WHERE tenant_id=? AND actor_id=? AND (registry, name, version) IN (VALUES `+strings.Join(vals, ", ")+`)`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var k MCPCatalogStatusKey
			if err := rows.Scan(&k.Registry, &k.Name, &k.Version); err != nil {
				rows.Close()
				return nil, err
			}
			out[k] = true
		}
		err = rows.Err()
		if cerr := rows.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}
