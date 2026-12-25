package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// WorkItemBatch describes a list refresh for ReplaceWorkItemBatch: when it began, and what to
// record per query it fetched successfully.
type WorkItemBatch struct {
	At    time.Time
	Fetch map[string]WorkItemFetch
}

// WorkItemFetch is a successful fetch's record on its query.
type WorkItemFetch struct {
	FetchedAt  string
	MatchTotal int
}

// WorkItemFetchFailure is a failed fetch's record on its query. FetchedAt is what fetched_at is set
// to: a failure inside a fetch stamps now; "" (an unreachable Agent) keeps the stored value, which
// a refresh that began earlier may have advanced since the caller read it.
type WorkItemFetchFailure struct {
	QueryID, FetchedAt, Message string
	WithdrawCanComment          bool
}

// WorkItemQuery is one saved search that feeds the work item inbox (docs/log/80). af holds
// the query, not a copy of the tracker: GitHub gets search syntax, Jira gets JQL. Full
// synchronisation is deliberately not a thing (docs/log/80 §80.12) — the query is what keeps
// the rail short. FetchedAt/LastError record the last attempt (see
// MarkWorkItemQueryFetched for why the stamp is written even when the fetch failed).
// MatchTotal says whether the last successful fetch left rows out: 0 when it did not, the
// tracker's count of matches when it did, -1 when it did but the tracker gave no count.
type WorkItemQuery struct {
	ID, MembershipID, Provider string
	Label, Query, RepoHint     string
	Enabled                    bool
	Position                   int
	CreatedAt                  string
	FetchedAt, LastError       string
	MatchTotal                 int
}

// WorkItem is one cached row of a query's result. ★ Non-secret metadata ONLY: the
// description, comments and attachments of a ticket are customer data and stay out of
// the CP (ADR 0061 decision 2) — they are read inside the session, where the Workspace
// is running and `gh` / the `jira` CLI can fetch them. Kind is "issue" or "pr"; State is
// normalised to open / in_progress / done / other; Repo is "owner/name" when the
// provider has one (it seeds the launch target).
type WorkItem struct {
	ID, MembershipID, QueryID, Provider string
	Kind, Key, Title, State, URL        string
	Assignee                            string
	Labels                              string // comma separated
	LabelColors                         string // JSON object: label name -> "rrggbb"; "" when none
	Repo                                string
	UpdatedAt, FetchedAt                string
	Checks                              string // JSON object {state,total,failed,pending}; "" when not read. A panel's read adds "panel" (see keepsPanelChecks)
	Mergeable                           string // clean / conflict / unknown; "" when not read
	ItemType                            string // the tracker's issue type (GitHub type, Jira issuetype); "" when none
	Comments                            int    // comment count from the provider's list response; -1 = unknown (provider does not say, or an older Agent)
	CanComment                          bool   // the Agent says the connection may post a comment (Bitbucket rows only)
	// ObservedAt is when the provider was asked for the row's pull request columns (title, state,
	// labels, checks, mergeable), in LiveTS format, by whichever wrote them last: a list refresh
	// or a pull request panel's live read. "" for a row written without a time.
	ObservedAt string
	// ChecksAt / MergeableAt are when the provider was asked for Checks / Mergeable, and
	// ChecksHead / MergeableHead the head commit (CIHeadKey form, "" = unknown) each was read for.
	// They order the two columns apart from ObservedAt, because a live read that could not confirm
	// CI leaves it as it was and must not make it look newer (#5514).
	ChecksAt, ChecksHead       string
	MergeableAt, MergeableHead string
	// LabelsAt is when the provider was asked for Labels and LabelColors, apart from ObservedAt:
	// a read that does not see labels advances the one and not the other (#5503).
	LabelsAt string
	// HeadSeen is the newest known head commit (CIHeadKey form) any read of this pull request saw,
	// HeadSeenAt when. Unlike ChecksAt it moves on every read that knows the head, kept CI or not:
	// a read that saw an older head than this must not store its CI, whatever the stamps say.
	HeadSeen, HeadSeenAt string
	// ReadAt is when the list refresh that produced this row asked the provider. Write-only, for
	// ReplaceWorkItems, which stores it as ObservedAt, ChecksAt and MergeableAt. The zero time
	// means unknown: such a row is stored as listed and never takes columns from a newer read.
	ReadAt time.Time
	// CIHead is the head commit the list refresh read Checks and Mergeable for (any length;
	// ReplaceWorkItems stores its CIHeadKey as ChecksHead and MergeableHead). "" = the Agent did
	// not say, which is how an older Agent reads. Write-only.
	CIHead string
}

// WorkItemLive is what a pull request panel's live read writes into the cached rows of that pull
// request (ADR 0061 decision 24, amended for #5501): the columns the list refresh already fills,
// never a body. Checks is the same JSON object as WorkItem.Checks.
type WorkItemLive struct {
	Title, State, Labels, LabelColors, Checks, Mergeable string
	// KeepChecks and KeepMergeable leave those stored columns as they are: the read could not
	// tell them (a failed, partial or malformed check or mergeability read). A kept column keeps
	// its own stamp too, so it never outranks a refresh that read it. The one exception is a kept
	// value stored for another head than Head: it describes a commit the pull request no longer
	// has, so it is cleared to "not read" instead of shown for the new one. The clear has no stamp
	// (""), so any read of the new head, in either order of arrival, replaces it; a read of the
	// old head is stopped by HeadSeen. Either head unknown ("") keeps the value, which is what an
	// Agent that sends no head gets.
	KeepChecks, KeepMergeable bool
	// PanelChecks says Checks is a pull request panel's read, which also counts what the list
	// refresh and the watch do not look up: it is stored marked, and those two leave it in place
	// while they count less of the same head (keepsPanelChecks). A panel's read always writes.
	PanelChecks bool
	// KeepLabels leaves the stored labels and label colours as they are: the read does not see
	// them (the watch source's does not), so blanking them would erase what the list read.
	KeepLabels bool
	// Head is the pull request's head commit the live read saw, the one Checks and Mergeable
	// belong to.
	Head string
	// URL, when set, limits the write to rows of that page: a self-hosted forge's key names its
	// server by host only, and two servers can have answered for one host in turn.
	URL string
}

