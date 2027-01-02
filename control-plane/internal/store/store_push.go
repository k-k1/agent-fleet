package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
)

// PushSubscription is one browser install a member enabled Web Push on (#4750).
type PushSubscription struct {
	ID, MembershipID, Endpoint, P256dh, Auth string
	UserAgent, CreatedAt, LastOKAt           string
	// ReleaseToken is set by the registration that wrote the row and replaced by every later one. It
	// is write-only here: reads leave it empty, and only ReleasePushEndpointIfToken compares it.
	ReleaseToken string
}

// PushSubscriptionID is the id a subscription is listed and removed by: derived from the
// endpoint, so the endpoint itself (a bearer URL for that browser) never has to leave the server.
func PushSubscriptionID(endpoint string) string {
	sum := sha256.Sum256([]byte(endpoint))
	return hex.EncodeToString(sum[:8])
}

type PushSubscriptionStore interface {
	// AddPushSubscription stores sub for its membership unless that would give the membership more
	// than max endpoints; it reports whether it stored. Re-registering an endpoint the membership
	// already holds is not a new device and always succeeds. An endpoint held by another membership
	// moves to this one. A refusal also drops the endpoint from the membership that held it when the
	// call began, if sub carries that row's keys: the browser has left that member even though this
	// one has no room. A registration made since then is not that row and stays.
	AddPushSubscription(ctx context.Context, sub PushSubscription, max int) (stored bool, releaseToken string, err error)
	ListPushSubscriptions(ctx context.Context, membershipID string) ([]PushSubscription, error)
	// GetPushSubscription answers the row for endpoint if membershipID still holds it. A send
	// falls back to it when the member's status cannot be read, so it must not touch membership.
	GetPushSubscription(ctx context.Context, membershipID, endpoint string) (PushSubscription, bool, error)
	// GetPushSendTarget is GetPushSubscription with the membership's delivery context (TenantSlug
	// and IdentityID left empty) read in the same statement, so a send checks the device's owner, the member's
	// status and the text setting at one point in time. withText false leaves the tenant setting
	// out of the statement and answers IncludeText false.
	GetPushSendTarget(ctx context.Context, membershipID, endpoint string, withText bool) (PushSubscription, PushDelivery, bool, error)
	// DeletePushSubscription reports whether a row of that membership was removed.
	DeletePushSubscription(ctx context.Context, membershipID, id string) (bool, error)
	// DeletePushSubscriptionByEndpoint drops a subscription the push service says is gone. It is
	// scoped to the membership the send was made for: a row that moved to another member while
	// the send was in flight is not that subscription any more and must survive a stale result.
	DeletePushSubscriptionByEndpoint(ctx context.Context, membershipID, endpoint string) error
	// ReleasePushEndpoint drops the row for endpoint whoever holds it, but only when the caller
	// presents the subscription's own keys: the endpoint alone is not proof of owning the browser.
	ReleasePushEndpoint(ctx context.Context, endpoint, p256dh, auth string) error
	// ReleasePushEndpointIfToken is ReleasePushEndpoint that also requires token to be the one the
	// current registration of the row was made with, so a late release sent for an earlier
	// registration (another member's, on a browser that has since switched) deletes nothing.
	ReleasePushEndpointIfToken(ctx context.Context, endpoint, p256dh, auth, token string) error
	TouchPushSubscription(ctx context.Context, membershipID, endpoint, at string) error
	// GetPushPrefs reads the member's push switches in one statement, so a send sees one saved
	// state. A list that cannot be read counts as empty, without touching the others.
	GetPushPrefs(ctx context.Context, membershipID string) (PushPrefs, error)
	// PutPushPrefs replaces each list that is not nil (a nil one is left as saved), in one statement, and answers what is stored afterwards.
	PutPushPrefs(ctx context.Context, membershipID string, up PushPrefsUpdate) (PushPrefs, error)
	// PushDeliveryContext answers, for one send: whether the membership is still active, whether
	// its tenant allows a question's text in the push (default false), the tenant's slug (the
	// name the Console selects a tenant by) and the account it belongs to. An inactive or unknown membership is the zero value.
	PushDeliveryContext(ctx context.Context, membershipID string) (PushDelivery, error)
	GetTenantPushIncludeText(ctx context.Context, tenantID string) (bool, error)
	PutTenantPushIncludeText(ctx context.Context, tenantID, tenantSlug string, on bool, actorID string) error
}

