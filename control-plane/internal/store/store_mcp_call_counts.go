package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// MCPCallDay is one date a member's Agent reported MCP tool-call totals for (ADR 0149
// decision 4). Day is the Agent's metering date, in the deployment's metering time zone.
// Closed and Partial only ever move from false to true; Partial covers every tenant definition
// of the member on that date, those without a count row included.
type MCPCallDay struct {
	MembershipID, TenantID, Day string
	Closed, Partial             bool
	CollectedAt                 string
	// Exact, on a fold only, are the write-ahead definitions of a date stored complete: every
	// other count row of the date, earlier ones included, is made partial with it.
	Exact []string
}

// MCPCallDayLabelled adds the member's identity, which a tenant read joins in.
type MCPCallDayLabelled struct {
	MCPCallDay
	UserKey, Email string
}

// MCPCallCount is one tenant definition's totals on one MCPCallDay. Sent includes Assumed.
type MCPCallCount struct {
	MembershipID, TenantID, Day, ServerID string
	Sent, Assumed, Limited                int64
	Partial                               bool
	// Coverage marks a row no report named, only the CP's coverage of a date partial except for
	// some definitions. A report naming it later makes it reported for good.
	Coverage bool
}

// MCPCallStore keeps the tenant definitions' MCP tool-call totals the CP collects from each
// member's Agent. Nothing else about MCP calls is stored here: no user-registered definition,
// tool name, session or outcome (ADR 0149 decision 4).
type MCPCallStore interface {
	// MCPCallCursor is where the next pull of the membership's Agent starts: since and the Agent
	// run that gave it ("" "" = never pulled).
	MCPCallCursor(ctx context.Context, membershipID string) (since, run string, err error)
	// FoldMCPCalls merges one pull into the stored totals (each day, and each day x server, at
	// most once) and moves the cursor from (fromSince,
	// fromRun), what the pull started from, to (since, run), in one transaction. With from equal
	// to the new cursor it only merges the totals. Counts and the
	// collection time keep the higher of the stored and the received value, and closed and
	// partial stay true once set, so a repeated or out-of-order pull changes nothing. A cursor
	// another pull moved meanwhile is left where it is; the totals are merged all the same.
	FoldMCPCalls(ctx context.Context, membershipID, tenantID string, days []MCPCallDay, counts []MCPCallCount, fromSince, fromRun, since, run string) error
	// ListMCPCalls reads the tenant's days and counts from fromDay to toDay, both inclusive, in
	// one statement, so a day and its counts come from the same moment. membershipID "" reads
	// every member of the tenant; otherwise only that membership.
	ListMCPCalls(ctx context.Context, tenantID, membershipID, fromDay, toDay string) ([]MCPCallDayLabelled, []MCPCallCount, error)
	// PruneMCPCalls drops the days and counts before beforeDay.
	PruneMCPCalls(ctx context.Context, beforeDay string) error
	// RecordMCPAdoption keeps, per tenant definition, the highest revision the membership's
	// Agent reported adopting within its run (ADR 0149 decision 5). A report of another run
	// replaces what an earlier run stored, and drops every definition it does not name: the
	// Agent now running has adopted only what it reports, none when it reports nothing.
	RecordMCPAdoption(ctx context.Context, membershipID, tenantID, run string, adopted []MCPAdoption) error
	// ListMCPAdoption reads the tenant's adopted revisions, of one membership when membershipID
	// is not "".
	ListMCPAdoption(ctx context.Context, tenantID, membershipID string) ([]MCPAdoption, error)
}

// MCPAdoption is the revision of a tenant definition one member's Agent adopted. ReportedAt is
// when the CP last stored a different revision.
type MCPAdoption struct {
	MembershipID, ServerID string
	Revision               int64
	ReportedAt             string
}

func (s *SQL) MCPCallCursor(ctx context.Context, membershipID string) (string, string, error) {
	var since, run string
	err := s.db.QueryRowContext(ctx, `SELECT since, agent_run FROM mcp_call_cursor WHERE membership_id=?`, membershipID).Scan(&since, &run)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", nil
	}
	return since, run, err
}

// higher is the SQL for the larger of the stored and the incoming column: CASE rather than
// MAX / GREATEST, which differ between the two dialects.
func higher(table, col string) string {
	return col + ` = CASE WHEN excluded.` + col + ` > ` + table + `.` + col + ` THEN excluded.` + col + ` ELSE ` + table + `.` + col + ` END`
}

// mcpCallFoldBatch is how many rows one INSERT carries: 8 columns x 100 rows stays under SQLite's
// oldest limit of 999 parameters. A batch must not name one key twice (Postgres refuses to
// update a row twice in one statement); the caller passes each day and day x server once.
const mcpCallFoldBatch = 100

