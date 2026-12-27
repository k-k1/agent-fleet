package teamsx

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/watch"
)

// Watching a channel for mentions of the member (ADR 0155): the teams source of the watch engine.
//
// Microsoft reports through the Control Plane which messages are new or changed (watch_subscribe.go
// keeps that going). Poll reads those, keeps the ones that mention the member, and puts mentions in
// quick succession into one event. It asks Graph for nothing when nothing was reported: an app may
// look for changes by itself once a day. Only after a gap does it go through the channel's latest
// threads, once.

const (
	// WatchKind is the source's name and EventMention its one event.
	WatchKind    = "teams"
	EventMention = "teams.mention"

	// A notice waits until no mention came for mentionQuiet, at most mentionWait from the first.
	mentionQuiet = time.Minute
	mentionWait  = 5 * time.Minute
	// newsPerRead is how many messages are read one by one. More are read as after a gap, by threads.
	newsPerRead = 20
	// gapPages and gapThreads bound the pages of threads and the long threads read after a gap.
	gapPages   = 6
	gapThreads = 5
	// keptMentions bounds the mentions kept, told and untold, and keptIDs the ids of older ones.
	keptMentions = 200
	keptIDs      = 1000
)

const errChannelRef = inputError("ref must be the link of a channel or of a message in it, or <team id>/<channel id> from list_teams and list_channels")

// mention is one message that names the member, or with Missed the place in the list of messages that
// could not be read.
type mention struct {
	N    int    `json:"n"`
	ID   string `json:"id"`
	Root string `json:"root"`
	From string `json:"from,omitempty"`
	// Sent is when it was written or, if that is later, edited: an edit can add the mention.
	Sent   time.Time `json:"sent"`
	Found  time.Time `json:"found"`
	Link   string    `json:"link,omitempty"`
	Missed bool      `json:"missed,omitempty"`
}

// mentionCursor is what the engine keeps for a channel.
type mentionCursor struct {
	// Channel and Seq say up to where the reports of a registration were read.
	Channel string `json:"channel,omitempty"`
	Seq     int64  `json:"seq,omitempty"`
	// Start is when the channel was first watched, and Last the latest message seen.
	Start time.Time `json:"start"`
	Last  time.Time `json:"last"`
	N     int       `json:"n,omitempty"`
	// Out is the last mention whose waiting time is over.
	Out      int       `json:"out,omitempty"`
	Mentions []mention `json:"mentions,omitempty"`
	// Dropped is the last mention there was no room to keep, of the time DroppedAt. IDs are the
	// messages of those, so that an edit does not make one news again.
	Dropped   int       `json:"dropped,omitempty"`
	DroppedAt time.Time `json:"dropped_at"`
	IDs       []string  `json:"ids,omitempty"`
	// Forgot is when the latest message whose id is no longer kept was written. Anything as old
	// counts as known: telling a mention twice is worse than missing one an edit adds that late.
	Forgot time.Time `json:"forgot"`
}

// watchedChannel is what this process knows of a channel's registration.
type watchedChannel struct {
	ref messageRef
	id  string
	// base and seq are the count before and after what news holds.
	base, seq int64
	news      []newsMessage
	// gap says that news is not all that was reported.
	gap  bool
	live bool
	subscriptionState
	err error
}

// MentionWatch is the teams source.
type MentionWatch struct {
	// Poke asks the engine to read a channel soon.
	Poke func(watch.SubjectID)
	Now  func() time.Time

	syncMu sync.Mutex // one round with the Control Plane and Microsoft at a time
	asked  string     // the set last registered
	at     time.Time
	retry  time.Time
	// checked is when the sign-in was last looked at, and told the ended one the member heard of.
	checked time.Time
	told    string

	mu       sync.Mutex
	channels map[watch.SubjectID]*watchedChannel
	again    bool // register soon
	// ended is why nothing can be read at Microsoft: the member is not signed in.
	ended error
}

// NewMentionWatch makes the source. The caller sets Poke once it has the engine.
func NewMentionWatch() *MentionWatch {
	return &MentionWatch{Now: time.Now, channels: map[watch.SubjectID]*watchedChannel{}}
}

func (w *MentionWatch) Kind() string    { return WatchKind }
func (w *MentionWatch) Types() []string { return []string{EventMention} }

