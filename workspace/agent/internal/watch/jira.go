package watch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

// The Jira source of ADR 0133 §9 ("Trackers"): a session waits for a Jira ticket to change status,
// to reach a status or a status category, or to be resolved, instead of re-reading it on a timer.
//
// Subject: jira:<site host>/<KEY>, with /category/<new|indeterminate|done> or /status/<status id>
// when the watch names a target. The target is part of the subject, so a watch for "done" and one
// for any change are read apart and never lend each other versions.
//
// Reads go through the member's own Jira connection (the one the jira wrapper uses, OAuth renewal
// included); this package only gets the Get function. One read is one REST request for a handful
// of fields, about every two minutes per subject, and the source never re-sends one itself: the
// engine's backoff is the retry, so every request is counted against the budget before it leaves.

// Event types of the Jira source.
const (
	EventJiraStatusChanged = "jira.status.changed"
	EventJiraResolved      = "jira.resolved"
)

// JiraKind is the source name.
const JiraKind = "jira"

var jiraTypes = []string{EventJiraStatusChanged, EventJiraResolved}

const (
	// jiraPollAfter: a ticket changes on a human's time scale, and every read counts against the
	// site's rate limit (Jira has no conditional GET).
	jiraPollAfter = 2 * time.Minute
	// jiraMinPoll bounds the reads of one subject when watches join it one after another.
	jiraMinPoll = time.Minute
	// jiraLimitWait is the wait after a 429 that names none; jiraLimitMin is the least wait.
	jiraLimitWait = 2 * time.Minute
	jiraLimitMin  = 30 * time.Second
	// jiraMaxSubscriptions bounds the live Jira watches of a workspace: 20 subjects are about 600
	// reads an hour.
	jiraMaxSubscriptions = 20
	// jiraTargetMax bounds a status name given as a target.
	jiraTargetMax = 60
	// jiraPerMinute is ADR 0133 rule 6.2's budget for a provider without a stated hourly limit,
	// per connection: reads and Resolves together.
	jiraPerMinute = 30
)

// ErrJiraNotConnected is what Jira.Get answers when the member has no Jira connection.
var ErrJiraNotConnected = errors.New("jira is not connected")

// JiraAnswer is one answer to Jira.Get.
type JiraAnswer struct {
	// Host is the site the request went to, lower case.
	Host   string
	Body   []byte
	Status int
	// RetryAfter is the wait a 429 named, 0 when none.
	RetryAfter time.Duration
	// Sent counts the requests that left (2 when a rejected token was renewed and the read made
	// again).
	Sent int
	// seq is the read's place in this process's order of reads (read sets it; one runs at a time).
	seq uint64
}

// Jira status categories by their keys, the only category words that may reach a summary.
var jiraCategories = map[string]bool{"new": true, "indeterminate": true, "done": true}

const jiraKeyPat = `[A-Z][A-Z0-9_]*-[1-9][0-9]{0,9}`

var (
	jiraRefRE      = regexp.MustCompile(`^([A-Za-z][A-Za-z0-9_]*-[1-9][0-9]{0,9})(?::(.*))?$`)
	jiraURLRE      = regexp.MustCompile(`^https://([A-Za-z0-9.-]+(?::[0-9]{1,5})?)/browse/([A-Za-z][A-Za-z0-9_]*-[1-9][0-9]{0,9})/?(?:[?#].*)?$`)
	jiraKeyRE      = regexp.MustCompile(`^` + jiraKeyPat + `$`)
	jiraHostRE     = regexp.MustCompile(`^[a-z0-9.-]+(?::[0-9]{1,5})?$`)
	jiraProjRE     = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)
	jiraStatusIDRE = regexp.MustCompile(`^[0-9]{1,20}$`)
	jiraSubjRE     = regexp.MustCompile(`^jira:([a-z0-9.-]+(?::[0-9]{1,5})?)/(` + jiraKeyPat + `)(?:/(category|status)/([a-z0-9]{1,20}))?$`)
)