// CIHeadKey is the form a head commit is stored and compared in: 12 lowercase characters, the
// length of Bitbucket's abbreviated hash in the list payload, so a list row and the panel's
// resolved full id of one commit are equal.
func CIHeadKey(sha string) string {
	sha = strings.ToLower(strings.TrimSpace(sha))
	if len(sha) > 12 {
		sha = sha[:12]
	}
	return sha
}

// storedChecks is what the store itself reads of a Checks object; the rest is the caller's.
type storedChecks struct {
	Total  int  `json:"total"`
	Failed int  `json:"failed"`
	Panel  bool `json:"panel"`
}

func readStoredChecks(checks string) storedChecks {
	var c storedChecks
	if checks != "" && json.Unmarshal([]byte(checks), &c) != nil {
		return storedChecks{}
	}
	return c
}

// markPanelChecks marks a Checks value as a panel's read. checks is a JSON object with fields, or ""
// which stays "".
func markPanelChecks(checks string) string {
	if !strings.HasSuffix(checks, "}") {
		return checks
	}
	return strings.TrimSuffix(checks, "}") + `,"panel":true}`
}

// checksLine is one row's stored CI with the stamp and head it was read at.
type checksLine struct{ checks, at, head string }

// latestChecks is the line of head read last among a pull request's rows, the zero line when no
// row holds that head. Of equal stamps a panel's line wins. An unknown head matches nothing.
func latestChecks(lines []checksLine, head string) checksLine {
	var best checksLine
	for _, l := range lines {
		if head == "" || l.head != head {
			continue
		}
		if best.head == "" || l.at > best.at || (l.at == best.at && readStoredChecks(l.checks).Panel) {
			best = l
		}
	}
	return best
}

// keepsPanelChecks reports whether read, a list refresh's or a watch's CI of the same head of an
// open pull request as stored, must leave stored in place: a panel stored it and read counts fewer
// entries. Those two
// readers skip the workflow-run lookups (ADR 0133 rule 6.2), so without this a pull request with
// one green check and a workflow held for approval reads as passed again after their next read.
// The kept line can outlive a wait that is over, until the panel is read again. More failures than
// stored has are certain whatever else was not counted, so such a read is written.
func keepsPanelChecks(stored, read string) bool {
	s := readStoredChecks(stored)
	if !s.Panel {
		return false
	}
	r := readStoredChecks(read)
	return r.Total < s.Total && r.Failed <= s.Failed
}

