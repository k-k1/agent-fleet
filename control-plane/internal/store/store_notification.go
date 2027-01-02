package store

import (
	"cmp"
	"context"
	"database/sql"
	"slices"
	"strings"
)

// Notification is a membership-scoped, content-free activity record shared by
// every browser the member uses. Payload contains only structured metadata; chat
// answer/question text is deliberately never persisted here.
type Notification struct {
	Seq                                                           int64
	EventID, MembershipID, Kind, TargetType, TargetID, TargetKind string
	DisplayName, Payload, CreatedAt, SeenAt                       string
	// OriginRoot is own, autorun, schedule, project or assistant ("" reads as own); OriginChild is true when the
	// session was itself started by another session.
	OriginRoot  string
	OriginChild bool
	// OriginProject is the project's name under OriginRoot project, else "".
	OriginProject string
	// PushUntil (RFC3339) is the instant after which the row is not pushed, "" for none.
	PushUntil string
}

type UsageNotificationState struct {
	MembershipID, Source, WindowKey, ResetsAt string
	Armed                                     int
}

type NotificationStore interface {
	InsertNotification(ctx context.Context, n Notification) error
	ListNotificationsByGroup(ctx context.Context, membershipID, retainAfter string, perGroup int) ([]Notification, error)
	ListNotifications(ctx context.Context, membershipID, retainAfter string, limit int) ([]Notification, error)
	CountUnseenNotifications(ctx context.Context, membershipID, retainAfter string) (int, error)
	CountUnseenNotificationsByOrigin(ctx context.Context, membershipID, retainAfter string) (map[string]int, error)
	MarkNotificationsSeenThrough(ctx context.Context, membershipID string, seq int64, seenAt string) error
	MarkNotificationsSeen(ctx context.Context, membershipID string, eventIDs []string, seenAt string) error
	SweepNotifications(ctx context.Context, retainBefore string) error
	GetUsageNotificationState(ctx context.Context, membershipID, source, windowKey string) (UsageNotificationState, bool, error)
	PutUsageNotificationState(ctx context.Context, state UsageNotificationState) error
	// ApplyUsageObservation is the reset notification's whole read-decide-write for one post,
	// in one transaction fenced by the source's login generation (store_limit_board.go).
	ApplyUsageObservation(ctx context.Context, membershipID, source, epoch, epochSince string, windowKeys []string,
		decide func(windowKey string, prev UsageNotificationState, found bool) (UsageNotificationState, *Notification)) (accepted bool, err error)
}

// --- Notification center -------------------------------------------------------

const notificationCols = `SELECT seq, event_id, membership_id, kind, target_type, target_id, target_kind, display_name, payload, created_at, seen_at, origin_root, origin_child, origin_project, push_until FROM notification`

func scanNotification(row scanner) (Notification, error) {
	var n Notification
	var child int
	err := row.Scan(&n.Seq, &n.EventID, &n.MembershipID, &n.Kind, &n.TargetType,
		&n.TargetID, &n.TargetKind, &n.DisplayName, &n.Payload, &n.CreatedAt, &n.SeenAt, &n.OriginRoot, &child, &n.OriginProject, &n.PushUntil)
	n.OriginChild = child != 0
	return n, err
}

func (s *SQL) InsertNotification(ctx context.Context, n Notification) error {
	inserted, err := insertNotification(ctx, s.db, n)
	if inserted && s.onNotification != nil {
		s.onNotification(n)
	}
	return err
}

func insertNotification(ctx context.Context, q memoQuerier, n Notification) (bool, error) {
	return affected(q.ExecContext(ctx, `INSERT INTO notification(event_id, membership_id, kind, target_type, target_id, target_kind, display_name, payload, created_at, seen_at, origin_root, origin_child, origin_project, push_until)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(membership_id, event_id) DO NOTHING`, n.EventID, n.MembershipID,
		n.Kind, n.TargetType, n.TargetID, n.TargetKind, n.DisplayName, n.Payload, n.CreatedAt, n.SeenAt,
		originRootOrOwn(n.OriginRoot), b2i(n.OriginChild), n.OriginProject, n.PushUntil))
}

// SetNotificationHook registers fn to be called, after the insert has committed, for every
// notification row InsertNotification creates. fn must return quickly (hand the work to a
// goroutine): it runs on the inserting caller. Call it once at start-up, before the store is
// shared; it is not synchronised.
func (s *SQL) SetNotificationHook(fn func(Notification)) { s.onNotification = fn }