// JiraKindFor is the source a watch left at the github default belongs to when it asks for Jira
// types: a Jira key never names a pull request, so the types decide. "" otherwise.
func JiraKindFor(types []string) string {
	for _, t := range types {
		if strings.HasPrefix(strings.TrimSpace(t), "jira.") {
			return JiraKind
		}
	}
	return ""
}

// Jira watches Jira tickets.
type Jira struct {
	// Get reads one REST path ("/rest/api/3/…") of the member's Jira site with their connection,
	// renewing an expired OAuth token, in one attempt that ctx cuts. err is set only when no
	// answer was had (ErrJiraNotConnected when there is no connection); its text must carry no
	// credential or internal address.
	Get func(ctx context.Context, path string) (JiraAnswer, error)
	Now func() time.Time

	mu          sync.Mutex
	limitUntil  time.Time // a 429 holds every read of the connection until then
	windowStart time.Time
	spent       int           // requests in the current minute, a read's possible renewal included
	inflight    int           // requests the running read reserved and has not given back
	running     chan struct{} // set while a Get runs, perhaps detached from a caller that gave up on it; closed when it ends
	reads       uint64        // reads started; the last one's number (JiraAnswer.seq)
}

func (j *Jira) Kind() string    { return JiraKind }
func (j *Jira) Types() []string { return append([]string(nil), jiraTypes...) }

// MaxSubscriptions implements SourceLimiter.
func (j *Jira) MaxSubscriptions() int { return jiraMaxSubscriptions }

// MinPollInterval implements MinIntervaler.
func (j *Jira) MinPollInterval() time.Duration { return jiraMinPoll }

// Stale implements StaleJudge. A read proves it observed an older ticket than the watch's own
// Resolve only when both orders agree: it was numbered before that Resolve (Seq: Jira runs one
// read at a time), and its `updated` is before the Resolve answer's. Neither is proof alone. A
// Resolve sent later can still get a lagging answer, older than the read; and `updated` is Jira's
// clock, which can step back. A target or a resolution that did not hold in that Resolve answer
// had then ended before the watch was made. A status move is left to Occurred, and an unknown,
// equal or reversed order, or an unknown field, proves nothing.
func (*Jira) Stale(ev Event, raw, seed json.RawMessage) bool {
	var cur jiraCursor
	var s jiraSeed
	if json.Unmarshal(raw, &cur) != nil || cur.Last == nil || json.Unmarshal(seed, &s) != nil || s.Ticket.StatusID == "" {
		return false
	}
	if cur.Last.Seq == 0 || s.Ticket.Seq == 0 || cur.Last.Seq >= s.Ticket.Seq || !jiraBefore(cur.Last.Updated, s.Ticket.Updated) {
		return false
	}
	t := s.Ticket
	switch ev.Type {
	case EventJiraResolved:
		return !t.ResolutionUnread && !t.Resolved
	case EventJiraStatusChanged:
		m := jiraSubjRE.FindStringSubmatch(string(ev.Subject))
		if m == nil {
			return false
		}
		switch m[3] {
		case "category":
			return t.Category != "" && t.Category != m[4]
		case "status":
			return t.StatusID != m[4]
		}
	}
	return false
}

func (j *Jira) clock() time.Time {
	if j.Now != nil {
		return j.Now()
	}
	return time.Now()
}

// errJiraBudget is what a Resolve meets when the connection's reads are held back.
var errJiraBudget = errors.New("jira reads are held back by a rate limit or the watch budget; try again in a few minutes")

// errJiraBusy: the previous read has not finished. It is cut from its caller at the deadline but
// still runs (a token renewal is waited out, not abandoned), and a second one would only queue
// behind it. A poll meets it at once: the engine polls every source in one serial tick, so waiting
// here would hold the others. A Resolve waits within its own deadline instead.
var errJiraBusy = errors.New("the previous Jira read has not finished yet")