// PushSubscribedMembershipStore is kept apart from PushSubscriptionStore because only the
// notification drain needs it, not the push sender that takes the narrower interface.
type PushSubscribedMembershipStore interface {
	// ListPushSubscribedMemberships answers every membership holding at least one subscription,
	// in one read: a sweep over all workspaces asks this once instead of once per workspace.
	ListPushSubscribedMemberships(ctx context.Context) ([]string, error)
}

// PushDelivery is what one push send needs to know about the receiving membership.
type PushDelivery struct {
	Active, IncludeText bool
	TenantSlug          string
	// IdentityID is the account behind the membership, the same for all of that person's tenants.
	IdentityID string
}

const pushCols = `SELECT id, membership_id, endpoint, p256dh, auth, user_agent, created_at, last_ok_at FROM push_subscription`

// UpsertPushSubscription stores sub for its membership with no device cap; an endpoint already
// held by another membership moves to this one. The API goes through AddPushSubscription.
func (s *SQL) UpsertPushSubscription(ctx context.Context, p PushSubscription) error {
	_, err := upsertPushSubscription(ctx, s.db, p)
	return err
}

// AddPushSubscription counts and writes in one transaction under the membership's row lock, so
// two registrations of the same member run one after the other and cannot both pass the count:
// as separate statements, N concurrent registrations could overshoot the cap by N-1. SQLite serialises through its single connection; on Postgres the row lock
// does, and the count starts after it, so READ COMMITTED sees every row the other one committed.
//
// The refusal's release is conditioned on the owner and token read before that lock is waited for:
// by the time of the refusal another member may have registered the same subscription, and a
// release by its keys alone would delete that newer row.
func (s *SQL) AddPushSubscription(ctx context.Context, p PushSubscription, max int) (bool, string, error) {
	var prevOwner, prevToken string
	err := s.db.QueryRowContext(ctx, `SELECT membership_id, release_token FROM push_subscription WHERE endpoint=? AND p256dh=? AND auth=?`,
		p.Endpoint, p.P256dh, p.Auth).Scan(&prevOwner, &prevToken)
	if err != nil && err != sql.ErrNoRows {
		return false, "", err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, "", err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE membership SET id=id WHERE id=?`, p.MembershipID); err != nil {
		return false, "", err
	}
	// held is checked apart from the count so that a member already past max (rows from before the
	// cap was atomic) can still refresh a device it holds.
	var total, held int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(CASE WHEN endpoint=? THEN 1 ELSE 0 END), 0)
		FROM push_subscription WHERE membership_id=?`, p.Endpoint, p.MembershipID).Scan(&total, &held); err != nil {
		return false, "", err
	}
	if held == 0 && total >= max {
		if prevOwner == "" {
			return false, "", nil
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM push_subscription
			WHERE endpoint=? AND p256dh=? AND auth=? AND membership_id=? AND release_token=?`,
			p.Endpoint, p.P256dh, p.Auth, prevOwner, prevToken); err != nil {
			return false, "", err
		}
		return false, "", tx.Commit()
	}
	token, err := upsertPushSubscription(ctx, tx, p)
	if err != nil {
		return false, "", err
	}
	return true, token, tx.Commit()
}

// upsertPushSubscription writes the row and answers the release token it ended up with. A
// re-registration by the same member with the same keys keeps the token the row already has, so a
// release the Console started with it still applies (and a lost 201 changes nothing); a new row, a
// different owner, other keys or a row from before the column get p.ReleaseToken.
func upsertPushSubscription(ctx context.Context, q sqlExecQuery, p PushSubscription) (string, error) {
	if p.ID == "" {
		p.ID = PushSubscriptionID(p.Endpoint)
	}
	if p.CreatedAt == "" {
		p.CreatedAt = NowTS()
	}
	var token string
	err := q.QueryRowContext(ctx, `INSERT INTO push_subscription(id, membership_id, endpoint, p256dh, auth, user_agent, created_at, release_token)
		VALUES(?,?,?,?,?,?,?,?) ON CONFLICT(endpoint) DO UPDATE SET
		release_token = CASE WHEN push_subscription.membership_id=excluded.membership_id AND push_subscription.p256dh=excluded.p256dh
			AND push_subscription.auth=excluded.auth AND push_subscription.release_token<>''
			THEN push_subscription.release_token ELSE excluded.release_token END,
		membership_id=excluded.membership_id, p256dh=excluded.p256dh, auth=excluded.auth, user_agent=excluded.user_agent
		RETURNING release_token`,
		p.ID, p.MembershipID, p.Endpoint, p.P256dh, p.Auth, p.UserAgent, p.CreatedAt, p.ReleaseToken).Scan(&token)
	return token, err
}

func (s *SQL) ListPushSubscriptions(ctx context.Context, membershipID string) ([]PushSubscription, error) {
	rows, err := s.db.QueryContext(ctx, pushCols+` WHERE membership_id=? ORDER BY created_at, id`, membershipID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PushSubscription
	for rows.Next() {
		var p PushSubscription
		if err := rows.Scan(&p.ID, &p.MembershipID, &p.Endpoint, &p.P256dh, &p.Auth, &p.UserAgent, &p.CreatedAt, &p.LastOKAt); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *SQL) ListPushSubscribedMemberships(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT membership_id FROM push_subscription`)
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

func (s *SQL) GetPushSubscription(ctx context.Context, membershipID, endpoint string) (PushSubscription, bool, error) {
	var p PushSubscription
	err := s.db.QueryRowContext(ctx, pushCols+` WHERE membership_id=? AND endpoint=?`, membershipID, endpoint).
		Scan(&p.ID, &p.MembershipID, &p.Endpoint, &p.P256dh, &p.Auth, &p.UserAgent, &p.CreatedAt, &p.LastOKAt)
	if err == sql.ErrNoRows {
		return PushSubscription{}, false, nil
	}
	return p, err == nil, err
}

func (s *SQL) GetPushSendTarget(ctx context.Context, membershipID, endpoint string, withText bool) (PushSubscription, PushDelivery, bool, error) {
	var p PushSubscription
	var active, inc int64
	text, join := `0`, ``
	if withText {
		text, join = `COALESCE(t.include_text, 0)`, `LEFT JOIN tenant_push_setting t ON t.tenant_id = m.tenant_id`
	}
	err := s.db.QueryRowContext(ctx, `SELECT s.id, s.membership_id, s.endpoint, s.p256dh, s.auth, s.user_agent, s.created_at, s.last_ok_at,
		CASE WHEN m.status='active' THEN 1 ELSE 0 END, `+text+`
		FROM push_subscription s
		LEFT JOIN membership m ON m.id = s.membership_id
		`+join+`
		WHERE s.membership_id=? AND s.endpoint=?`, membershipID, endpoint).
		Scan(&p.ID, &p.MembershipID, &p.Endpoint, &p.P256dh, &p.Auth, &p.UserAgent, &p.CreatedAt, &p.LastOKAt, &active, &inc)
	if err == sql.ErrNoRows {
		return PushSubscription{}, PushDelivery{}, false, nil
	}
	if err != nil {
		return PushSubscription{}, PushDelivery{}, false, err
	}
	return p, PushDelivery{Active: active != 0, IncludeText: inc != 0}, true, nil
}

func (s *SQL) DeletePushSubscription(ctx context.Context, membershipID, id string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM push_subscription WHERE membership_id=? AND id=?`, membershipID, id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func (s *SQL) DeletePushSubscriptionByEndpoint(ctx context.Context, membershipID, endpoint string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM push_subscription WHERE membership_id=? AND endpoint=?`, membershipID, endpoint)
	return err
}

func (s *SQL) TouchPushSubscription(ctx context.Context, membershipID, endpoint, at string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE push_subscription SET last_ok_at=? WHERE membership_id=? AND endpoint=?`, at, membershipID, endpoint)
	return err
}

func (s *SQL) ReleasePushEndpoint(ctx context.Context, endpoint, p256dh, auth string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM push_subscription WHERE endpoint=? AND p256dh=? AND auth=?`, endpoint, p256dh, auth)
	return err
}