// valuesRows is "(?,?),(?,?)" for rows rows of cols placeholders.
func valuesRows(rows, cols int) string {
	row := "(" + strings.TrimSuffix(strings.Repeat("?,", cols), ",") + ")"
	return strings.TrimSuffix(strings.Repeat(row+",", rows), ",")
}

func (s *SQL) FoldMCPCalls(ctx context.Context, membershipID, tenantID string, days []MCPCallDay, counts []MCPCallCount, fromSince, fromRun, since, run string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := NowTS()
	// Many rows per statement: a first pull can carry 90 days of every definition, and one round
	// trip per row would outlast the pull's budget on Postgres.
	for i := 0; i < len(days); i += mcpCallFoldBatch {
		batch := days[i:min(i+mcpCallFoldBatch, len(days))]
		args := make([]any, 0, 6*len(batch))
		for _, d := range batch {
			args = append(args, membershipID, tenantID, d.Day, b2i(d.Closed), b2i(d.Partial), now)
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO mcp_call_day(membership_id, tenant_id, day, closed, partial, collected_at) VALUES `+valuesRows(len(batch), 6)+`
			 ON CONFLICT(membership_id, day) DO UPDATE SET `+higher("mcp_call_day", "closed")+`, `+higher("mcp_call_day", "partial")+`, `+
				higher("mcp_call_day", "collected_at"), args...); err != nil {
			return err
		}
	}
	for i := 0; i < len(counts); i += mcpCallFoldBatch {
		batch := counts[i:min(i+mcpCallFoldBatch, len(counts))]
		args := make([]any, 0, 9*len(batch))
		for _, c := range batch {
			args = append(args, membershipID, tenantID, c.Day, c.ServerID, c.Sent, c.Assumed, c.Limited, b2i(c.Partial), b2i(!c.Coverage))
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO mcp_call_count(membership_id, tenant_id, day, server_id, sent, assumed, limited, partial, reported) VALUES `+valuesRows(len(batch), 9)+`
			 ON CONFLICT(membership_id, day, server_id) DO UPDATE SET `+higher("mcp_call_count", "sent")+`, `+higher("mcp_call_count", "assumed")+`, `+
				higher("mcp_call_count", "limited")+`, `+higher("mcp_call_count", "partial")+`, `+higher("mcp_call_count", "reported"), args...); err != nil {
			return err
		}
	}
	for _, d := range days {
		if len(d.Exact) == 0 {
			continue
		}
		args := []any{membershipID, d.Day}
		for _, id := range d.Exact {
			args = append(args, id)
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE mcp_call_count SET partial=1 WHERE membership_id=? AND day=? AND partial=0
			 AND server_id NOT IN (`+strings.TrimSuffix(strings.Repeat("?,", len(d.Exact)), ",")+`)`, args...); err != nil {
			return err
		}
	}
	// The cursor only moves from where this pull read it: a slower pull that read it earlier
	// cannot put it back. A fold that leaves it where it was writes nothing, so a first pull that
	// stores its totals before moving the cursor still finds no row to move from.
	switch {
	case fromSince == since && fromRun == run:
	case fromSince == "" && fromRun == "":
		_, err = tx.ExecContext(ctx,
			`INSERT INTO mcp_call_cursor(membership_id, since, agent_run) VALUES(?,?,?) ON CONFLICT(membership_id) DO NOTHING`,
			membershipID, since, run)
	default:
		_, err = tx.ExecContext(ctx,
			`UPDATE mcp_call_cursor SET since=?, agent_run=? WHERE membership_id=? AND since=? AND agent_run=?`,
			since, run, membershipID, fromSince, fromRun)
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}

func (s *SQL) ListMCPCalls(ctx context.Context, tenantID, membershipID, fromDay, toDay string) ([]MCPCallDayLabelled, []MCPCallCount, error) {
	// The membership filter is spliced as SQL rather than "?=''": Postgres cannot infer a type for a
	// parameter compared with a literal.
	where, args := `d.tenant_id=? AND d.day BETWEEN ? AND ?`, []any{tenantID, fromDay, toDay}
	if membershipID != "" {
		where, args = where+` AND d.membership_id=?`, append(args, membershipID)
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT d.membership_id, d.tenant_id, d.day, d.closed, d.partial, d.collected_at, COALESCE(i.user_key,''), COALESCE(i.email,''),
		        c.server_id, c.sent, c.assumed, c.limited, c.partial, c.reported
		 FROM mcp_call_day d
		 LEFT JOIN mcp_call_count c ON c.membership_id = d.membership_id AND c.day = d.day
		 LEFT JOIN membership m ON m.id = d.membership_id
		 LEFT JOIN identity i ON i.id = m.identity_id
		 WHERE `+where+`
		 ORDER BY i.user_key, d.membership_id, d.day, c.server_id`, args...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var days []MCPCallDayLabelled
	var counts []MCPCallCount
	for rows.Next() {
		var d MCPCallDayLabelled
		var closed, partial int
		var server sql.NullString
		var sent, assumed, limited, cpartial, reported sql.NullInt64
		if err := rows.Scan(&d.MembershipID, &d.TenantID, &d.Day, &closed, &partial, &d.CollectedAt, &d.UserKey, &d.Email,
			&server, &sent, &assumed, &limited, &cpartial, &reported); err != nil {
			return nil, nil, err
		}
		d.Closed, d.Partial = closed != 0, partial != 0
		if n := len(days); n == 0 || days[n-1].MembershipID != d.MembershipID || days[n-1].Day != d.Day {
			days = append(days, d)
		}
		if server.Valid {
			counts = append(counts, MCPCallCount{MembershipID: d.MembershipID, TenantID: d.TenantID, Day: d.Day, ServerID: server.String,
				Sent: sent.Int64, Assumed: assumed.Int64, Limited: limited.Int64, Partial: cpartial.Int64 != 0, Coverage: reported.Int64 == 0})
		}
	}
	return days, counts, rows.Err()
}

// PruneMCPCalls deletes the dates before beforeDay, and with them their counts (the foreign key
// cascades): one statement, so no fold can commit between two deletes, and it locks a date before
// its counts as a fold does.
func (s *SQL) PruneMCPCalls(ctx context.Context, beforeDay string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM mcp_call_day WHERE day < ?`, beforeDay)
	return err
}

func (s *SQL) RecordMCPAdoption(ctx context.Context, membershipID, tenantID, run string, adopted []MCPAdoption) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := NowTS()
	// Many rows per statement, as in the fold: one round trip per definition would outlast a
	// pull's budget on Postgres. Only a definition of the tenant that exists, at a revision it
	// has reached: a revision ahead of the CP's (a stale or forged cache) would hide every later
	// correct report, since the highest wins within a run. The time moves only with the revision:
	// it says when the Agent was last seen at a different revision, not when it last reported. A row
	// of another run is replaced by this report whatever its revision, and keeps its time when
	// the revision is the same.
	const row = "(?,?,?,CAST(? AS BIGINT),?,?)"
	for i := 0; i < len(adopted); i += mcpCallFoldBatch {
		batch := adopted[i:min(i+mcpCallFoldBatch, len(adopted))]
		args := make([]any, 0, 6*len(batch))
		for _, a := range batch {
			args = append(args, membershipID, tenantID, a.ServerID, a.Revision, now, run)
		}
		// VALUES names its columns column1.. on both dialects. The WHERE keeps SQLite from reading
		// the upsert's ON as the join's.
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO mcp_call_adoption(membership_id, tenant_id, server_id, revision, reported_at, run)
			 SELECT v.column1, v.column2, v.column3, v.column4, v.column5, v.column6
			 FROM (VALUES `+strings.TrimSuffix(strings.Repeat(row+",", len(batch)), ",")+`) AS v
			 JOIN mcp_server s ON s.id = v.column3 AND s.tenant_id = v.column2 AND s.revision >= v.column4
			 WHERE 1=1
			 ON CONFLICT(membership_id, server_id) DO UPDATE SET
			   reported_at = CASE WHEN excluded.revision > mcp_call_adoption.revision
			                        OR (excluded.run <> mcp_call_adoption.run AND excluded.revision <> mcp_call_adoption.revision)
			                      THEN excluded.reported_at ELSE mcp_call_adoption.reported_at END,
			   revision = CASE WHEN excluded.run <> mcp_call_adoption.run OR excluded.revision > mcp_call_adoption.revision
			                     THEN excluded.revision ELSE mcp_call_adoption.revision END,
			   run = excluded.run`, args...); err != nil {
			return err
		}
	}
	// What an earlier run adopted and this one did not report is not adopted: the rows the upserts
	// above did not take over. Done even for an empty report, which is how a rollback to an Agent
	// that reports counts but no revision stops reading as the current limit adopted.
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM mcp_call_adoption WHERE membership_id = ? AND tenant_id = ? AND run <> ?`,
		membershipID, tenantID, run); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *SQL) ListMCPAdoption(ctx context.Context, tenantID, membershipID string) ([]MCPAdoption, error) {
	q := `SELECT membership_id, server_id, revision, reported_at FROM mcp_call_adoption WHERE tenant_id=?`
	args := []any{tenantID}
	if membershipID != "" {
		q += ` AND membership_id=?`
		args = append(args, membershipID)
	}
	rows, err := s.db.QueryContext(ctx, q+` ORDER BY membership_id, server_id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MCPAdoption
	for rows.Next() {
		var a MCPAdoption
		if err := rows.Scan(&a.MembershipID, &a.ServerID, &a.Revision, &a.ReportedAt); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}
