package mcpcatalogsrv

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/mcpcatalog"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// The featured list (ADR 0150 decision 4) between mcpcatalog's form and the store's rows. A
// list read back is the list written: same remotes, same order, same Digest, which the
// approval of a change set names.

// featuredForStore is what applying l writes: its head, by appliedBy (store.MCPFeaturedAuto or
// an identity) at now, and its rows. They are read back here with featuredFromStore before
// anything is written, so a list that would not come back with the digest an admin approved (a
// time not in UTC or not whole milliseconds, a nil remote list, a time storage cannot keep) is
// refused instead of leaving the tenant a list it cannot read. Use it, not featuredHead and
// featuredRows on their own.
func featuredForStore(l mcpcatalog.FeaturedList, appliedBy string, now time.Time) (store.MCPFeaturedHead, []store.MCPFeaturedRemoteRow, error) {
	head, err := featuredHead(l, appliedBy, now)
	if err != nil {
		return store.MCPFeaturedHead{}, nil, err
	}
	rows, err := featuredRows(l)
	if err != nil {
		return store.MCPFeaturedHead{}, nil, err
	}
	if err := textColumnsFit(head, rows); err != nil {
		return store.MCPFeaturedHead{}, nil, err
	}
	if _, err := featuredFromStore(head, rows); err != nil {
		return store.MCPFeaturedHead{}, nil, fmt.Errorf("featured list is not in the form storage keeps: %w", err)
	}
	return head, rows, nil
}

// textColumnsFit refuses a NUL in any string written to a column as it is. PostgreSQL's TEXT
// cannot hold one, so the apply would fail on Postgres only, after the copy took the list in;
// JSON columns escape it and are not concerned.
func textColumnsFit(h store.MCPFeaturedHead, rows []store.MCPFeaturedRemoteRow) error {
	vals := []string{h.Digest, h.SpecVersion, h.ProminenceList, h.AppliedBy}
	for _, r := range rows {
		vals = append(vals, r.Name, r.Version, r.Title, r.URL, r.Tier, r.UnconfirmedBy, r.WarningBy, r.IssuerHost)
	}
	for _, v := range vals {
		if strings.ContainsRune(v, 0) {
			return fmt.Errorf("featured list: a text value holds a NUL")
		}
	}
	return nil
}

// featuredHead is the head of applying l, by appliedBy at now.
func featuredHead(l mcpcatalog.FeaturedList, appliedBy string, now time.Time) (store.MCPFeaturedHead, error) {
	d, err := l.Digest()
	if err != nil {
		return store.MCPFeaturedHead{}, err
	}
	return store.MCPFeaturedHead{
		Digest:         d,
		GeneratedAt:    l.GeneratedAt.UnixMilli(),
		SpecVersion:    l.SpecVersion,
		ProminenceList: l.ProminenceList,
		AppliedAt:      now.UnixMilli(),
		AppliedBy:      appliedBy,
	}, nil
}

// featuredRows are l's remotes as rows, numbered in order.
//
// A time the rows cannot keep (mcpcatalog.RepresentableTime) is an error: the list would be
// applied and then fail to read back with its digest, leaving the tenant a list it cannot read.
func featuredRows(l mcpcatalog.FeaturedList) ([]store.MCPFeaturedRemoteRow, error) {
	if !mcpcatalog.RepresentableTime(l.GeneratedAt) {
		return nil, fmt.Errorf("featured list: generatedAt cannot be kept")
	}
	out := make([]store.MCPFeaturedRemoteRow, 0, len(l.Remotes))
	for i, r := range l.Remotes {
		row := store.MCPFeaturedRemoteRow{
			Position: i, Name: r.Name, Version: r.Version, Title: r.Title, RemoteIndex: r.RemoteIndex,
			URL: r.URL, URLUnchanged: r.URLUnchanged, Tier: string(r.Tier), UnconfirmedBy: r.UnconfirmedBy, WarningBy: r.WarningBy,
			IssuerHost: r.IssuerHost,
		}
		if r.RelativeTo != nil {
			b, err := json.Marshal(r.RelativeTo)
			if err != nil {
				return nil, err
			}
			row.RelativeTo = string(b)
		}
		b, err := json.Marshal(r.ListedBy)
		if err != nil {
			return nil, err
		}
		row.ListedBy = string(b)
		if r.ReadAt != nil {
			if !mcpcatalog.RepresentableTime(*r.ReadAt) {
				return nil, fmt.Errorf("featured %s remote %d: readAt cannot be kept", r.Name, r.RemoteIndex)
			}
			row.ReadAt = r.ReadAt.UnixMilli()
		}
		out = append(out, row)
	}
	return out, nil
}