// MaxSubscriptions is the Control Plane's bound on channels.
func (w *MentionWatch) MaxSubscriptions() int { return maxWatched }

// A notice header takes no "@", so the one in a channel's id is written as "/".
func mentionSubject(ref messageRef) watch.SubjectID {
	return watch.SubjectID(WatchKind + ":" + strings.ToLower(ref.Team) + "/" + strings.Replace(ref.Channel, "@", "/", 1))
}

func parseSubject(s watch.SubjectID) (messageRef, bool) {
	p := strings.Split(strings.TrimPrefix(string(s), WatchKind+":"), "/")
	if len(p) != 3 {
		return messageRef{}, false
	}
	ref := messageRef{Team: p[0], Channel: p[1] + "@" + p[2]}
	return ref, checkTeam(ref.Team) == nil && checkChannel(ref.Channel) == nil
}

func parseWatchRef(raw, directory string) (messageRef, error) {
	raw = strings.TrimSpace(raw)
	if team, channel, ok := strings.Cut(raw, "/"); ok && checkTeam(team) == nil && checkChannel(channel) == nil {
		return messageRef{Team: team, Channel: channel}, nil
	}
	if ref, ok, err := parseChannelLink(raw, directory); ok {
		return ref, err
	}
	ref, err := parseLink(raw, directory)
	if errors.Is(err, errNotLink) {
		err = errChannelRef
	}
	return messageRef{Team: ref.Team, Channel: ref.Channel}, err
}

// Resolve checks that the member can read the channel and that Microsoft can report on it here.
func (w *MentionWatch) Resolve(ctx context.Context, raw, _ string) (watch.Resolved, error) {
	g, err := newGraph(ctx)
	if err != nil {
		return watch.Resolved{}, &watch.ErrRefused{Reason: describe(err).msg}
	}
	ref, err := parseWatchRef(raw, g.grant.DirectoryID)
	if err != nil {
		return watch.Resolved{}, &watch.ErrRefused{Reason: err.Error()}
	}
	var team, channel struct {
		Name string `json:"displayName"`
		URL  string `json:"webUrl"`
	}
	if err = g.get(ctx, "/teams/"+url.PathEscape(ref.Team)+"?$select=displayName", &team); err == nil {
		err = g.get(ctx, channelPath(ref.Team, ref.Channel)+"?$select=displayName,webUrl", &channel)
	}
	if err != nil {
		return watch.Resolved{}, &watch.ErrRefused{Reason: describe(err).msg}
	}
	if err := w.admit(ctx, ref); err != nil {
		return watch.Resolved{}, &watch.ErrRefused{Reason: err.Error()}
	}
	now := w.Now().UTC()
	seed, _ := json.Marshal(mentionCursor{Start: now, Last: now})
	return watch.Resolved{Subject: mentionSubject(ref), URL: channel.URL, Name: team.Name + " > " + channel.Name, Seed: seed}, nil
}

// SeedCursor starts a channel nobody watched yet. For any other the watches hear what was sent after
// they were made (Narrow).
func (w *MentionWatch) SeedCursor(cursor, seed json.RawMessage) json.RawMessage {
	if len(cursor) > 0 {
		return cursor
	}
	return seed
}

func (w *MentionWatch) Poll(ctx context.Context, subject watch.SubjectID, raw json.RawMessage, _ []string) ([]watch.Event, json.RawMessage, watch.Hint, error) {
	ref, ok := parseSubject(subject)
	if !ok {
		return nil, nil, watch.Hint{}, errChannelRef
	}
	now := w.Now().UTC()
	cur := mentionCursor{Start: now, Last: now}
	if len(raw) > 0 && json.Unmarshal(raw, &cur) != nil {
		cur = mentionCursor{Start: now, Last: now}
	}
	w.mu.Lock()
	var c watchedChannel
	if p := w.channels[subject]; p != nil {
		c = *p
	}
	ended := w.ended
	w.mu.Unlock()
	if ended != nil {
		return nil, nil, watch.Hint{}, &notNow{ended, now.Add(time.Minute)} // what was reported stays, for after the next sign-in
	}
	if c.err != nil && !c.live {
		return nil, nil, watch.Hint{}, &notNow{c.err, now.Add(time.Minute)}
	}
	if c.id != "" {
		gap := c.gap || cur.Channel != c.id || cur.Seq != c.base || len(c.news) > newsPerRead
		if gap || len(c.news) > 0 {
			if err := w.read(ctx, ref, &cur, c.news, gap, now); err != nil {
				return nil, nil, watch.Hint{}, err
			}
		}
		cur.Channel, cur.Seq = c.id, c.seq
		w.taken(subject, c)
	}
	hint := watch.Hint{After: time.Minute}
	if wait := cur.settle(now); wait > 0 {
		hint.After = wait
	}
	next, err := json.Marshal(cur)
	if err != nil {
		return nil, nil, watch.Hint{}, err
	}
	var evs []watch.Event
	if cur.Out > 0 {
		evs = []watch.Event{{Source: WatchKind, Subject: subject, Type: EventMention, Version: strconv.Itoa(cur.Out), At: now}}
	}
	return evs, next, hint, nil
}

