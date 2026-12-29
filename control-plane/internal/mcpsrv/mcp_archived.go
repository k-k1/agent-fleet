package mcpsrv

import (
	"context"
	"errors"
	"net/url"
	"strconv"
	"unicode/utf8"
)

func listArchivedSessions(ctx context.Context, a API, res *Resolved, args map[string]any) (string, error) {
	// Always request a bounded page before AgentText applies its response byte cap.
	q := url.Values{"limit": {"20"}}
	if raw, ok := args["limit"]; ok {
		n, ok := raw.(float64)
		if !ok || n < 1 || n > 50 || n != float64(int(n)) {
			return "", errors.New("limit must be an integer from 1 to 50")
		}
		q.Set("limit", strconv.Itoa(int(n)))
	}
	if raw, ok := args["query"]; ok {
		query, ok := raw.(string)
		if !ok || utf8.RuneCountInString(query) > 256 {
			return "", errors.New("query must be a string of at most 256 characters")
		}
		q.Set("query", query)
	}
	if raw, ok := args["cursor"]; ok {
		cursor, ok := raw.(string)
		if !ok || cursor == "" || len(cursor) > 4096 {
			return "", errors.New("pass nextCursor from the previous page or omit cursor")
		}
		q.Set("cursor", cursor)
	}
	return a.cp.AgentText(ctx, res.RT, "GET", "/sessions/archived?"+q.Encode(), nil)
}