func (s *SQL) ReleasePushEndpointIfToken(ctx context.Context, endpoint, p256dh, auth, token string) error {
	// An empty token never matches: a row written before the column existed has '' and is released
	// by the keys-only path, which is what a client without a token calls.
	if token == "" {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM push_subscription WHERE endpoint=? AND p256dh=? AND auth=? AND release_token=?`, endpoint, p256dh, auth, token)
	return err
}

func (s *SQL) GetPushOffKinds(ctx context.Context, membershipID string) ([]string, error) {
	var raw string
	err := s.db.QueryRowContext(ctx, `SELECT off_kinds FROM push_pref WHERE membership_id=?`, membershipID).Scan(&raw)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	if json.Unmarshal([]byte(raw), &out) != nil {
		// An unreadable row must not silence the member's pushes for good, nor flood them: read it as
		// "nothing turned off" and let the next save repair it.
		return nil, nil
	}
	return out, nil
}

func (s *SQL) PutPushOffKinds(ctx context.Context, membershipID string, kinds []string) error {
	if kinds == nil {
		kinds = []string{}
	}
	b, _ := json.Marshal(kinds)
	_, err := s.db.ExecContext(ctx, `INSERT INTO push_pref(membership_id, off_kinds, updated_at) VALUES(?,?,?)
		ON CONFLICT(membership_id) DO UPDATE SET off_kinds=excluded.off_kinds, updated_at=excluded.updated_at`,
		membershipID, string(b), NowTS())
	return err
}

func decodeOffList(raw string) []string {
	var out []string
	if json.Unmarshal([]byte(raw), &out) != nil {
		return nil
	}
	return out
}

// PushPrefs is a member's push switches: the kinds and the origins turned off, the groups turned off
// (kept apart from the origins, see migration 0224) and the opt-ins turned on. All empty is the default.
type PushPrefs struct {
	OffKinds, OffOrigins, OffGroups, OnOrigins []string
}

// PushPrefsUpdate replaces the lists that are not nil. The groups are edited, not replaced: EditGroups
// gets the saved list under the row's write lock, so a switch flipped on one screen cannot be undone
// by another screen's older copy.
type PushPrefsUpdate struct {
	OffKinds, OffOrigins, OnOrigins *[]string
	EditGroups                      func([]string) []string
}

const pushPrefCols = `off_kinds, off_origins, off_groups, on_origins`

func scanPushPrefs(row interface{ Scan(...any) error }) (PushPrefs, error) {
	var k, off, groups, on string
	if err := row.Scan(&k, &off, &groups, &on); err != nil {
		return PushPrefs{}, err
	}
	return PushPrefs{OffKinds: decodeOffList(k), OffOrigins: decodeOffList(off), OffGroups: decodeOffList(groups), OnOrigins: decodeOffList(on)}, nil
}

func (s *SQL) GetPushPrefs(ctx context.Context, membershipID string) (PushPrefs, error) {
	p, err := scanPushPrefs(s.db.QueryRowContext(ctx, `SELECT `+pushPrefCols+` FROM push_pref WHERE membership_id=?`, membershipID))
	if err == sql.ErrNoRows {
		return PushPrefs{}, nil
	}
	return p, err
}

func (s *SQL) PutPushPrefs(ctx context.Context, membershipID string, up PushPrefsUpdate) (PushPrefs, error) {
	set := `updated_at=excluded.updated_at`
	vals := []any{membershipID}
	for _, c := range []struct {
		col  string
		list *[]string
	}{{"off_kinds", up.OffKinds}, {"off_origins", up.OffOrigins}, {"off_groups", nil}, {"on_origins", up.OnOrigins}} {
		v := "[]"
		if c.list != nil {
			set += ", " + c.col + "=excluded." + c.col
			v = encodeList(*c.list)
		}
		vals = append(vals, v)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return PushPrefs{}, err
	}
	defer tx.Rollback()
	// The write comes first: it takes the row's lock, which the group edit below reads under.
	out, err := scanPushPrefs(tx.QueryRowContext(ctx, `INSERT INTO push_pref(membership_id, `+pushPrefCols+`, updated_at) VALUES(?,?,?,?,?,?)
		ON CONFLICT(membership_id) DO UPDATE SET `+set+` RETURNING `+pushPrefCols, append(vals, NowTS())...))
	if err != nil {
		return PushPrefs{}, err
	}
	if up.EditGroups != nil {
		out.OffGroups = up.EditGroups(out.OffGroups)
		if _, err := tx.ExecContext(ctx, `UPDATE push_pref SET off_groups=? WHERE membership_id=?`, encodeList(out.OffGroups), membershipID); err != nil {
			return PushPrefs{}, err
		}
	}
	return out, tx.Commit()
}

func encodeList(l []string) string {
	if l == nil {
		return "[]"
	}
	b, _ := json.Marshal(l)
	return string(b)
}

func (s *SQL) PushDeliveryContext(ctx context.Context, membershipID string) (PushDelivery, error) {
	var inc sql.NullInt64
	var slug, identity string
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(t.include_text, 0), COALESCE(tn.slug, ''), m.identity_id FROM membership m
		LEFT JOIN tenant tn ON tn.id = m.tenant_id
		LEFT JOIN tenant_push_setting t ON t.tenant_id = m.tenant_id
		WHERE m.id=? AND m.status='active'`, membershipID).Scan(&inc, &slug, &identity)
	if err == sql.ErrNoRows {
		return PushDelivery{}, nil
	}
	if err != nil {
		return PushDelivery{}, err
	}
	return PushDelivery{Active: true, IncludeText: inc.Int64 != 0, TenantSlug: slug, IdentityID: identity}, nil
}