// read is one Get within the connection's budget: jiraPerMinute requests a minute, and after a
// 429 no request at all until the wait Jira named (at least jiraLimitMin), or jiraLimitWait. Both
// answer ErrRateLimited, which the engine waits out. A read reserves two requests before it
// leaves, because a 401 makes the Get renew the token and ask again, and gives back what it did
// not send: so the second request never runs past the budget. One Get runs at a time; wait says
// whether to wait for a running one (within ctx) or fail with errJiraBusy. The call returns when
// ctx ends, so a slow Jira holds neither the engine's tick nor a watch call past its deadline; the
// Get finishes on its own and still records its 429.
func (j *Jira) read(ctx context.Context, path string, wait bool) (JiraAnswer, error) {
	const reserve = 2
	var done chan struct{}
	var seq uint64
	for done == nil {
		now := j.clock()
		j.mu.Lock()
		if now.Before(j.limitUntil) {
			until := j.limitUntil
			j.mu.Unlock()
			return JiraAnswer{}, &ErrRateLimited{Until: until}
		}
		j.rollLocked(now)
		if j.spent+reserve > jiraPerMinute {
			until := j.windowStart.Add(time.Minute)
			j.mu.Unlock()
			return JiraAnswer{}, &ErrRateLimited{Until: until}
		}
		if r := j.running; r != nil {
			j.mu.Unlock()
			if !wait {
				return JiraAnswer{}, errJiraBusy
			}
			select {
			case <-r:
				continue
			case <-ctx.Done():
				return JiraAnswer{}, ctx.Err()
			}
		}
		j.spent += reserve
		j.inflight = reserve
		done = make(chan struct{})
		j.running = done
		j.reads++
		seq = j.reads
		j.mu.Unlock()
	}

	type answer struct {
		a   JiraAnswer
		err error
	}
	out := make(chan answer, 1)
	go func() {
		a, err := j.Get(ctx, path)
		j.mu.Lock()
		// Its requests may have left in a minute no call has opened yet: open it now, while they
		// are still in inflight, so that minute counts them.
		j.rollLocked(j.clock())
		j.running = nil
		close(done)
		j.spent = max(j.spent-(reserve-min(max(a.Sent, 0), reserve)), 0)
		j.inflight = 0
		if err == nil && a.Status == http.StatusTooManyRequests {
			wait := a.RetryAfter
			if wait <= 0 {
				wait = jiraLimitWait
			}
			wait = max(wait, jiraLimitMin)
			if u := j.clock().Add(wait); u.After(j.limitUntil) {
				j.limitUntil = u
			}
		}
		j.mu.Unlock()
		out <- answer{a, err}
	}()
	select {
	case r := <-out:
		r.a.seq = seq
		return r.a, r.err
	case <-ctx.Done():
		return JiraAnswer{}, ctx.Err()
	}
}

// rollLocked starts a new minute when the current one is over. A running read may send in the new
// minute what it reserved in the old one: it counts in both, so no minute sends more than the
// budget.
func (j *Jira) rollLocked(now time.Time) {
	if now.Sub(j.windowStart) >= time.Minute {
		j.windowStart, j.spent = now, j.inflight
	}
}

// limitErr is the wait a 429 recorded, as the engine's ErrRateLimited.
func (j *Jira) limitErr() error {
	j.mu.Lock()
	defer j.mu.Unlock()
	until := j.limitUntil
	if !until.After(j.clock()) {
		until = j.clock().Add(jiraLimitMin)
	}
	return &ErrRateLimited{Until: until}
}

// jiraRef is a parsed reference.
type jiraRef struct {
	key    string
	host   string // from a browse URL, "" for a bare key
	target string // "" for any status change; a category key or a status name otherwise
}

const jiraRefHelp = "give a Jira ticket as PROJ-12 or its https://<site>/browse/PROJ-12 URL; " +
	"to wait for a status, add it after a colon: PROJ-12:done (a status category: new, indeterminate or done) or PROJ-12:In Review (a status name of its workflow)"

