package sessionx

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// The boundary survives restoring the last session of a page between calls.
type archiveCursor struct {
	CreatedAt string `json:"createdAt"`
	Name      string `json:"name"`
	Query     string `json:"query,omitempty"`
}

func matchesArchive(m session.Meta, query string) bool {
	if query == "" {
		return true
	}
	for _, field := range []string{m.Name, session.Display(m), m.Repo, m.Branch} {
		if strings.Contains(strings.ToLower(field), query) {
			return true
		}
	}
	return false
}

func archivePageArgs(q url.Values) (archiveCursor, int, error) {
	var after archiveCursor
	limit := 0
	if q.Has("limit") {
		n, err := strconv.Atoi(q.Get("limit"))
		if err != nil || n < 1 || n > 50 {
			return after, 0, errors.New("limit must be an integer from 1 to 50")
		}
		limit = n
	}
	query := strings.ToLower(strings.TrimSpace(q.Get("query")))
	if q.Has("cursor") {
		raw, err := base64.RawURLEncoding.DecodeString(q.Get("cursor"))
		if err != nil || json.Unmarshal(raw, &after) != nil || !session.ValidName(after.Name) {
			return after, 0, errors.New("invalid cursor, omit it to start a new search")
		}
		if q.Has("query") && query != after.Query {
			return after, 0, errors.New("omit cursor when changing the query")
		}
		if limit == 0 {
			limit = 20
		}
	} else {
		after.Query = query
	}
	if utf8.RuneCountInString(after.Query) > 256 {
		return after, 0, errors.New("query exceeds 256 characters")
	}
	return after, limit, nil
}

func archivedRows(after archiveCursor, limit int) ([]session.Session, string) {
	metas := session.ListMetas()
	var matches []*session.Meta
	for i := range metas {
		m := &metas[i]
		if !m.Archived || (after.Name != "" && !sessionBefore(after.CreatedAt, after.Name, m.CreatedAt, m.Name)) {
			continue
		}
		if matchesArchive(*m, after.Query) {
			matches = append(matches, m)
		}
	}
	sort.Slice(matches, func(i, j int) bool {
		a, b := matches[i], matches[j]
		return sessionBefore(a.CreatedAt, a.Name, b.CreatedAt, b.Name)
	})

	var next string
	if limit > 0 && len(matches) > limit {
		matches = matches[:limit]
		last := matches[limit-1]
		raw, _ := json.Marshal(archiveCursor{CreatedAt: last.CreatedAt, Name: last.Name, Query: after.Query})
		next = base64.RawURLEncoding.EncodeToString(raw)
	}
	// Only check resumability for rows on this page.
	sessions := make([]session.Session, len(matches))
	byName := make(map[string]session.Meta, len(metas))
	for _, m := range metas {
		byName[m.Name] = m
	}
	for i, m := range matches {
		sessions[i] = wireArchivedRow(*m)
		sessions[i].UnderProject = len(projectsOverIn(*m, byName)) > 0
	}
	return sessions, next
}