// featuredFromStore is the list a tenant holds, from its head and rows. A tenant with none
// holds the empty list. The list's digest is checked against the head's, so a list that does
// not read back as written is an error, never a list an approval could be bound to.
func featuredFromStore(h store.MCPFeaturedHead, rows []store.MCPFeaturedRemoteRow) (mcpcatalog.FeaturedList, error) {
	if !h.Held() {
		return mcpcatalog.FeaturedList{}, nil
	}
	l := mcpcatalog.FeaturedList{
		GeneratedAt:    time.UnixMilli(h.GeneratedAt).UTC(),
		SpecVersion:    h.SpecVersion,
		ProminenceList: h.ProminenceList,
		Remotes:        make([]mcpcatalog.FeaturedRemote, 0, len(rows)),
	}
	for _, row := range rows {
		r := mcpcatalog.FeaturedRemote{
			Name: row.Name, Version: row.Version, Title: row.Title, RemoteIndex: row.RemoteIndex,
			URL: row.URL, URLUnchanged: row.URLUnchanged, Tier: mcpcatalog.Tier(row.Tier), UnconfirmedBy: row.UnconfirmedBy, WarningBy: row.WarningBy,
			IssuerHost: row.IssuerHost,
		}
		if row.RelativeTo != "" {
			var rt mcpcatalog.RelativeTo
			if err := json.Unmarshal([]byte(row.RelativeTo), &rt); err != nil {
				return mcpcatalog.FeaturedList{}, fmt.Errorf("featured %s remote %d: relativeTo: %w", row.Name, row.RemoteIndex, err)
			}
			r.RelativeTo = &rt
		}
		if row.ListedBy != "" {
			if err := json.Unmarshal([]byte(row.ListedBy), &r.ListedBy); err != nil {
				return mcpcatalog.FeaturedList{}, fmt.Errorf("featured %s remote %d: listedBy: %w", row.Name, row.RemoteIndex, err)
			}
		}
		if row.ReadAt != 0 {
			t := time.UnixMilli(row.ReadAt).UTC()
			r.ReadAt = &t
		}
		l.Remotes = append(l.Remotes, r)
	}
	if d, err := l.Digest(); err != nil || d != h.Digest {
		return mcpcatalog.FeaturedList{}, fmt.Errorf("featured list does not read back with its stored digest %s (%v)", h.Digest, err)
	}
	return l, nil
}

// featuredBody is the shortlist copy's body: the list as JSON. A list a tenant could not apply
// (featuredForStore) is refused here already, so the copy never holds one.
func featuredBody(l mcpcatalog.FeaturedList) (string, error) {
	if _, _, err := featuredForStore(l, store.MCPFeaturedAuto, time.Time{}); err != nil {
		return "", err
	}
	b, err := json.Marshal(l)
	return string(b), err
}

// featuredFromBody reads the shortlist copy's body back, checking it against its digest.
func featuredFromBody(body, digest string) (mcpcatalog.FeaturedList, error) {
	var l mcpcatalog.FeaturedList
	if err := json.Unmarshal([]byte(body), &l); err != nil {
		return mcpcatalog.FeaturedList{}, fmt.Errorf("shortlist copy: %w", err)
	}
	if d, err := l.Digest(); err != nil || d != digest {
		return mcpcatalog.FeaturedList{}, fmt.Errorf("shortlist copy does not read back with its stored digest %s (%v)", digest, err)
	}
	return l, nil
}