func parseJiraRef(ref string) (jiraRef, error) {
	ref = strings.TrimSpace(ref)
	var r jiraRef
	if m := jiraURLRE.FindStringSubmatch(ref); m != nil {
		r.host, r.key = strings.ToLower(m[1]), strings.ToUpper(m[2])
	} else if m := jiraRefRE.FindStringSubmatch(ref); m != nil {
		r.key, r.target = strings.ToUpper(m[1]), strings.TrimSpace(m[2])
		if strings.Contains(ref, ":") && r.target == "" {
			return jiraRef{}, &ErrRefused{jiraRefHelp}
		}
	} else {
		return jiraRef{}, &ErrRefused{jiraRefHelp}
	}
	if !jiraKeyRE.MatchString(r.key) {
		return jiraRef{}, &ErrRefused{jiraRefHelp}
	}
	if r.target != "" {
		if len([]rune(r.target)) > jiraTargetMax || strings.ContainsFunc(r.target, func(c rune) bool {
			return unicode.IsControl(c) || c == ' ' || c == ' '
		}) {
			return jiraRef{}, &ErrRefused{fmt.Sprintf("a status target is at most %d characters of plain text", jiraTargetMax)}
		}
		if k := strings.ToLower(r.target); jiraCategories[k] {
			r.target = k
		}
	}
	return r, nil
}

func jiraIssuePath(key string) string {
	return "/rest/api/3/issue/" + key + "?fields=status,resolution,resolutiondate,statuscategorychangedate,updated,project,issuetype"
}

// jiraStatus is a status as Jira gives it.
type jiraStatus struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	StatusCategory struct {
		Key string `json:"key"`
	} `json:"statusCategory"`
}

// jiraIssue is the part of GET /rest/api/3/issue/{key} this source reads.
type jiraIssue struct {
	Key    string `json:"key"`
	Fields struct {
		Status *jiraStatus `json:"status"`
		// Resolution is kept raw: an answer without the field says nothing, null says unresolved.
		Resolution     json.RawMessage `json:"resolution"`
		ResolutionDate string          `json:"resolutiondate"`
		// CategoryChanged is when the ticket last entered its current status category.
		CategoryChanged string `json:"statuscategorychangedate"`
		Updated         string `json:"updated"`
		Project         struct {
			Key string `json:"key"`
		} `json:"project"`
		IssueType struct {
			ID string `json:"id"`
		} `json:"issuetype"`
	} `json:"fields"`
}

// jiraTicket is what the cursor keeps of one answer.
type jiraTicket struct {
	StatusID        string `json:"status_id"`
	StatusName      string `json:"status_name,omitempty"`
	Category        string `json:"category,omitempty"`
	CategoryChanged string `json:"category_changed,omitempty"`
	Resolution      string `json:"resolution,omitempty"`
	Resolved        bool   `json:"resolved,omitempty"`
	ResolutionDate  string `json:"resolution_date,omitempty"`
	Updated         string `json:"updated,omitempty"`
	// ResolutionUnread: the answer had no resolution field. Category "" is likewise unread.
	ResolutionUnread bool `json:"resolution_unread,omitempty"`
	// Seq is the answer's place in this process's order of reads (JiraAnswer.seq); 0 = unknown.
	// The count starts again with the process: an answer kept from before a restart may seem
	// newer than one read since, which only keeps Stale from answering true.
	Seq uint64 `json:"seq,omitempty"`
}

func (is jiraIssue) ticket() (jiraTicket, error) {
	f := is.Fields
	if f.Status == nil || f.Status.ID == "" {
		return jiraTicket{}, errors.New("jira answered without the ticket's status")
	}
	t := jiraTicket{StatusID: f.Status.ID, StatusName: f.Status.Name, CategoryChanged: f.CategoryChanged,
		ResolutionDate: f.ResolutionDate, Updated: f.Updated}
	if k := strings.ToLower(f.Status.StatusCategory.Key); jiraCategories[k] {
		t.Category = k
	}
	switch r := strings.TrimSpace(string(f.Resolution)); r {
	case "":
		t.ResolutionUnread = true
	case "null":
	default:
		var res struct {
			Name string `json:"name"`
		}
		if json.Unmarshal(f.Resolution, &res) != nil {
			t.ResolutionUnread = true
		} else {
			t.Resolved, t.Resolution = true, res.Name
		}
	}
	return t, nil
}

