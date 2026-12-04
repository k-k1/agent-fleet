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
// of fields, about every two minutes per subject.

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
	// jiraLimitWait is the wait after a 429; the connection's own client has already retried it.
	jiraLimitWait = 2 * time.Minute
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
	// renewing an expired OAuth token. host is that site's host, lower case; status is the HTTP
	// status of the answer. err is set only when no answer was had (ErrJiraNotConnected when there is
	// no connection); its text must carry no credential or internal address.
	Get func(ctx context.Context, path string) (host string, body []byte, status int, err error)
	Now func() time.Time

	mu          sync.Mutex
	limitUntil  time.Time // a 429 holds every read of the connection until then
	windowStart time.Time
	spent       int // reads in the current minute
}

func (j *Jira) Kind() string    { return JiraKind }
func (j *Jira) Types() []string { return append([]string(nil), jiraTypes...) }

// MaxSubscriptions implements SourceLimiter.
func (j *Jira) MaxSubscriptions() int { return jiraMaxSubscriptions }

// MinPollInterval implements MinIntervaler.
func (j *Jira) MinPollInterval() time.Duration { return jiraMinPoll }

func (j *Jira) clock() time.Time {
	if j.Now != nil {
		return j.Now()
	}
	return time.Now()
}

// errJiraBudget is what a Resolve meets when the connection's reads are held back.
var errJiraBudget = errors.New("jira reads are held back by a rate limit or the watch budget; try again in a few minutes")

// read is one Get within the connection's budget. A 429 holds every read until jiraLimitWait has
// passed (the connection's client has already obeyed a short Retry-After and retried), and
// jiraPerMinute bounds the reads a minute; both answer ErrRateLimited, which the engine waits out.
// The call is cut when ctx ends, so a slow Jira cannot hold up the engine's tick or a watch call
// past its deadline; the Get itself finishes in the background, so a token it renewed is kept.
func (j *Jira) read(ctx context.Context, path string) (string, []byte, int, error) {
	now := j.clock()
	j.mu.Lock()
	if now.Before(j.limitUntil) {
		until := j.limitUntil
		j.mu.Unlock()
		return "", nil, 0, &ErrRateLimited{Until: until}
	}
	if now.Sub(j.windowStart) >= time.Minute {
		j.windowStart, j.spent = now, 0
	}
	if j.spent >= jiraPerMinute {
		until := j.windowStart.Add(time.Minute)
		j.mu.Unlock()
		return "", nil, 0, &ErrRateLimited{Until: until}
	}
	j.spent++
	j.mu.Unlock()

	type answer struct {
		host   string
		body   []byte
		status int
		err    error
	}
	done := make(chan answer, 1)
	go func() {
		h, b, st, err := j.Get(ctx, path)
		done <- answer{h, b, st, err}
	}()
	var a answer
	select {
	case a = <-done:
	case <-ctx.Done():
		return "", nil, 0, ctx.Err()
	}
	if a.err == nil && a.status == http.StatusTooManyRequests {
		j.mu.Lock()
		if u := j.clock().Add(jiraLimitWait); u.After(j.limitUntil) {
			j.limitUntil = u
		}
		j.mu.Unlock()
	}
	return a.host, a.body, a.status, a.err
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
		Status     *jiraStatus `json:"status"`
		Resolution *struct {
			Name string `json:"name"`
		} `json:"resolution"`
		ResolutionDate string `json:"resolutiondate"`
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
	if f.Resolution != nil {
		t.Resolved, t.Resolution = true, f.Resolution.Name
	}
	return t, nil
}

// anyChangeVersion names the status a ticket is in for a watch on any change. It depends on the
// answer alone, so Resolve can seed the subscription's Told with it and a read computes the same
// value: only a status other than the one at watch time is told. A move away and back between two
// reads is missed.
func (t jiraTicket) anyChangeVersion() string { return t.StatusID }

func (j *Jira) Resolve(ctx context.Context, ref, _ string) (Resolved, error) {
	r, err := parseJiraRef(ref)
	if err != nil {
		return Resolved{}, err
	}
	host, body, status, err := j.read(ctx, jiraIssuePath(r.key))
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
		return Resolved{}, fmt.Errorf("jira answered %d", status)
	}
	var is jiraIssue
	if err := json.Unmarshal(body, &is); err != nil {
		return Resolved{}, errors.New("jira answered with something other than a ticket")
	}
	t, err := is.ticket()
	if err != nil {
		return Resolved{}, err
	}
	key := r.key
	// A moved ticket answers under its new key.
	if k := strings.ToUpper(is.Key); jiraKeyRE.MatchString(k) {
		key = k
	}
	subject := "jira:" + host + "/" + key
	res := Resolved{URL: SafeURL("https://" + host + "/browse/" + key)}
	switch {
	case r.target == "":
		res.Told = map[string]string{EventJiraStatusChanged: t.anyChangeVersion()}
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
	res.Seed, _ = json.Marshal(jiraCursor{Floor: t.Updated})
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
	h, body, status, err := j.read(ctx, "/rest/api/3/project/"+url.PathEscape(proj)+"/statuses")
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
		return "", fmt.Errorf("jira answered %d for the project's statuses", status)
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

// jiraCursor keeps the last answer and the counts of entries the reads have seen. A target's version
// is such a count, never one of Jira's dates alone: a date missing from one answer must not make
// the same state look new, and a state entered again must look new even when its date is missing.
type jiraCursor struct {
	// Floor is the newest `updated` seen, at Resolve or in a read: an answer older than it lags and
	// is not used (the subscription's Told was taken from the newer one).
	Floor string      `json:"floor,omitempty"`
	Last  *jiraTicket `json:"last,omitempty"`
	// StatusSince is the `updated` of the first answer that showed the current status: the latest
	// the status can have been entered. A watch on any change made after it is told nothing of it.
	StatusSince string `json:"status_since,omitempty"`
	// Entries count the entries read into a status, a category and the resolved state.
	StatusEntries   int `json:"status_entries,omitempty"`
	CategoryEntries int `json:"category_entries,omitempty"`
	ResolveEntries  int `json:"resolve_entries,omitempty"`
}

// SeedCursor implements CursorSeeder: a later watch's newer floor wins.
func (j *Jira) SeedCursor(raw, seed json.RawMessage) json.RawMessage {
	var cur, s jiraCursor
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &cur)
	}
	if json.Unmarshal(seed, &s) != nil {
		return raw
	}
	if cur.Floor == "" || jiraBefore(cur.Floor, s.Floor) {
		cur.Floor = s.Floor
	}
	out, _ := json.Marshal(cur)
	return out
}

