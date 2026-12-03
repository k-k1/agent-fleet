package store

import (
	"context"
	"database/sql"
	"errors"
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
	// FoldMCPCalls merges one pull into the stored totals and sets the cursor, in one
	// transaction. Counts keep the higher of the stored and the received value, and closed and
	// partial stay true once set, so a repeated or out-of-order pull changes nothing.
	FoldMCPCalls(ctx context.Context, membershipID, tenantID string, days []MCPCallDay, counts []MCPCallCount, since, run string) error
	// ListMCPCalls reads the tenant's days and counts from fromDay to toDay, both inclusive.
	ListMCPCalls(ctx context.Context, tenantID, fromDay, toDay string) ([]MCPCallDayLabelled, []MCPCallCount, error)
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

func (s *SQL) FoldMCPCalls(ctx context.Context, membershipID, tenantID string, days []MCPCallDay, counts []MCPCallCount, since, run string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := NowTS()
	for _, d := range days {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO mcp_call_day(membership_id, tenant_id, day, closed, partial, collected_at) VALUES(?,?,?,?,?,?)
			 ON CONFLICT(membership_id, day) DO UPDATE SET `+higher("mcp_call_day", "closed")+`, `+higher("mcp_call_day", "partial")+`,
			 collected_at = excluded.collected_at`,
			membershipID, tenantID, d.Day, b2i(d.Closed), b2i(d.Partial), now); err != nil {
			return err
		}
	}
	for _, c := range counts {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO mcp_call_count(membership_id, tenant_id, day, server_id, sent, assumed, limited, partial) VALUES(?,?,?,?,?,?,?,?)
			 ON CONFLICT(membership_id, day, server_id) DO UPDATE SET `+higher("mcp_call_count", "sent")+`, `+higher("mcp_call_count", "assumed")+`, `+
				higher("mcp_call_count", "limited")+`, `+higher("mcp_call_count", "partial"),
			membershipID, tenantID, c.Day, c.ServerID, c.Sent, c.Assumed, c.Limited, b2i(c.Partial)); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO mcp_call_cursor(membership_id, since, agent_run) VALUES(?,?,?)
		 ON CONFLICT(membership_id) DO UPDATE SET since = excluded.since, agent_run = excluded.agent_run`,
		membershipID, since, run); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *SQL) ListMCPCalls(ctx context.Context, tenantID, fromDay, toDay string) ([]MCPCallDayLabelled, []MCPCallCount, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT d.membership_id, d.tenant_id, d.day, d.closed, d.partial, d.collected_at, COALESCE(i.user_key,''), COALESCE(i.email,'')
		 FROM mcp_call_day d
		 LEFT JOIN membership m ON m.id = d.membership_id
		 LEFT JOIN identity i ON i.id = m.identity_id
		 WHERE d.tenant_id=? AND d.day BETWEEN ? AND ?
		 ORDER BY i.user_key, d.membership_id, d.day`, tenantID, fromDay, toDay)
	if err != nil {
		return nil, nil, err
	}
	var days []MCPCallDayLabelled
	for rows.Next() {
		var d MCPCallDayLabelled
		var closed, partial int
		if err := rows.Scan(&d.MembershipID, &d.TenantID, &d.Day, &closed, &partial, &d.CollectedAt, &d.UserKey, &d.Email); err != nil {
			rows.Close()
			return nil, nil, err
		}
		d.Closed, d.Partial = closed != 0, partial != 0
		days = append(days, d)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	rows, err = s.db.QueryContext(ctx,
		`SELECT membership_id, tenant_id, day, server_id, sent, assumed, limited, partial
		 FROM mcp_call_count WHERE tenant_id=? AND day BETWEEN ? AND ?
		 ORDER BY membership_id, day, server_id`, tenantID, fromDay, toDay)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var counts []MCPCallCount
	for rows.Next() {
		var c MCPCallCount
		var partial int
		if err := rows.Scan(&c.MembershipID, &c.TenantID, &c.Day, &c.ServerID, &c.Sent, &c.Assumed, &c.Limited, &partial); err != nil {
			return nil, nil, err
		}
		c.Partial = partial != 0
		counts = append(counts, c)
	}
	return days, counts, rows.Err()
}

func (s *SQL) PruneMCPCalls(ctx context.Context, beforeDay string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM mcp_call_count WHERE day < ?`, beforeDay); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM mcp_call_day WHERE day < ?`, beforeDay)
	return err
}