// fill takes from the previous answer what this one did not carry, so a field missing from one
// answer is not read as a change.
func (t *jiraTicket) fill(p *jiraTicket) {
	if p == nil {
		return
	}
	if t.Category == "" && t.StatusID == p.StatusID {
		t.Category = p.Category // a status keeps its category; a new status's is unknown
	}
	if t.ResolutionUnread {
		t.Resolved, t.Resolution, t.ResolutionDate, t.ResolutionUnread = p.Resolved, p.Resolution, p.ResolutionDate, p.ResolutionUnread
	}
}

// JiraCloudHost reports whether host (lower case, with an optional port) is a Jira Cloud site's.
// Only such a site gets the status hint: a self-hosted Jira has no public status page, and a site
// under any other name may be one. The jira wrapper (workspace/jira-auth-wrapper.sh) applies the
// same rule in shell.
func JiraCloudHost(host string) bool {
	return strings.HasSuffix(strings.TrimSuffix(host, ":443"), ".atlassian.net")
}

// jiraOutageHint is outageHint for an answer of the site host.
func jiraOutageHint(host string, status int) string {
	if !JiraCloudHost(host) {
		return ""
	}
	return outageHint("jira", status)
}

func (j *Jira) Resolve(ctx context.Context, ref, _ string) (Resolved, error) {
	r, err := parseJiraRef(ref)
	if err != nil {
		return Resolved{}, err
	}
	a, err := j.read(ctx, jiraIssuePath(r.key), true)
	host, body, status := a.Host, a.Body, a.Status
	if errors.Is(err, ErrJiraNotConnected) {
		return Resolved{}, &ErrRefused{"Jira is not connected: connect it under Settings > Connections first"}
	}
	var rl *ErrRateLimited
	if errors.As(err, &rl) {
		return Resolved{}, errJiraBudget
	}
	if err != nil {
		return Resolved{}, err
	}
	if !jiraHostRE.MatchString(host) {
		return Resolved{}, errors.New("the Jira connection names no usable site")
	}
	if r.host != "" && r.host != host {
		return Resolved{}, &ErrRefused{"that URL is not on the Jira site your connection reads"}
	}
	switch {
	case status == http.StatusNotFound || status == http.StatusGone || status == http.StatusForbidden || status == http.StatusUnauthorized:
		return Resolved{}, &ErrRefused{r.key + " is not a ticket your Jira connection can read"}
	case status == http.StatusTooManyRequests:
		return Resolved{}, errors.New("jira rate limit reached; try again in a few minutes")
	case status != http.StatusOK:
		return Resolved{}, fmt.Errorf("jira answered %d%s", status, jiraOutageHint(host, status))
	}
	var is jiraIssue
	if err := json.Unmarshal(body, &is); err != nil {
		return Resolved{}, errors.New("jira answered with something other than a ticket")
	}
	t, err := is.ticket()
	if err != nil {
		return Resolved{}, err
	}
	t.Seq = a.seq
	key := r.key
	// A moved ticket answers under its new key.
	if k := strings.ToUpper(is.Key); jiraKeyRE.MatchString(k) {
		key = k
	}
	subject := "jira:" + host + "/" + key
	res := Resolved{URL: SafeURL("https://" + host + "/browse/" + key)}
	switch {
	case r.target == "":
	case jiraCategories[r.target]:
		subject += "/category/" + r.target
	default:
		id, err := j.statusID(ctx, host, is, r.target)
		if err != nil {
			return Resolved{}, err
		}
		subject += "/status/" + id
	}
	res.Subject = SubjectID(subject)
	// The answer goes into the subject's cursor as a read: the status it shows is the one at watch
	// time, so it is history for this watch (jiraSeed).
	res.Seed, _ = json.Marshal(jiraSeed{Ticket: t})
	return res, nil
}

