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
		args := make([]any, 0, 8*len(batch))
		for _, c := range batch {
			args = append(args, membershipID, tenantID, c.Day, c.ServerID, c.Sent, c.Assumed, c.Limited, b2i(c.Partial))
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO mcp_call_count(membership_id, tenant_id, day, server_id, sent, assumed, limited, partial) VALUES `+valuesRows(len(batch), 8)+`
			 ON CONFLICT(membership_id, day, server_id) DO UPDATE SET `+higher("mcp_call_count", "sent")+`, `+higher("mcp_call_count", "assumed")+`, `+
				higher("mcp_call_count", "limited")+`, `+higher("mcp_call_count", "partial"), args...); err != nil {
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
		        c.server_id, c.sent, c.assumed, c.limited, c.partial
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
		var sent, assumed, limited, cpartial sql.NullInt64
		if err := rows.Scan(&d.MembershipID, &d.TenantID, &d.Day, &closed, &partial, &d.CollectedAt, &d.UserKey, &d.Email,
			&server, &sent, &assumed, &limited, &cpartial); err != nil {
			return nil, nil, err
		}
		d.Closed, d.Partial = closed != 0, partial != 0
		if n := len(days); n == 0 || days[n-1].MembershipID != d.MembershipID || days[n-1].Day != d.Day {
			days = append(days, d)
		}
		if server.Valid {
			counts = append(counts, MCPCallCount{MembershipID: d.MembershipID, TenantID: d.TenantID, Day: d.Day, ServerID: server.String,
				Sent: sent.Int64, Assumed: assumed.Int64, Limited: limited.Int64, Partial: cpartial.Int64 != 0})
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