func (s *SQL) ListNotifications(ctx context.Context, membershipID, retainAfter string, limit int) ([]Notification, error) {
	rows, err := s.db.QueryContext(ctx, notificationCols+` WHERE membership_id=? AND created_at>=? ORDER BY seq DESC LIMIT ?`, membershipID, retainAfter, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Notification
	for rows.Next() {
		n, err := scanNotification(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// notificationGroup is the Console's group of a row: assistant, project, or the origin otherwise. An
// older Agent's Assistant message carries no origin, so its kind places it.
const notificationGroup = `CASE WHEN kind='assistant-message' THEN 'assistant' ELSE origin_root END`

// CountUnseenNotificationsByOrigin counts the unseen rows per group.
func (s *SQL) CountUnseenNotificationsByOrigin(ctx context.Context, membershipID, retainAfter string) (map[string]int, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+notificationGroup+`, COUNT(*) FROM notification WHERE membership_id=? AND created_at>=? AND seen_at='' GROUP BY 1`, membershipID, retainAfter)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var root string
		var n int
		if err := rows.Scan(&root, &n); err != nil {
			return nil, err
		}
		out[root] = n
	}
	return out, rows.Err()
}

// ListNotificationsByGroup is, for each of the Console's groups, its perGroup newest rows and its
// perGroup newest unseen ones, newest first overall. One cut over all rows would let a busy group push
// another's waiting question out of the list, and unseen rows alone would hide what has just happened
// behind old unread ones.
func (s *SQL) ListNotificationsByGroup(ctx context.Context, membershipID, retainAfter string, perGroup int) ([]Notification, error) {
	var out []Notification
	have := map[int64]bool{}
	for _, group := range []string{notificationGroup + `='project'`, notificationGroup + `='assistant'`, notificationGroup + ` NOT IN ('project','assistant')`} {
		for _, state := range []string{``, ` AND seen_at=''`} {
			got, err := s.queryNotifications(ctx, notificationCols+` WHERE membership_id=? AND created_at>=? AND `+group+state+
				` ORDER BY seq DESC LIMIT ?`, membershipID, retainAfter, perGroup)
			if err != nil {
				return nil, err
			}
			for _, n := range got {
				if !have[n.Seq] {
					have[n.Seq] = true
					out = append(out, n)
				}
			}
		}
	}
	slices.SortFunc(out, func(a, b Notification) int { return cmp.Compare(b.Seq, a.Seq) })
	return out, nil
}

func (s *SQL) queryNotifications(ctx context.Context, query string, args ...any) ([]Notification, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Notification
	for rows.Next() {
		n, err := scanNotification(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

func (s *SQL) CountUnseenNotifications(ctx context.Context, membershipID, retainAfter string) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM notification WHERE membership_id=? AND created_at>=? AND seen_at=''`, membershipID, retainAfter).Scan(&n)
	return n, err
}

func (s *SQL) MarkNotificationsSeenThrough(ctx context.Context, membershipID string, seq int64, seenAt string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE notification SET seen_at=? WHERE membership_id=? AND seq<=? AND seen_at=''`, seenAt, membershipID, seq)
	return err
}

func (s *SQL) MarkNotificationsSeen(ctx context.Context, membershipID string, eventIDs []string, seenAt string) error {
	if len(eventIDs) == 0 {
		return nil
	}
	ph := make([]string, len(eventIDs))
	args := []any{seenAt, membershipID}
	for i, id := range eventIDs {
		ph[i] = "?"
		args = append(args, id)
	}
	_, err := s.db.ExecContext(ctx, `UPDATE notification SET seen_at=? WHERE membership_id=? AND event_id IN (`+strings.Join(ph, ",")+`)`, args...)
	return err
}

func (s *SQL) SweepNotifications(ctx context.Context, retainBefore string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM notification WHERE created_at<?`, retainBefore)
	return err
}

func (s *SQL) GetUsageNotificationState(ctx context.Context, membershipID, source, windowKey string) (UsageNotificationState, bool, error) {
	var st UsageNotificationState
	err := s.db.QueryRowContext(ctx, `SELECT membership_id, source, window_key, resets_at, armed FROM notification_usage_state WHERE membership_id=? AND source=? AND window_key=?`, membershipID, source, windowKey).
		Scan(&st.MembershipID, &st.Source, &st.WindowKey, &st.ResetsAt, &st.Armed)
	if err == sql.ErrNoRows {
		return UsageNotificationState{}, false, nil
	}
	return st, err == nil, err
}

func (s *SQL) PutUsageNotificationState(ctx context.Context, st UsageNotificationState) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO notification_usage_state(membership_id, source, window_key, resets_at, armed) VALUES(?,?,?,?,?)
		ON CONFLICT(membership_id, source, window_key) DO UPDATE SET resets_at=excluded.resets_at, armed=excluded.armed`,
		st.MembershipID, st.Source, st.WindowKey, st.ResetsAt, st.Armed)
	return err
}

// originRootOrOwn stores "own" for a notification no origin was set on (the control plane's own
// events, an older Agent's entries).
func originRootOrOwn(r string) string {
	if r == "" {
		return "own"
	}
	return r
}