// statusID finds the status a target names among the statuses of the ticket's workflow (its issue
// type's list in the project). Names are compared without case; a status id is accepted too. host
// is the site the ticket was read from: an answer from another site (the connection switched
// between the two reads) is refused, or the watch would pair one site's ticket with another's id.
func (j *Jira) statusID(ctx context.Context, host string, is jiraIssue, target string) (string, error) {
	notFound := &ErrRefused{"the ticket's workflow has no status of that name; give its exact name, or a status category: new, indeterminate or done"}
	proj := is.Fields.Project.Key
	if !jiraProjRE.MatchString(proj) {
		return "", notFound
	}
	a, err := j.read(ctx, "/rest/api/3/project/"+url.PathEscape(proj)+"/statuses", true)
	h, body, status := a.Host, a.Body, a.Status
	var rl *ErrRateLimited
	if errors.As(err, &rl) {
		return "", errJiraBudget
	}
	if err != nil {
		return "", err
	}
	if h != host {
		return "", errors.New("the Jira connection changed sites while the watch was being made; try again")
	}
	if status != http.StatusOK {
		return "", fmt.Errorf("jira answered %d%s for the project's statuses", status, jiraOutageHint(h, status))
	}
	var types []struct {
		ID       string       `json:"id"`
		Statuses []jiraStatus `json:"statuses"`
	}
	if err := json.Unmarshal(body, &types); err != nil {
		return "", errors.New("jira answered the project's statuses in an unexpected shape")
	}
	for _, ty := range types {
		if ty.ID != is.Fields.IssueType.ID {
			continue
		}
		for _, s := range ty.Statuses {
			if jiraStatusIDRE.MatchString(s.ID) && (strings.EqualFold(strings.TrimSpace(s.Name), target) || s.ID == target) {
				return s.ID, nil
			}
		}
	}
	return "", notFound
}

// jiraCursor keeps the last answer and the counts of entries the reads have seen. A version is such
// a count, never one of Jira's dates alone: a date missing from one answer must not make the same
// state look new, and a state entered again must look new even when its date is missing.
type jiraCursor struct {
	// Floor is the newest `updated` seen, by a read or a watch's Resolve: an answer older than it
	// lags and is not used.
	Floor string      `json:"floor,omitempty"`
	Last  *jiraTicket `json:"last,omitempty"`
	// StatusSince is the `updated` of the first answer that showed the current status (the read's
	// own time when that answer had none): the latest the status can have been entered. "" when
	// the status was there at the first answer, which is before every watch on the subject.
	StatusSince string `json:"status_since,omitempty"`
	// StatusMoves counts the status changes the reads saw: the version of a watch without a target.
	StatusMoves int `json:"status_moves,omitempty"`
	// Entries count the entries read into a status, a category and the resolved state. A status or
	// category entry also counts when its category's entry time moved between two answers, so a
	// target notices leaving and coming back between reads.
	StatusEntries   int `json:"status_entries,omitempty"`
	CategoryEntries int `json:"category_entries,omitempty"`
	ResolveEntries  int `json:"resolve_entries,omitempty"`
	// Category and CategoryChanged are the last known category and its entry time: an answer that
	// lacks the category leaves them and counts no category entry.
	Category        string `json:"category,omitempty"`
	CategoryChanged string `json:"category_changed,omitempty"`
}

// jiraSeed is a Resolve's answer, handed to the subject's cursor.
type jiraSeed struct {
	Ticket jiraTicket `json:"ticket"`
}

// jiraLongAgo is the Occurred of a status that was there before any watch on the subject.
var jiraLongAgo = time.Unix(0, 0).UTC()