// observe moves the cursor to answer t. A date that changed between two answers that both carry
// it means the state was left and entered again between the reads.
func (cur *jiraCursor) observe(t jiraTicket) {
	moved := func(a, b string) bool { return a != "" && b != "" && !jiraSame(a, b) }
	if p := cur.Last; p == nil {
		cur.StatusSince = t.Updated
	} else {
		if p.StatusID != t.StatusID || moved(p.CategoryChanged, t.CategoryChanged) {
			cur.StatusEntries++
			cur.StatusSince = t.Updated
		}
		if p.Category != t.Category || moved(p.CategoryChanged, t.CategoryChanged) {
			cur.CategoryEntries++
		}
		if t.Resolved && (!p.Resolved || moved(p.ResolutionDate, t.ResolutionDate)) {
			cur.ResolveEntries++
		}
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
	host, body, status, err := j.read(ctx, jiraIssuePath(key))
	if errors.Is(err, ErrJiraNotConnected) {
		return nil, raw, Hint{}, errors.New("jira is not connected; connect it under Settings > Connections")
	}
	if err != nil {
		return nil, raw, Hint{}, err
	}
	if host != subjHost {
		return nil, raw, Hint{}, &ErrGone{"the Jira connection now reads another site than the one this watch was made on"}
	}
	switch {
	case status == http.StatusNotFound || status == http.StatusGone:
		return nil, raw, Hint{}, &ErrGone{goneJira}
	case status == http.StatusTooManyRequests:
		return nil, raw, Hint{}, &ErrRateLimited{Until: j.clock().Add(jiraLimitWait)}
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return nil, raw, Hint{}, errors.New("jira rejected the connection (re-connect Jira under Settings > Connections)")
	case status != http.StatusOK:
		return nil, raw, Hint{}, fmt.Errorf("jira answered %d", status)
	}
	var is jiraIssue
	if err := json.Unmarshal(body, &is); err != nil {
		return nil, raw, Hint{}, errors.New("jira answered with something other than a ticket")
	}
	t, err := is.ticket()
	if err != nil {
		return nil, raw, Hint{}, err
	}
	if cur.Floor != "" && jiraBefore(t.Updated, cur.Floor) {
		// A lagging answer changes nothing. The last answer stands only when it is not older than
		// the floor either: a later watch's Resolve may have moved the floor past it.
		if cur.Last == nil || jiraBefore(cur.Last.Updated, cur.Floor) {
			return nil, raw, Hint{}, errJiraBehind
		}
		t = *cur.Last
	} else {
		cur.observe(t)
	}

	at := j.clock().UTC()
	ref := "Jira " + key
	category := t.Category
	if category == "" {
		category = "unknown"
	}
	statusData := DataItem{Text: "status: " + t.StatusName}
	wants := func(typ string) bool { return want == nil || selects(want, typ) }
	var events []Event
	if wants(EventJiraStatusChanged) {
		var ev *Event
		switch targetKind {
		case "":
			ev = &Event{Version: t.anyChangeVersion(),
				Summary: fmt.Sprintf("%s changed status (now in the %s category).", ref, category)}
			// A status first read before a watch was made is history for it, even when that
			// watch's own Resolve read an older answer.
			if since, ok := jiraTime(cur.StatusSince); ok {
				ev.Occurred = since
			}
		case "category":
			if jiraCategories[target] && t.Category == target {
				ev = &Event{Version: "e" + strconv.Itoa(cur.CategoryEntries),
					Summary: fmt.Sprintf("%s reached the %s status category.", ref, target)}
			}
		case "status":
			if t.StatusID == target {
				ev = &Event{Version: "e" + strconv.Itoa(cur.StatusEntries),
					Summary: fmt.Sprintf("%s reached the watched status (%s category).", ref, category)}
			}
		}
		if ev != nil {
			ev.Source, ev.Subject, ev.Type, ev.At, ev.Data = JiraKind, subject, EventJiraStatusChanged, at, []DataItem{statusData}
			events = append(events, *ev)
		}
	}
	if wants(EventJiraResolved) && t.Resolved {
		events = append(events, Event{Source: JiraKind, Subject: subject, Type: EventJiraResolved, Version: "e" + strconv.Itoa(cur.ResolveEntries),
			Summary: ref + " was resolved.", Data: []DataItem{{Text: "resolution: " + t.Resolution}, statusData}, At: at})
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