// LiveTS formats t for observed_at: UTC with a fixed nine-digit fraction, so that comparing two
// stamps as strings, which the SQL does, compares them as times. RFC3339Nano trims trailing zeros
// and would sort "…05.1Z" after "…05.12Z".
func LiveTS(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000000000Z") }

// WorkItemSession is the ledger row written when a session is started from an item.
// It is keyed by ItemKey rather than a cache row id, and has no foreign key onto the
// cache, because the cache is a volatile query result while "someone started this"
// outlives it. Its main value is telling the next person that a ticket is already
// being worked on, before they start a second session on it.
type WorkItemSession struct {
	ID, MembershipID, Provider, ItemKey string
	SessionName, Repo, Branch           string
	CreatedAt                           string
	// ItemURL is the item's page for a GitLab or Gitea / Forgejo item, "" for any other provider and
	// for a row written before it was kept.
	ItemURL string
}

// WorkItemStore is the work item inbox (docs/log/80 / ADR 0061), personal scope. The CP
// owns the saved queries and a cache of non-secret metadata; the Workspace Agent owns
// the provider tokens and does the fetching. Everything is scoped by membership.
type WorkItemStore interface {
	ListWorkItemQueries(ctx context.Context, membershipID string) ([]WorkItemQuery, error)
	GetWorkItemQuery(ctx context.Context, id string) (WorkItemQuery, bool, error)
	CreateWorkItemQuery(ctx context.Context, q WorkItemQuery) error
	UpdateWorkItemQuery(ctx context.Context, q WorkItemQuery) error
	DeleteWorkItemQuery(ctx context.Context, id, membershipID string) error
	// MarkWorkItemQueryFetched records the attempt (errMsg="" on success). fetchedAt is
	// stamped even on failure — it is the rate limiter as well as the "last fetched"
	// label, so a provider that 500s must not turn into a fetch on every 4s tick.
	MarkWorkItemQueryFetched(ctx context.Context, id, fetchedAt, errMsg string) error
	// SetWorkItemQueryMatchTotal records WorkItemQuery.MatchTotal. Called on a successful fetch
	// only: a failed one keeps its cached rows, so it keeps the note that goes with them.
	SetWorkItemQueryMatchTotal(ctx context.Context, id string, matchTotal int) error

	ListWorkItems(ctx context.Context, membershipID string) ([]WorkItem, error)
	// ReplaceWorkItems swaps the cached rows of the given queries for `items` in one
	// transaction. Only the listed queries are touched, so a partially failed refresh
	// keeps the other queries' rows instead of blanking the rail.
	ReplaceWorkItems(ctx context.Context, membershipID string, queryIDs []string, items []WorkItem) error
	// ReplaceWorkItemBatch is the list refresh's write: ReplaceWorkItems (or ReplaceWorkItemsAt
	// when gen is non-nil) for a batch that began asking the provider at b.At. In the same
	// transaction it skips a query whose stored batch began later, so a slow older refresh cannot
	// roll back a newer one (a row the newer result dropped, or a row it added to a query the older
	// one found empty), and on the queries it replaces it records the batch and, from b.Fetch, the
	// success fetch record. It returns the queries it replaced. The zero b.At records nothing and
	// skips nothing.
	ReplaceWorkItemBatch(ctx context.Context, membershipID string, queryIDs []string, items []WorkItem, b WorkItemBatch, gen *int64) ([]string, error)
	// RecordWorkItemFetchFailures records failed fetches of a batch that began at batchAt, under
	// the same lock and ordering as ReplaceWorkItemBatch: a query whose stored batch or fetch
	// record is from a later refresh keeps it (and its posting capability). Where it writes, it
	// also withdraws the capability of the query's rows when asked.
	RecordWorkItemFetchFailures(ctx context.Context, membershipID string, batchAt time.Time, fails []WorkItemFetchFailure) error
	// WorkItemCommentGen is the membership's Bitbucket-connection generation (0 = never changed).
	WorkItemCommentGen(ctx context.Context, membershipID string) (int64, error)
	// BumpWorkItemCommentGen starts a new generation and withdraws every cached row's posting
	// capability in one transaction (the rows stay).
	BumpWorkItemCommentGen(ctx context.Context, membershipID string) error
	// ReplaceWorkItemsAt is ReplaceWorkItems for a fetch that began under generation `gen`: in the
	// same transaction that writes the rows it checks the generation, and when it moved, the rows
	// are stored with CanComment cleared. Serialised against BumpWorkItemCommentGen by a row lock.
	ReplaceWorkItemsAt(ctx context.Context, membershipID string, queryIDs []string, items []WorkItem, gen int64) error
	// UpdateWorkItemsLive writes a pull request panel's live read into every cached row of that
	// pull request (any query; the key compared without case, as GitHub and Bitbucket compare
	// repository names). Title, state and labels go to rows observed before readAt; Checks and
	// Mergeable are ordered each by its own stamp (see WorkItemLive.Keep*). It reports how many rows
	// it changed. A key with no cached row changes nothing: a live read never adds a
	// row. It takes the same membership lock as ReplaceWorkItems.
	UpdateWorkItemsLive(ctx context.Context, membershipID, provider, key string, live WorkItemLive, readAt time.Time) (int64, error)
	// ClearWorkItemCanComment withdraws the posting capability of cached rows (the rows stay).
	// queryIDs empty = every row of the membership.
	ClearWorkItemCanComment(ctx context.Context, membershipID string, queryIDs []string) error

	ListWorkItemSessions(ctx context.Context, membershipID string) ([]WorkItemSession, error)
	CreateWorkItemSession(ctx context.Context, s WorkItemSession) error
	DeleteWorkItemSession(ctx context.Context, id, membershipID string) error
}

// ---------------------------------------------------------------------------
// Work item inbox (docs/log/80 / ADR 0061). The CP owns the saved queries and a cache
// of non-secret metadata; the provider tokens stay in the Workspace.
// ---------------------------------------------------------------------------

const workItemQueryCols = `SELECT id, membership_id, provider, label, query, repo_hint,
	enabled, position, created_at, fetched_at, last_error, match_total FROM work_item_query`

func scanWorkItemQuery(sc interface{ Scan(...any) error }) (WorkItemQuery, error) {
	var q WorkItemQuery
	var enabled int
	err := sc.Scan(&q.ID, &q.MembershipID, &q.Provider, &q.Label, &q.Query, &q.RepoHint,
		&enabled, &q.Position, &q.CreatedAt, &q.FetchedAt, &q.LastError, &q.MatchTotal)
	q.Enabled = enabled != 0
	return q, err
}

func (s *SQL) ListWorkItemQueries(ctx context.Context, membershipID string) ([]WorkItemQuery, error) {
	rows, err := s.db.QueryContext(ctx,
		workItemQueryCols+` WHERE membership_id=? ORDER BY position, created_at`, membershipID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []WorkItemQuery
	for rows.Next() {
		q, err := scanWorkItemQuery(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, q)
	}
	return out, rows.Err()
}

func (s *SQL) GetWorkItemQuery(ctx context.Context, id string) (WorkItemQuery, bool, error) {
	q, err := scanWorkItemQuery(s.db.QueryRowContext(ctx, workItemQueryCols+` WHERE id=?`, id))
	if err == sql.ErrNoRows {
		return WorkItemQuery{}, false, nil
	}
	return q, err == nil, err
}

func (s *SQL) CreateWorkItemQuery(ctx context.Context, q WorkItemQuery) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO work_item_query(id, membership_id, provider, label, query, repo_hint,
		 enabled, position, created_at, fetched_at, last_error)
		 VALUES(?,?,?,?,?,?,?,?,?,'','')`,
		q.ID, q.MembershipID, q.Provider, q.Label, q.Query, q.RepoHint,
		b2i(q.Enabled), q.Position, q.CreatedAt)
	return err
}

// UpdateWorkItemQuery is ownership-guarded by membership_id and deliberately leaves
// fetched_at / last_error alone — editing the label must not claim a fresh fetch.
func (s *SQL) UpdateWorkItemQuery(ctx context.Context, q WorkItemQuery) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE work_item_query SET provider=?, label=?, query=?, repo_hint=?, enabled=?, position=?
		 WHERE id=? AND membership_id=?`,
		q.Provider, q.Label, q.Query, q.RepoHint, b2i(q.Enabled), q.Position,
		q.ID, q.MembershipID)
	return err
}

// DeleteWorkItemQuery drops the query and the rows it cached. The ledger
// (work_item_session) is NOT touched: the sessions someone started are not a
// property of the search that surfaced them.
func (s *SQL) DeleteWorkItemQuery(ctx context.Context, id, membershipID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM work_item_cache WHERE query_id=? AND membership_id=?`, id, membershipID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM work_item_query WHERE id=? AND membership_id=?`, id, membershipID); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *SQL) MarkWorkItemQueryFetched(ctx context.Context, id, fetchedAt, errMsg string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE work_item_query SET fetched_at=?, last_error=? WHERE id=?`, fetchedAt, errMsg, id)
	return err
}

func (s *SQL) SetWorkItemQueryMatchTotal(ctx context.Context, id string, matchTotal int) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE work_item_query SET match_total=? WHERE id=?`, matchTotal, id)
	return err
}