// SeedCursor implements CursorSeeder. A Resolve's answer is a read like any other: it starts the
// cursor of a new subject, and it moves a shared one when it is newer than the cursor's last
// answer, so a status that changed before this watch was made is history for it (StatusSince is
// that answer's `updated`, before the watch), whatever the next read sees.
func (j *Jira) SeedCursor(raw, seed json.RawMessage) json.RawMessage {
	var cur jiraCursor
	var s jiraSeed
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &cur)
	}
	if json.Unmarshal(seed, &s) != nil || s.Ticket.StatusID == "" {
		return raw
	}
	switch {
	case cur.Last == nil:
		cur.observe(s.Ticket, j.clock())
	case jiraBefore(cur.Last.Updated, s.Ticket.Updated):
		cur.observe(s.Ticket, j.clock())
	case jiraBefore(cur.Floor, s.Ticket.Updated):
		cur.Floor = s.Ticket.Updated
	}
	out, _ := json.Marshal(cur)
	return out
}

// observe moves the cursor to answer t, read at now. A date that changed between two answers that
// both carry it means the state was left and entered again between the reads.
func (cur *jiraCursor) observe(t jiraTicket, now time.Time) {
	t.fill(cur.Last)
	moved := func(a, b string) bool { return a != "" && b != "" && !jiraSame(a, b) }
	first := cur.Last == nil
	if p := cur.Last; p != nil {
		if p.StatusID != t.StatusID {
			cur.StatusMoves++
			cur.StatusSince = t.Updated
			if _, ok := jiraTime(t.Updated); !ok {
				// Never left unparsable: every later read would take its own time as the move's.
				cur.StatusSince = now.UTC().Format("2006-01-02T15:04:05.000-0700")
			}
		}
		if p.StatusID != t.StatusID || moved(p.CategoryChanged, t.CategoryChanged) {
			cur.StatusEntries++
		}
		if t.Resolved && (!p.Resolved || moved(p.ResolutionDate, t.ResolutionDate)) {
			cur.ResolveEntries++
		}
	}
	if t.Category != "" {
		if !first && (cur.Category != t.Category || moved(cur.CategoryChanged, t.CategoryChanged)) {
			cur.CategoryEntries++
		}
		if cur.Category != t.Category || t.CategoryChanged != "" {
			// A new category's entry time is its own, even when this answer lacks it: the old
			// one compared with the next answer's would look like a re-entry.
			cur.CategoryChanged = t.CategoryChanged
		}
		cur.Category = t.Category
	}
	cur.Last = &t
	if cur.Floor == "" || jiraBefore(cur.Floor, t.Updated) {
		cur.Floor = t.Updated
	}
}

// errJiraBehind: the answer is older than one already seen and no answer as new is kept.
var errJiraBehind = errors.New("jira answered with an older state of the ticket than it already gave")

const goneJira = "the ticket was deleted, or it can no longer be read with your Jira connection"