// settle ends the waiting time of the mentions that are due and returns how long the others wait.
func (cur *mentionCursor) settle(now time.Time) time.Duration {
	var first, last time.Time
	for _, m := range cur.Mentions {
		if m.N <= cur.Out {
			continue
		}
		if first.IsZero() {
			first = m.Found
		}
		last = m.Found
	}
	if first.IsZero() {
		return 0
	}
	if wait := min(mentionQuiet-now.Sub(last), mentionWait-now.Sub(first)); wait > 0 {
		return wait
	}
	cur.Out = cur.N
	return 0
}

// notNow is an error this Agent knows of without asking anybody. The engine looks again at until
// instead of backing off, which would hold up what waits here for up to 15 minutes after the cause
// is gone: a poke does not shorten a backoff.
type notNow struct {
	error
	until time.Time
}

func (e *notNow) Unwrap() []error {
	return []error{e.error, &watch.ErrRateLimited{Until: e.until}}
}

// taken drops from the channel what c, an earlier copy of it, held.
func (w *MentionWatch) taken(subject watch.SubjectID, c watchedChannel) {
	w.mu.Lock()
	defer w.mu.Unlock()
	p := w.channels[subject]
	if p == nil || p.id != c.id {
		return
	}
	p.base = c.seq
	if p.seq == c.seq {
		p.news, p.gap = nil, false
		return
	}
	// More was reported meanwhile. A gap may be in that part, so it stays marked.
	p.news = p.news[min(len(c.news), len(p.news)):]
}

// read takes what was reported into cur.
func (w *MentionWatch) read(ctx context.Context, ref messageRef, cur *mentionCursor, news []newsMessage, gap bool, now time.Time) error {
	g, err := newGraph(ctx)
	if err != nil {
		return errors.New(describe(err).msg)
	}
	var found []graphMessage
	whole := true
	if gap {
		found, whole, err = readGap(ctx, g, ref, cur.Last)
	} else {
		found, whole, err = readNews(ctx, g, ref, news)
	}
	if err != nil {
		var ge *GraphError
		if errors.As(err, &ge) && (ge.Status == http.StatusForbidden || ge.Status == http.StatusNotFound) {
			return &watch.ErrGone{Reason: "the channel can no longer be read with the member's Teams sign-in"}
		}
		return errors.New(describe(err).msg)
	}
	sort.SliceStable(found, func(i, j int) bool { return sentAt(found[i]).Before(sentAt(found[j])) })
	for _, m := range found {
		cur.take(m, g.grant.ObjectID, now)
	}
	if !whole && !slices.ContainsFunc(cur.Mentions, func(m mention) bool { return m.Missed && m.N > cur.Out }) {
		cur.add(mention{Missed: true, Sent: now, Found: now})
	}
	return nil
}