const workItemCols = `SELECT id, membership_id, query_id, provider, item_kind, item_key,
	title, state, url, assignee, labels, label_colors, repo, updated_at, fetched_at, checks, mergeable, item_type, can_comment, comments, observed_at,
	checks_at, checks_head, mergeable_at, mergeable_head, head_seen, head_seen_at, labels_at FROM work_item_cache`

func scanWorkItem(sc interface{ Scan(...any) error }) (WorkItem, error) {
	var w WorkItem
	var canComment int
	err := sc.Scan(&w.ID, &w.MembershipID, &w.QueryID, &w.Provider, &w.Kind, &w.Key,
		&w.Title, &w.State, &w.URL, &w.Assignee, &w.Labels, &w.LabelColors, &w.Repo, &w.UpdatedAt, &w.FetchedAt,
		&w.Checks, &w.Mergeable, &w.ItemType, &canComment, &w.Comments, &w.ObservedAt,
		&w.ChecksAt, &w.ChecksHead, &w.MergeableAt, &w.MergeableHead, &w.HeadSeen, &w.HeadSeenAt, &w.LabelsAt)
	w.CanComment = canComment != 0
	return w, err
}

func (s *SQL) ListWorkItems(ctx context.Context, membershipID string) ([]WorkItem, error) {
	rows, err := s.db.QueryContext(ctx,
		workItemCols+` WHERE membership_id=? ORDER BY updated_at DESC, item_key`, membershipID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []WorkItem
	for rows.Next() {
		w, err := scanWorkItem(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// ReplaceWorkItems swaps the cached rows of `queryIDs` for `items` in one transaction.
// ★ Only the named queries are cleared: a refresh where one query failed must keep the
// other queries' rows, otherwise one 401 blanks the whole rail.
func (s *SQL) ReplaceWorkItems(ctx context.Context, membershipID string, queryIDs []string, items []WorkItem) error {
	return s.replaceWorkItems(ctx, membershipID, queryIDs, items, nil)
}

func (s *SQL) ReplaceWorkItemsAt(ctx context.Context, membershipID string, queryIDs []string, items []WorkItem, gen int64) error {
	return s.replaceWorkItems(ctx, membershipID, queryIDs, items, &gen)
}

func (s *SQL) WorkItemCommentGen(ctx context.Context, membershipID string) (int64, error) {
	var g int64
	err := s.db.QueryRowContext(ctx,
		`SELECT gen FROM work_item_comment_gen WHERE membership_id=?`, membershipID).Scan(&g)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return g, err
}

func (s *SQL) BumpWorkItemCommentGen(ctx context.Context, membershipID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if ok, err := lockWorkItems(ctx, tx, membershipID); err != nil || !ok {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE work_item_comment_gen SET gen = gen + 1 WHERE membership_id=?`, membershipID); err != nil {
		return err
	}
	// The generation row's lock is held until commit, so a concurrent replaceWorkItems either
	// committed before it (and is cleared here) or waits and then sees the new generation.
	if _, err := tx.ExecContext(ctx,
		`UPDATE work_item_cache SET can_comment=0 WHERE membership_id=? AND can_comment<>0`, membershipID); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *SQL) replaceWorkItems(ctx context.Context, membershipID string, queryIDs []string, items []WorkItem, gen *int64) error {
	_, err := s.ReplaceWorkItemBatch(ctx, membershipID, queryIDs, items, WorkItemBatch{}, gen)
	return err
}

func (s *SQL) ReplaceWorkItemBatch(ctx context.Context, membershipID string, queryIDs []string, items []WorkItem, b WorkItemBatch, gen *int64) ([]string, error) {
	if len(queryIDs) == 0 {
		return nil, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if ok, err := lockWorkItems(ctx, tx, membershipID); err != nil || !ok {
		return nil, err
	}
	// Read after the lock, so a batch that committed while this one waited is seen. The write
	// of the stamp comes last (see below); every replacer of this membership is serialised on
	// the lock, so nothing moves it in between.
	var stamp string
	attempt := map[string]string{} // the stored attempt_at of each replaced query
	var lateFail map[string]bool   // queries a later refresh failed on: their rows may not be postable
	if !b.At.IsZero() {
		stamp = LiveTS(b.At)
		kept := make([]string, 0, len(queryIDs))
		for _, qid := range queryIDs {
			var have, att string
			err := tx.QueryRowContext(ctx,
				`SELECT batch_at, attempt_at FROM work_item_query WHERE id=? AND membership_id=?`, qid, membershipID).Scan(&have, &att)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return nil, err
			}
			if have > stamp {
				continue
			}
			attempt[qid] = att
			if att > stamp {
				// A later refresh failed on this query (a success of it would have moved batch_at
				// past this batch, and this one would have been skipped). The failure may have
				// withdrawn posting (a 401), and the store does not keep which kind it was, so these
				// older rows are adopted without the capability rather than bring it back.
				if lateFail == nil {
					lateFail = map[string]bool{}
				}
				lateFail[qid] = true
			}
			kept = append(kept, qid)
		}
		if len(kept) == 0 {
			return nil, nil
		}
		if len(kept) < len(queryIDs) {
			keep := make(map[string]bool, len(kept))
			for _, q := range kept {
				keep[q] = true
			}
			rest := make([]WorkItem, 0, len(items))
			for _, w := range items {
				if keep[w.QueryID] {
					rest = append(rest, w)
				}
			}
			queryIDs, items = kept, rest
		}
	}
	if len(lateFail) > 0 {
		items = append([]WorkItem(nil), items...)
		for i := range items {
			if lateFail[items[i].QueryID] {
				items[i].CanComment = false
			}
		}
	}
	if gen != nil {
		var cur int64
		if err := tx.QueryRowContext(ctx,
			`SELECT gen FROM work_item_comment_gen WHERE membership_id=?`, membershipID).Scan(&cur); err != nil {
			return nil, err
		}
		if cur != *gen {
			items = append([]WorkItem(nil), items...)
			for i := range items {
				items[i].CanComment = false
			}
		}
	}
	// Read before the delete: the newer row may sit in one of the queries being replaced.
	newer, err := newerObservedRows(ctx, tx, membershipID, items)
	if err != nil {
		return nil, err
	}
	lines, err := storedChecksLines(ctx, tx, membershipID, items)
	if err != nil {
		return nil, err
	}
	if replaceWorkItemsTestHook != nil {
		replaceWorkItemsTestHook(tx)
	}
	for _, qid := range queryIDs {
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM work_item_cache WHERE membership_id=? AND query_id=?`, membershipID, qid); err != nil {
			return nil, err
		}
	}
	for _, w := range items {
		w.ObservedAt, w.ChecksAt, w.MergeableAt, w.ChecksHead, w.MergeableHead, w.HeadSeen, w.HeadSeenAt, w.LabelsAt = "", "", "", "", "", "", "", ""
		if !w.ReadAt.IsZero() {
			w.ObservedAt = LiveTS(w.ReadAt)
			w.ChecksAt, w.MergeableAt, w.LabelsAt = w.ObservedAt, w.ObservedAt, w.ObservedAt
			w.ChecksHead, w.MergeableHead = CIHeadKey(w.CIHead), CIHeadKey(w.CIHead)
			if w.ChecksHead != "" {
				w.HeadSeen, w.HeadSeenAt = w.ChecksHead, w.ObservedAt
			}
			// Before the newer rows are applied: a line read after this refresh still replaces the
			// kept one. Only an open pull request, so a merged one does not keep a CI marker.
			if w.Kind == "pr" && (w.State == "open" || w.State == "in_progress") {
				if line := latestChecks(lines[liveIdent(w)], w.ChecksHead); keepsPanelChecks(line.checks, w.Checks) {
					w.Checks, w.ChecksAt = line.checks, line.at
				}
			}
			if n, ok := newer[liveIdent(w)]; ok && hasLiveRead(w) {
				n.carryOver(&w)
			}
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO work_item_cache(id, membership_id, query_id, provider, item_kind, item_key,
			 title, state, url, assignee, labels, label_colors, repo, updated_at, fetched_at,
			 checks, mergeable, item_type, can_comment, comments, observed_at,
			 checks_at, checks_head, mergeable_at, mergeable_head, head_seen, head_seen_at, labels_at)
			 VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			w.ID, membershipID, w.QueryID, w.Provider, w.Kind, w.Key, w.Title, w.State,
			w.URL, w.Assignee, w.Labels, w.LabelColors, w.Repo, w.UpdatedAt, w.FetchedAt,
			w.Checks, w.Mergeable, w.ItemType, b2i(w.CanComment), w.Comments, w.ObservedAt,
			w.ChecksAt, w.ChecksHead, w.MergeableAt, w.MergeableHead, w.HeadSeen, w.HeadSeenAt, w.LabelsAt); err != nil {
			return nil, err
		}
	}
	if stamp != "" {
		for _, qid := range queryIDs {
			// The rows are this batch's; the fetch record is too unless a later refresh already
			// wrote its own (a newer failure stays shown over an older refresh's rows).
			q, args := `UPDATE work_item_query SET batch_at=? WHERE id=? AND membership_id=?`, []any{stamp, qid, membershipID}
			if f, ok := b.Fetch[qid]; ok && stamp >= attempt[qid] {
				q = `UPDATE work_item_query SET batch_at=?, match_total=?, attempt_at=?, fetched_at=?, last_error='' WHERE id=? AND membership_id=?`
				args = []any{stamp, f.MatchTotal, stamp, f.FetchedAt, qid, membershipID}
			} else if ok {
				// A later refresh's record stays; the total goes with the rows it counts.
				q = `UPDATE work_item_query SET batch_at=?, match_total=? WHERE id=? AND membership_id=?`
				args = []any{stamp, f.MatchTotal, qid, membershipID}
			}
			if _, err := tx.ExecContext(ctx, q, args...); err != nil {
				return nil, err
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return queryIDs, nil
}

func (s *SQL) RecordWorkItemFetchFailures(ctx context.Context, membershipID string, batchAt time.Time, fails []WorkItemFetchFailure) error {
	if len(fails) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if ok, err := lockWorkItems(ctx, tx, membershipID); err != nil || !ok {
		return err
	}
	stamp := ""
	if !batchAt.IsZero() {
		stamp = LiveTS(batchAt)
	}
	for _, f := range fails {
		var batch, att string
		err := tx.QueryRowContext(ctx,
			`SELECT batch_at, attempt_at FROM work_item_query WHERE id=? AND membership_id=?`, f.QueryID, membershipID).Scan(&batch, &att)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		if stamp != "" && (stamp < batch || stamp < att) {
			continue
		}
		// The cache rows before the query row: the order DeleteWorkItemQuery takes them in.
		if f.WithdrawCanComment {
			if _, err := tx.ExecContext(ctx,
				`UPDATE work_item_cache SET can_comment=0 WHERE membership_id=? AND query_id=? AND can_comment<>0`, membershipID, f.QueryID); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE work_item_query SET attempt_at=?, fetched_at=CASE WHEN ?='' THEN fetched_at ELSE ? END, last_error=?
			 WHERE id=? AND membership_id=?`,
			stamp, f.FetchedAt, f.FetchedAt, f.Message, f.QueryID, membershipID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// replaceWorkItemsTestHook runs between replaceWorkItems' read of the newer rows and its delete.
// Tests use it to land a concurrent live write exactly there.
var replaceWorkItemsTestHook func(tx *sqlTx)

// lockWorkItems serialises the writers of a membership's work item cache: the list refresh, the
// live read and the comment-generation bump. Lock order, shared with deleteMembershipTx: the
// membership row, then the generation row (created at 0 when absent), then the cache rows.
// It reports false, having touched nothing, when the membership is gone. Locking only the
// generation row let a writer that waited on it while the delete removed it insert the row again
// after the delete committed, a stray row for a deleted membership.
// Without the generation lock, on Postgres (READ COMMITTED) a live write committed between a
// refresh's read of the newer rows and its delete is deleted and re-inserted with the older value,
// and one that starts during the delete waits on the old row ids and then misses the new ones.
func lockWorkItems(ctx context.Context, tx *sqlTx, membershipID string) (bool, error) {
	res, err := tx.ExecContext(ctx, `UPDATE membership SET status=status WHERE id=?`, membershipID)
	if err != nil {
		return false, err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return false, err
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO work_item_comment_gen(membership_id, gen) VALUES(?, 0) ON CONFLICT(membership_id) DO NOTHING`,
		membershipID); err != nil {
		return false, err
	}
	_, err = tx.ExecContext(ctx, `UPDATE work_item_comment_gen SET gen=gen WHERE membership_id=?`, membershipID)
	return err == nil, err
}

type workItemIdent struct{ provider, key, url string }

func isForgeRow(provider string) bool { return provider == "gitlab" || provider == "gitea" }

// hasLiveRead reports whether a panel's live read is written into rows like w (UpdateWorkItemsLive):
// pull requests, and every GitLab or Gitea / Forgejo item.
func hasLiveRead(w WorkItem) bool { return w.Kind == "pr" || isForgeRow(w.Provider) }

// liveIdent names an item across spellings of its repository: GitHub and Bitbucket compare
// repository names without case, and UpdateWorkItemsLive matches item_key the same way. A GitLab
// or Gitea / Forgejo key names its server by host only, so there the page is part of the name: a
// row left by the host's previous connection is another server's item.
func liveIdent(w WorkItem) workItemIdent {
	id := workItemIdent{provider: w.Provider, key: strings.ToLower(w.Key)}
	if isForgeRow(w.Provider) {
		id.url = w.URL
	}
	return id
}

// newerPR is, for one pull request, the newest stored value of each independently stamped column
// group among the rows later than a refresh's read, and the row that saw the newest head.
type newerPR struct {
	meta, labels, checks, mergeable, seen WorkItem
	hasMeta, hasLabels                    bool
	hasChecks, hasMergeable, hasSeen      bool
	// rows is every later row of the pull request, for choosing the CI of one head across queries.
	rows []WorkItem
}

// ciOfHead picks, across the later rows of a pull request, the stored checks and mergeability that
// belong to head, each column on its own: the newest by its stamp among the rows whose value was
// read for that head (or for an unknown one, which is compatible). ok is false when no row holds
// any, and the caller falls back to the row that saw the head.
func (n newerPR) ciOfHead(head string) (checks, mergeable WorkItem, hasChecks, hasMergeable bool) {
	for _, r := range n.rows {
		if (r.ChecksHead == head || r.ChecksHead == "") && (!hasChecks || r.ChecksAt > checks.ChecksAt) {
			checks, hasChecks = r, true
		}
		if (r.MergeableHead == head || r.MergeableHead == "") && (!hasMergeable || r.MergeableAt > mergeable.MergeableAt) {
			mergeable, hasMergeable = r, true
		}
	}
	return
}

// carryOver replaces the columns of w, a row about to be stored from a refresh, with the stored
// ones that were read later. Title, state and labels are ordered by observed_at; Checks and
// Mergeable each by their own stamp, so a live read that kept them (and did not re-stamp them)
// cannot outrank a refresh that read them.
//
// The head order is separate from the value stamps: when a read after this refresh saw another
// known head than the one this refresh read CI for, that CI describes a commit the pull request no
// longer has, so the refresh stores the CI that row holds (whatever its stamp) instead of its own.
// Either head unknown does not suppress. The newest known head seen carries over either way.
func (n newerPR) carryOver(w *WorkItem) {
	if n.hasMeta && n.meta.ObservedAt > w.ObservedAt {
		w.Title, w.State, w.ObservedAt = n.meta.Title, n.meta.State, n.meta.ObservedAt
	}
	if n.hasLabels && n.labels.LabelsAt > w.LabelsAt {
		w.Labels, w.LabelColors, w.LabelsAt = n.labels.Labels, n.labels.LabelColors, n.labels.LabelsAt
	}
	if n.hasSeen && n.seen.HeadSeenAt > w.HeadSeenAt {
		stale := w.HeadSeen != "" && w.HeadSeen != n.seen.HeadSeen
		w.HeadSeen, w.HeadSeenAt = n.seen.HeadSeen, n.seen.HeadSeenAt
		if stale {
			c, m, hc, hm := n.ciOfHead(n.seen.HeadSeen)
			if !hc {
				c = n.seen
			}
			if !hm {
				m = n.seen
			}
			w.Checks, w.ChecksAt, w.ChecksHead = c.Checks, c.ChecksAt, c.ChecksHead
			w.Mergeable, w.MergeableAt, w.MergeableHead = m.Mergeable, m.MergeableAt, m.MergeableHead
			return
		}
	}
	if n.hasChecks && n.checks.ChecksAt > w.ChecksAt {
		w.Checks, w.ChecksAt, w.ChecksHead = n.checks.Checks, n.checks.ChecksAt, n.checks.ChecksHead
	}
	if n.hasMergeable && n.mergeable.MergeableAt > w.MergeableAt {
		w.Mergeable, w.MergeableAt, w.MergeableHead = n.mergeable.Mergeable, n.mergeable.MergeableAt, n.mergeable.MergeableHead
	}
}

// newerObservedRows returns, per pull request among items, the newest stored value of each column
// group (see newerPR) that is later than the earliest ReadAt of the batch, whoever wrote it: a live
// read, or a refresh that asked the provider after this one did and committed first. Rows of every
// query count: the panel writes all rows of a pull request, and a query that was not refreshed may
// hold the only copy left. The caller still compares each item's own stamps.
func newerObservedRows(ctx context.Context, tx *sqlTx, membershipID string, items []WorkItem) (map[workItemIdent]newerPR, error) {
	var floor time.Time
	for _, w := range items {
		if hasLiveRead(w) && !w.ReadAt.IsZero() && (floor.IsZero() || w.ReadAt.Before(floor)) {
			floor = w.ReadAt
		}
	}
	if floor.IsZero() {
		return nil, nil
	}
	fl := LiveTS(floor)
	rows, err := tx.QueryContext(ctx,
		`SELECT provider, item_key, url, title, state, labels, label_colors, checks, mergeable, observed_at,
		 checks_at, checks_head, mergeable_at, mergeable_head, head_seen, head_seen_at, labels_at
		 FROM work_item_cache WHERE membership_id=? AND (item_kind='pr' OR provider IN ('gitlab','gitea'))
		 AND (observed_at > ? OR checks_at > ? OR mergeable_at > ? OR head_seen_at > ? OR labels_at > ?)`,
		membershipID, fl, fl, fl, fl, fl)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[workItemIdent]newerPR{}
	for rows.Next() {
		var w WorkItem
		if err := rows.Scan(&w.Provider, &w.Key, &w.URL, &w.Title, &w.State, &w.Labels, &w.LabelColors,
			&w.Checks, &w.Mergeable, &w.ObservedAt, &w.ChecksAt, &w.ChecksHead, &w.MergeableAt, &w.MergeableHead, &w.HeadSeen, &w.HeadSeenAt, &w.LabelsAt); err != nil {
			return nil, err
		}
		id := liveIdent(w)
		n := out[id]
		n.rows = append(n.rows, w)
		if w.ObservedAt > fl && (!n.hasMeta || w.ObservedAt > n.meta.ObservedAt) {
			n.meta, n.hasMeta = w, true
		}
		if w.LabelsAt > fl && (!n.hasLabels || w.LabelsAt > n.labels.LabelsAt) {
			n.labels, n.hasLabels = w, true
		}
		if w.ChecksAt > fl && (!n.hasChecks || w.ChecksAt > n.checks.ChecksAt) {
			n.checks, n.hasChecks = w, true
		}
		if w.MergeableAt > fl && (!n.hasMergeable || w.MergeableAt > n.mergeable.MergeableAt) {
			n.mergeable, n.hasMergeable = w, true
		}
		if w.HeadSeen != "" && w.HeadSeenAt > fl && (!n.hasSeen || w.HeadSeenAt > n.seen.HeadSeenAt) {
			n.seen, n.hasSeen = w, true
		}
		out[id] = n
	}
	return out, rows.Err()
}

// storedChecksLines returns, per GitHub pull request among items, the CI lines its rows hold now,
// for latestChecks. Only GitHub's panel stores a marked line, so nothing else is read.
func storedChecksLines(ctx context.Context, tx *sqlTx, membershipID string, items []WorkItem) (map[workItemIdent][]checksLine, error) {
	want := map[workItemIdent]bool{}
	for _, w := range items {
		if w.Provider == "github" && w.Kind == "pr" && w.CIHead != "" {
			want[liveIdent(w)] = true
		}
	}
	if len(want) == 0 {
		return nil, nil
	}
	rows, err := tx.QueryContext(ctx,
		`SELECT item_key, checks, checks_at, checks_head FROM work_item_cache
		 WHERE membership_id=? AND provider='github' AND item_kind='pr' AND checks_head<>''`, membershipID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[workItemIdent][]checksLine{}
	for rows.Next() {
		var key string
		var l checksLine
		if err := rows.Scan(&key, &l.checks, &l.at, &l.head); err != nil {
			return nil, err
		}
		if id := liveIdent(WorkItem{Provider: "github", Key: key}); want[id] {
			out[id] = append(out[id], l)
		}
	}
	return out, rows.Err()
}

func (s *SQL) UpdateWorkItemsLive(ctx context.Context, membershipID, provider, key string, live WorkItemLive, readAt time.Time) (int64, error) {
	ts := LiveTS(readAt)
	head := CIHeadKey(live.Head)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if ok, err := lockWorkItems(ctx, tx, membershipID); err != nil || !ok {
		return 0, err
	}
	type stored struct {
		id                                     string
		observed, checks, checksAt, checksHead string
		mergeable, mergeableAt, mergeableHead  string
		seen, seenAt, labelsAt                 string
	}
	query := `SELECT id, observed_at, checks, checks_at, checks_head, mergeable, mergeable_at, mergeable_head, head_seen, head_seen_at, labels_at
		 FROM work_item_cache WHERE membership_id=? AND provider=? AND LOWER(item_key)=LOWER(?)
		 AND (item_kind='pr' OR provider IN ('gitlab','gitea'))`
	args := []any{membershipID, provider, key}
	if live.URL != "" {
		query += ` AND url=?`
		args = append(args, live.URL)
	}
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return 0, err
	}
	var found []stored
	for rows.Next() {
		var r stored
		if err := rows.Scan(&r.id, &r.observed, &r.checks, &r.checksAt, &r.checksHead,
			&r.mergeable, &r.mergeableAt, &r.mergeableHead, &r.seen, &r.seenAt, &r.labelsAt); err != nil {
			rows.Close()
			return 0, err
		}
		found = append(found, r)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, err
	}
	rows.Close()

	// settle decides one CI column: what to store, the stamp and head that go with it, and whether
	// anything changed. A later stamp than this read is never touched, whatever order the writes
	// land in. Clearing a value of another head leaves it with no stamp: "not read" is not a read, so
	// any read of the new head replaces it in either order of arrival, and no choice among rows (the
	// stale-refresh carry-over) can prefer it to a value some row did confirm.
	settle := func(cur, curAt, curHead, read string, keep bool) (val, at, hd string, changed bool) {
		if curAt >= ts {
			return cur, curAt, curHead, false
		}
		switch {
		case !keep:
			return read, ts, head, true
		case curHead != "" && head != "" && curHead != head && cur != "":
			return "", "", head, true
		}
		return cur, curAt, curHead, false
	}
	// The head order is the pull request's, not a row's: the newest known head seen on any of its
	// rows decides for all of them, or a late read would refresh the rows of the query that happened
	// not to see the newer head.
	var gSeen, gSeenAt string
	for _, r := range found {
		if r.seen != "" && r.seenAt > gSeenAt {
			gSeen, gSeenAt = r.seen, r.seenAt
		}
	}
	old := head != "" && gSeen != "" && gSeenAt > ts && gSeen != head
	written := live.Checks
	if live.PanelChecks {
		written = markPanelChecks(written)
	}
	// Decided once for the pull request, from the line read last on any of its rows.
	lines := make([]checksLine, 0, len(found))
	for _, r := range found {
		lines = append(lines, checksLine{r.checks, r.checksAt, r.checksHead})
	}
	panelLine := latestChecks(lines, head)
	// Only for an open pull request: a panel's read of a merged or closed one carries the same head
	// and no CI, which must clear the row.
	open := live.State == "open" || live.State == "in_progress"
	keepPanel := open && !live.PanelChecks && !live.KeepChecks && keepsPanelChecks(panelLine.checks, written)
	var n int64
	for _, r := range found {
		meta := r.observed < ts
		// A read that saw an older head than one seen after it describes a commit the pull request
		// no longer has: it writes no CI, whatever the stamps of the stored values say.
		checks, checksAt, checksHead, cc := r.checks, r.checksAt, r.checksHead, false
		merge, mergeAt, mergeHead, mc := r.mergeable, r.mergeableAt, r.mergeableHead, false
		if !old {
			if keepPanel && r.checksHead != head && r.checksAt < ts {
				// A row without this head's line takes the panel's, not the shorter read, which would
				// become the line read last and end the keeping for every row.
				checks, checksAt, checksHead, cc = panelLine.checks, panelLine.at, head, true
			} else {
				checks, checksAt, checksHead, cc = settle(r.checks, r.checksAt, r.checksHead, written, live.KeepChecks || keepPanel)
			}
			merge, mergeAt, mergeHead, mc = settle(r.mergeable, r.mergeableAt, r.mergeableHead, live.Mergeable, live.KeepMergeable)
		}
		seen, seenAt, sc := r.seen, r.seenAt, false
		if head != "" && ts > r.seenAt {
			seen, seenAt, sc = head, ts, true
		}
		// Labels are ordered by their own stamp: a read that does not see them (KeepLabels) writes
		// the title and state and leaves labels and their stamp, so it cannot keep a read that did
		// see them, in either order of arrival, from landing.
		lab := !live.KeepLabels && r.labelsAt < ts
		if !meta && !lab && !cc && !mc && !sc {
			continue
		}
		if meta {
			if _, err := tx.ExecContext(ctx,
				`UPDATE work_item_cache SET title=?, state=?, observed_at=? WHERE id=?`,
				live.Title, live.State, ts, r.id); err != nil {
				return 0, err
			}
		}
		if lab {
			if _, err := tx.ExecContext(ctx,
				`UPDATE work_item_cache SET labels=?, label_colors=?, labels_at=? WHERE id=?`,
				live.Labels, live.LabelColors, ts, r.id); err != nil {
				return 0, err
			}
		}
		if cc || mc || sc {
			if _, err := tx.ExecContext(ctx,
				`UPDATE work_item_cache SET checks=?, checks_at=?, checks_head=?, mergeable=?, mergeable_at=?, mergeable_head=?,
				 head_seen=?, head_seen_at=? WHERE id=?`,
				checks, checksAt, checksHead, merge, mergeAt, mergeHead, seen, seenAt, r.id); err != nil {
				return 0, err
			}
		}
		n++
	}
	return n, tx.Commit()
}

func (s *SQL) ClearWorkItemCanComment(ctx context.Context, membershipID string, queryIDs []string) error {
	if len(queryIDs) == 0 {
		_, err := s.db.ExecContext(ctx,
			`UPDATE work_item_cache SET can_comment=0 WHERE membership_id=? AND can_comment<>0`, membershipID)
		return err
	}
	for _, qid := range queryIDs {
		if _, err := s.db.ExecContext(ctx,
			`UPDATE work_item_cache SET can_comment=0 WHERE membership_id=? AND query_id=? AND can_comment<>0`,
			membershipID, qid); err != nil {
			return err
		}
	}
	return nil
}

func (s *SQL) ListWorkItemSessions(ctx context.Context, membershipID string) ([]WorkItemSession, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, membership_id, provider, item_key, session_name, repo, branch, created_at, item_url
		 FROM work_item_session WHERE membership_id=? ORDER BY created_at DESC`, membershipID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []WorkItemSession
	for rows.Next() {
		var s WorkItemSession
		if err := rows.Scan(&s.ID, &s.MembershipID, &s.Provider, &s.ItemKey,
			&s.SessionName, &s.Repo, &s.Branch, &s.CreatedAt, &s.ItemURL); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func (s *SQL) CreateWorkItemSession(ctx context.Context, w WorkItemSession) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO work_item_session(id, membership_id, provider, item_key, session_name,
		 repo, branch, created_at, item_url) VALUES(?,?,?,?,?,?,?,?,?)`,
		w.ID, w.MembershipID, w.Provider, w.ItemKey, w.SessionName, w.Repo, w.Branch, w.CreatedAt, w.ItemURL)
	return err
}

func (s *SQL) DeleteWorkItemSession(ctx context.Context, id, membershipID string) error {
	_, err := s.db.ExecContext(ctx,
		`DELETE FROM work_item_session WHERE id=? AND membership_id=?`, id, membershipID)
	return err
}