func (j *Jira) Poll(ctx context.Context, subject SubjectID, raw json.RawMessage, want []string) ([]Event, json.RawMessage, Hint, error) {
	m := jiraSubjRE.FindStringSubmatch(string(subject))
	if m == nil {
		return nil, raw, Hint{}, fmt.Errorf("not a jira subject: %s", subject)
	}
	subjHost, key, targetKind, target := m[1], m[2], m[3], m[4]
	var cur jiraCursor
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &cur)
	}
	a, err := j.read(ctx, jiraIssuePath(key), false)
	if errors.Is(err, ErrJiraNotConnected) {
		return nil, raw, Hint{}, errors.New("jira is not connected; connect it under Settings > Connections")
	}
	if err != nil {
		return nil, raw, Hint{}, err
	}
	if a.Host != subjHost {
		return nil, raw, Hint{}, &ErrGone{"the Jira connection now reads another site than the one this watch was made on"}
	}
	switch status := a.Status; {
	case status == http.StatusNotFound || status == http.StatusGone:
		return nil, raw, Hint{}, &ErrGone{goneJira}
	case status == http.StatusTooManyRequests:
		return nil, raw, Hint{}, j.limitErr()
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return nil, raw, Hint{}, errors.New("jira rejected the connection (re-connect Jira under Settings > Connections)")
	case status != http.StatusOK:
		return nil, raw, Hint{}, fmt.Errorf("jira answered %d%s", status, jiraOutageHint(a.Host, status))
	}
	var is jiraIssue
	if err := json.Unmarshal(a.Body, &is); err != nil {
		return nil, raw, Hint{}, errors.New("jira answered with something other than a ticket")
	}
	t, err := is.ticket()
	if err != nil {
		return nil, raw, Hint{}, err
	}
	t.Seq = a.seq
	if cur.Floor != "" && jiraBefore(t.Updated, cur.Floor) {
		// A lagging answer changes nothing. The last answer stands only when it is not older than
		// the floor either: a later watch's Resolve may have moved the floor past it.
		if cur.Last == nil || jiraBefore(cur.Last.Updated, cur.Floor) {
			return nil, raw, Hint{}, errJiraBehind
		}
	} else {
		cur.observe(t, j.clock())
	}
	t = *cur.Last

	at := j.clock().UTC()
	ref := "Jira " + key
	category := t.Category
	if category == "" {
		category = "unknown"
	}
	statusData := DataItem{Text: "status: " + t.StatusName, Role: RoleStatus, Name: t.StatusName}
	wants := func(typ string) bool { return want == nil || selects(want, typ) }
	var events []Event
	if wants(EventJiraStatusChanged) {
		var ev *Event
		switch targetKind {
		case "":
			// A status first read before a watch was made is history for it: only a move after the
			// watch is told. The count tells a status entered again from the one told before; a move
			// away and back between two reads is not one (the guide says so).
			ev = &Event{Version: t.StatusID + "#" + strconv.Itoa(cur.StatusMoves), Occurred: jiraLongAgo, Result: "changed",
				Summary: fmt.Sprintf("%s changed status (now in the %s category).", ref, category)}
			if cur.StatusSince != "" {
				ev.Occurred = at
				if since, ok := jiraTime(cur.StatusSince); ok {
					ev.Occurred = since
				}
			}
		case "category":
			if jiraCategories[target] && t.Category == target {
				ev = &Event{Version: "e" + strconv.Itoa(cur.CategoryEntries), Result: "reached",
					Summary: fmt.Sprintf("%s reached the %s status category.", ref, target)}
			}
		case "status":
			if t.StatusID == target {
				ev = &Event{Version: "e" + strconv.Itoa(cur.StatusEntries), Result: "reached",
					Summary: fmt.Sprintf("%s reached the watched status (%s category).", ref, category)}
			}
		}
		if ev != nil {
			ev.Source, ev.Subject, ev.Type, ev.At, ev.Data, ev.Ref = JiraKind, subject, EventJiraStatusChanged, at, []DataItem{statusData}, key
			events = append(events, *ev)
		}
	}
	if wants(EventJiraResolved) && t.Resolved {
		events = append(events, Event{Source: JiraKind, Subject: subject, Type: EventJiraResolved, Version: "e" + strconv.Itoa(cur.ResolveEntries),
			Summary: ref + " was resolved.", At: at, Ref: key,
			Data: []DataItem{{Text: "resolution: " + t.Resolution, Role: RoleResolution, Name: t.Resolution}, statusData}})
	}
	out, _ := json.Marshal(cur)
	return events, out, Hint{After: jiraPollAfter}, nil
}

// jiraTime parses Jira's timestamps ("2026-12-04T10:15:30.123+0900"), and RFC 3339 for safety.
func jiraTime(s string) (time.Time, bool) {
	for _, layout := range []string{"2006-01-02T15:04:05.000-0700", "2006-01-02T15:04:05-0700", time.RFC3339Nano} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// jiraSame reports whether a and b are the same instant; a string compare when either does not parse.
func jiraSame(a, b string) bool {
	ta, ok1 := jiraTime(a)
	tb, ok2 := jiraTime(b)
	if !ok1 || !ok2 {
		return a == b
	}
	return ta.Equal(tb)
}

// jiraBefore reports whether a is before b; false when either does not parse.
func jiraBefore(a, b string) bool {
	ta, ok1 := jiraTime(a)
	tb, ok2 := jiraTime(b)
	return ok1 && ok2 && ta.Before(tb)
}