// take adds m when it mentions the member me and was not taken before.
func (cur *mentionCursor) take(m graphMessage, me string, now time.Time) {
	sent := sentAt(m)
	if edited, err := time.Parse(time.RFC3339, m.Edited); err == nil && edited.After(sent) {
		sent = edited
	}
	if sent.After(cur.Last) && !sent.After(now) {
		cur.Last = sent
	}
	// A reaction changes a message too, but is no edit: it does not bring up what is older than the watch.
	if sent.Before(cur.Start) || !sentAt(m).After(cur.Forgot) || m.Deleted != "" || m.out().Event ||
		m.From == nil || m.From.User == nil || strings.EqualFold(m.From.User.ID, me) || !m.mentions(me) {
		return
	}
	if slices.Contains(cur.IDs, m.ID) || slices.ContainsFunc(cur.Mentions, func(k mention) bool { return k.ID == m.ID }) {
		return
	}
	root := m.ReplyToID
	if root == "" {
		root = m.ID
	}
	cur.add(mention{ID: m.ID, Root: root, From: clip(m.From.User.DisplayName, 100), Sent: sent, Found: now, Link: m.WebURL})
}

func (cur *mentionCursor) add(m mention) {
	cur.N++
	m.N = cur.N
	cur.Mentions = append(cur.Mentions, m)
	for len(cur.Mentions) > keptMentions {
		old := cur.Mentions[0]
		cur.Mentions = cur.Mentions[1:]
		cur.Dropped = old.N
		if old.Sent.After(cur.DroppedAt) {
			cur.DroppedAt = old.Sent
		}
		if old.ID != "" {
			cur.IDs = append(cur.IDs, old.ID)
		}
	}
	for len(cur.IDs) > keptIDs {
		// A message's id is its time in milliseconds.
		if ms, err := strconv.ParseInt(cur.IDs[0], 10, 64); err == nil && time.UnixMilli(ms).After(cur.Forgot) {
			cur.Forgot = time.UnixMilli(ms).UTC()
		}
		cur.IDs = cur.IDs[1:]
	}
}

// mentions is true when m names the person themselves, not a team, a channel or a tag they are in.
func (m graphMessage) mentions(person string) bool {
	for _, who := range m.Mentions {
		if u := who.Mentioned.User; u != nil && strings.EqualFold(u.ID, person) {
			return true
		}
	}
	return false
}

// readNews reads the messages reported. whole is false when one could not be found.
func readNews(ctx context.Context, g *graph, ref messageRef, news []newsMessage) (out []graphMessage, whole bool, _ error) {
	threads := threadFinder{g: g, channels: map[string]*channelThreads{}}
	base := channelPath(ref.Team, ref.Channel) + "/messages/"
	whole = true
	for _, n := range news {
		path := base + n.ID
		if n.Root != "" {
			path = base + n.Root + "/replies/" + n.ID
		}
		var m graphMessage
		err := g.get(ctx, path, &m)
		var ge *GraphError
		if errors.As(err, &ge) && ge.Status == http.StatusNotFound {
			if n.Root != "" {
				continue // gone since
			}
			// A reply whose thread Microsoft did not name. A message's id is its time.
			at := ref
			at.Message = n.ID
			ms, _ := strconv.ParseInt(n.ID, 10, 64)
			if m, err = threads.reply(ctx, at, time.UnixMilli(ms)); err == errNoThread {
				whole = false
				continue
			}
		}
		if err != nil {
			return nil, false, err
		}
		if m.ID != n.ID {
			whole = false
			continue
		}
		if m.ReplyToID == "" {
			m.ReplyToID = n.Root
		}
		out = append(out, m)
	}
	return out, whole, nil
}

// readGap reads the threads that were active since a time, latest activity first.
func readGap(ctx context.Context, g *graph, ref messageRef, since time.Time) (out []graphMessage, whole bool, _ error) {
	base := channelPath(ref.Team, ref.Channel) + "/messages"
	next := graphBase + base + "?$top=" + strconv.Itoa(threadPage) + "&$expand=replies"
	since = since.Add(-time.Minute)
	long := 0
	whole = true
	for range gapPages {
		var p page[threadItem]
		if err := g.getURL(ctx, next, &p); err != nil {
			return nil, false, err
		}
		for _, t := range p.Value {
			latest := sentAt(t.graphMessage)
			see := func(at string) {
				if v, err := time.Parse(time.RFC3339, at); err == nil && v.After(latest) {
					latest = v
				}
			}
			see(t.Modified)
			replies := make([]graphMessage, 0, len(t.Replies))
			for _, r := range t.Replies {
				see(r.Created)
				see(r.Modified)
				replies = append(replies, r.graphMessage)
			}
			if t.More != "" {
				// Which of its replies Graph left out is not said, so the thread is read by itself.
				if long++; long > gapThreads || !messageRE.MatchString(t.ID) {
					whole = false
				} else {
					all, more, err := readReplies(ctx, g, base+"/"+t.ID+"/replies")
					if err != nil && !errors.Is(err, errMoved) {
						return nil, false, err
					}
					whole = whole && !more
					replies = all
				}
			} else if latest.Before(since) {
				return out, whole, nil
			}
			out = append(out, t.graphMessage)
			for _, r := range replies {
				if r.ReplyToID == "" {
					r.ReplyToID = t.ID
				}
				out = append(out, r)
			}
		}
		if p.Next == "" {
			return out, whole, nil
		}
		if p.Next == next || !onGraph(p.Next) {
			return out, false, nil
		}
		next = p.Next
	}
	return out, false, nil
}

