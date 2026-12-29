package mcpsrv

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strconv"
	"unicode/utf8"
)

func listArchivedSessions(ctx context.Context, a API, res *Resolved, args map[string]any) (string, error) {
	limit := 20
	q := url.Values{}
	if raw, ok := args["limit"]; ok {
		n, ok := raw.(float64)
		if !ok || n < 1 || n > 50 || n != float64(int(n)) {
			return "", errors.New("limit must be an integer from 1 to 50")
		}
		limit = int(n)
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
	q.Set("limit", strconv.Itoa(limit))
	text, whole, err := a.cp.AgentTextWhole(ctx, res.RT, "GET", "/sessions/archived?"+q.Encode(), nil)
	if err != nil {
		return "", err
	}
	if !whole {
		return "", errors.New("incomplete archive response: retry with a smaller limit or update the Workspace Agent")
	}
	var page struct {
		Sessions   []json.RawMessage `json:"sessions"`
		Limit      int               `json:"limit,omitempty"`
		NextCursor string            `json:"nextCursor,omitempty"`
		Hint       string            `json:"hint,omitempty"`
	}
	if json.Unmarshal([]byte(text), &page) != nil || page.Sessions == nil {
		return "", errors.New("invalid archive response from the Workspace Agent")
	}
	// Older Agents return the entire shelf regardless of the query string.
	// Only a complete, unfiltered list within the bound is safe to pass through.
	if page.Limit == 0 && (q.Has("query") || q.Has("cursor") || len(page.Sessions) > limit || page.NextCursor != "") {
		return "", errors.New("update the Workspace Agent to search or paginate archived sessions")
	}
	if (page.Limit != 0 && page.Limit != limit) || len(page.Sessions) > limit {
		return "", errors.New("unexpected archive page size from the Workspace Agent")
	}
	if page.NextCursor == "" {
		return text, nil
	}
	page.Hint = "More sessions are available. Call list_archived_sessions again with nextCursor as cursor. Refresh the tool list if cursor is unavailable."
	out, err := json.Marshal(page)
	return string(out), err
}