func (s *SQL) GetTenantPushIncludeText(ctx context.Context, tenantID string) (bool, error) {
	var v int
	err := s.db.QueryRowContext(ctx, `SELECT include_text FROM tenant_push_setting WHERE tenant_id=?`, tenantID).Scan(&v)
	if err == sql.ErrNoRows {
		return false, nil
	}
	return v != 0, err
}

// PutTenantPushIncludeText stores the setting and its tenant.push_settings audit row in one
// transaction: an admin's change to what leaves through the push services must not stand
// without its audit row.
func (s *SQL) PutTenantPushIncludeText(ctx context.Context, tenantID, tenantSlug string, on bool, actorID string) error {
	v := 0
	if on {
		v = 1
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO tenant_push_setting(tenant_id, include_text, updated_by, updated_at) VALUES(?,?,?,?)
		ON CONFLICT(tenant_id) DO UPDATE SET include_text=excluded.include_text, updated_by=excluded.updated_by, updated_at=excluded.updated_at`,
		tenantID, v, actorID, NowTS()); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO audit_log(id, tenant_id, actor_kind, actor_id, action, target, detail, at) VALUES(?, ?, 'user', ?, 'tenant.push_settings', ?, ?, ?)`,
		NewID(), tenantID, actorID, tenantSlug, fmt.Sprintf("include_text=%t", on), NowTS()); err != nil {
		return err
	}
	return tx.Commit()
}