// Narrow tells sub the mentions since it was made that it has not heard of, by thread. What one
// notice has no room for is left for the next: the version is the last entry told.
func (w *MentionWatch) Narrow(ev watch.Event, cursor json.RawMessage, sub watch.Subscription, told string) (watch.Event, bool) {
	var cur mentionCursor
	if json.Unmarshal(cursor, &cur) != nil {
		return ev, false
	}
	last, _ := strconv.Atoi(told)
	var news []mention
	for _, m := range cur.Mentions {
		if m.N > last && m.N <= cur.Out && !m.Sent.Before(sub.Created) {
			news = append(news, m)
		}
	}
	if len(news) == 0 {
		return ev, false
	}
	n, threads := len(news), 0
	for ; ; n-- {
		ev.Data, threads = byThread(news[:n])
		if n == 1 || watch.Shown(ev.Data) == len(ev.Data) {
			break
		}
	}
	upTo := cur.Out
	if n < len(news) {
		upTo = news[n-1].N
	}
	ev.Version = strconv.Itoa(upTo)
	var say []string
	if len(ev.Data) > 0 {
		say = append(say, fmt.Sprintf("The member was mentioned %s in %s. Read each thread with get_thread. When you reply, answer all mentions of one thread in one reply.",
			count(len(ev.Data), "time"), count(threads, "thread")))
		if w.Now().Before(sub.RepliesUntil) {
			say = append(say, "The first reply to each thread is sent without a confirmation.")
		}
	}
	missed := cur.Dropped > last && !cur.DroppedAt.Before(sub.Created)
	for _, m := range news[:n] {
		missed = missed || m.Missed
	}
	if missed {
		say = append(say, "Some messages could not be read, so a mention may be missing.")
		ev.Result = "incomplete"
	}
	ev.Summary = strings.Join(say, " ")
	return ev, true
}

// byThread lists the mentions with those of one thread together.
func byThread(ms []mention) (out []watch.DataItem, threads int) {
	var order []string
	in := map[string][]mention{}
	for _, m := range ms {
		if m.Missed {
			continue
		}
		if in[m.Root] == nil {
			order = append(order, m.Root)
		}
		in[m.Root] = append(in[m.Root], m)
	}
	for i, root := range order {
		for _, m := range in[root] {
			who := m.From
			if who == "" {
				who = "someone"
			}
			out = append(out, watch.DataItem{Text: fmt.Sprintf("thread %d: %s at %s", i+1, who, m.Sent.Format("2006-01-02 15:04 MST")), URL: m.Link, Key: m.Root + "/" + m.ID,
				Role: watch.RoleMention, Name: cmp.Or(strings.TrimSpace(m.From), "?"), At: m.Sent.UTC()})
		}
	}
	return out, len(order)
}

// WatchKindFor is the source a watch left at the github default belongs to when it asks for a Teams
// event or names a Teams link. "" otherwise.
func WatchKindFor(ref string, types []string) string {
	for _, t := range types {
		if strings.HasPrefix(strings.TrimSpace(t), WatchKind+".") {
			return WatchKind
		}
	}
	if u, err := url.Parse(strings.TrimSpace(ref)); err == nil && u.Scheme == "https" && linkHosts[strings.ToLower(u.Host)] {
		return WatchKind
	}
	return ""
}

func count(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	return strconv.Itoa(n) + " " + what + "s"
}
