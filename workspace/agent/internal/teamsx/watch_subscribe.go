package teamsx

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/cpurl"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/notice"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/watch"
)

// Keeping Microsoft's reports coming (ADR 0155 decision 2). The Agent tells the Control Plane which
// channels it watches. For a channel without a subscription the Control Plane picks one watching
// member as its maker, whose Agent makes and renews it with that member's token.
//
// The lease at the Control Plane has to outlive the subscription, so it is extended before Microsoft
// is asked. It is given up early only when Microsoft has no subscription of ours.

const (
	maxWatched    = 20
	registerEvery = 5 * time.Minute
	registerRetry = time.Minute
	// A subscription is made for an hour, so that a channel whose maker is gone is free soon.
	subscribeFor = time.Hour
	leaseMargin  = 5 * time.Minute
	renewBefore  = 30 * time.Minute
	refusedWait  = 5 * time.Minute
	signInEvery  = time.Minute
	maxNews      = 1000
	// maxSubscriptions bounds the member's subscriptions looked through for ours.
	maxSubscriptions = 500
)

type subscriptionState struct {
	maker            bool
	address, secret  string
	subscription     string
	expires, tryNext time.Time
	renew            bool
}

type newsMessage struct {
	ID   string `json:"id"`
	Root string `json:"root"`
}

type watchTeamsRef struct {
	Team    string `json:"team"`
	Channel string `json:"channel"`
}

type watchTeamsIn struct {
	Channels []watchTeamsRef `json:"channels"`
}

type watchTeamsOut struct {
	Channels []struct {
		ID           string `json:"id"`
		Team         string `json:"team"`
		Channel      string `json:"channel"`
		Seq          int64  `json:"seq"`
		Live         bool   `json:"live"`
		Maker        bool   `json:"maker"`
		Subscription string `json:"subscription"`
		URL          string `json:"url"`
		ClientState  string `json:"client_state"`
	} `json:"channels"`
}

type leaseIn struct {
	Subscription string `json:"subscription"`
	ExpiresAt    int64  `json:"expires_at"`
}

// callWatch sends one request to the Control Plane under the watch engine's own token.
func callWatch(ctx context.Context, method, path string, in, out any) error {
	base, token := cpurl.Request(), os.Getenv("AF_WATCH_TOKEN")
	if base == "" || token == "" {
		return errors.New("this workspace has no connection to the Control Plane for watches; restart it")
	}
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(base, "/")+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := bridgeClient.Do(req)
	if err != nil {
		return errors.New("the Control Plane could not be reached")
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		_ = json.Unmarshal(raw, &e)
		return &BridgeError{Status: resp.StatusCode, Code: e.Error.Code, Msg: e.Error.Message}
	}
	if json.Unmarshal(raw, out) != nil {
		return errors.New("the Control Plane's answer is not valid JSON")
	}
	return nil
}

// watchErrText words a refusal of the Control Plane for the session.
func watchErrText(err error) error {
	var be *BridgeError
	if !errors.As(err, &be) {
		return err
	}
	switch {
	case be.Code == "no_public_url":
		return errors.New("this deployment has no public https address, so Microsoft cannot report mentions to it. Teams channels cannot be watched here")
	case be.Code == "teams_not_configured":
		return errors.New("Microsoft Teams is not set up for this tenant")
	case be.Code == "" && be.Status == http.StatusNotFound:
		return errors.New("the Control Plane predates watching Teams channels")
	}
	return fmt.Errorf("the Control Plane refused to watch the channel (%d %s)", be.Status, clip(be.Code, 60))
}

// change sends one request that changes something at Graph. It is not repeated. status is 0 when no
// answer came.
func (g *graph) change(ctx context.Context, method, path string, in, out any) (status int, _ error) {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return 0, err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, graphBase+path, body)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+g.grant.AccessToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := graphClient.Do(req)
	if err != nil {
		return 0, fmt.Errorf("%w: %w", errUnreachable, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 300 {
		var e struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		_ = json.Unmarshal(b, &e)
		return resp.StatusCode, &GraphError{Status: resp.StatusCode, Code: clip(e.Error.Code, 100)}
	}
	if out != nil && json.Unmarshal(b, out) != nil {
		return resp.StatusCode, errors.New("Microsoft Graph: the answer is not valid JSON")
	}
	return resp.StatusCode, nil
}

// admit registers ref beside the channels already watched, so that a channel that cannot be watched
// is refused when the watch is made.
func (w *MentionWatch) admit(ctx context.Context, ref messageRef) error {
	w.syncMu.Lock()
	defer w.syncMu.Unlock()
	refs := []messageRef{ref}
	w.mu.Lock()
	for s, c := range w.channels {
		if s != mentionSubject(ref) {
			refs = append(refs, c.ref)
		}
	}
	w.mu.Unlock()
	if err := w.register(ctx, refs); err != nil {
		return watchErrText(err)
	}
	w.asked = "" // the engine's set is registered on the next round
	return nil
}

// Sync keeps the registration and the subscriptions current. subjects are the channels with a live
// watch. It is called on every tick of the engine and mostly does nothing.
func (w *MentionWatch) Sync(ctx context.Context, subjects []watch.SubjectID) {
	w.syncMu.Lock()
	defer w.syncMu.Unlock()
	refs := map[watch.SubjectID]messageRef{}
	var names []string
	for _, s := range subjects {
		if ref, ok := parseSubject(s); ok {
			refs[s] = ref
			names = append(names, string(s))
		}
	}
	sort.Strings(names)
	key := strings.Join(names, "\n")
	w.mu.Lock()
	held, again := len(w.channels), w.again
	var left []*watchedChannel
	for s, c := range w.channels {
		if _, ok := refs[s]; !ok && c.maker && c.subscription != "" {
			left = append(left, c)
		}
	}
	w.mu.Unlock()
	if len(refs) == 0 && held == 0 {
		return
	}
	now := w.Now()
	if len(refs) > 0 && now.Sub(w.checked) >= signInEvery {
		w.checked = now
		w.checkSignIn(ctx, refs)
	}
	if (key != w.asked || again || now.Sub(w.at) >= registerEvery) && !now.Before(w.retry) {
		for _, c := range left {
			w.end(ctx, c)
		}
		list := make([]messageRef, 0, len(refs))
		for _, n := range names {
			list = append(list, refs[watch.SubjectID(n)])
		}
		if err := w.register(ctx, list); err != nil {
			w.retry = now.Add(registerRetry)
			log.Printf("teams: could not register the watched channels: %v", err)
			w.mu.Lock()
			for s, ref := range refs {
				if w.channels[s] == nil {
					w.channels[s] = &watchedChannel{ref: ref}
				}
				w.channels[s].err = watchErrText(err)
			}
			w.mu.Unlock()
			return
		}
		w.asked, w.at = key, now
	}
	w.mu.Lock()
	var mine []*watchedChannel
	for _, n := range names {
		if c := w.channels[watch.SubjectID(n)]; c != nil && c.maker {
			mine = append(mine, c)
		}
	}
	w.mu.Unlock()
	// The one tried longest ago first, so that some that hang do not keep the others from their turn.
	sort.SliceStable(mine, func(i, j int) bool { return mine[i].tryNext.Before(mine[j].tryNext) })
	for _, c := range mine {
		if ctx.Err() != nil {
			return
		}
		w.keep(ctx, c)
	}
}

// checkSignIn keeps the sign-in renewed while a channel is watched, and tells the member once when it
// has ended. Without it the end would show only when a mention could no longer be read, or never on
// an Agent that is not the maker of the subscription.
func (w *MentionWatch) checkSignIn(ctx context.Context, refs map[watch.SubjectID]messageRef) {
	_, err := Token(ctx)
	if err != nil && !errors.Is(err, ErrSignInAgain) && !errors.Is(err, ErrNotConnected) {
		return // nothing is known; the next look tries again
	}
	var ended error
	if err != nil {
		ended = errors.New(describe(err).msg)
	}
	w.mu.Lock()
	changed := (w.ended == nil) != (ended == nil)
	w.ended = ended
	w.mu.Unlock()
	if changed {
		for s := range refs {
			w.poke(s)
		}
	}
	// A member who disconnected knows it.
	if errors.Is(err, ErrSignInAgain) {
		w.tellEnded(ctx)
	}
}

// NoticeKindSignInEnded is the notification that a watch gets no mentions until the member signs in
// again. Adding or renaming it means updating the Console's notification tables at the same time.
const NoticeKindSignInEnded = "teams-signin-ended"

func (w *MentionWatch) tellEnded(ctx context.Context) {
	data, err := secrets.LoadContext(ctx)
	if err != nil || data.Teams == nil || !data.Teams.SignInAgain || data.Teams.SignInID == w.told {
		return
	}
	id := data.Teams.SignInID
	ev := notice.New(NoticeKindSignInEnded, "", "", "")
	ev.TargetType = "workspace"
	// The same id each time: an Agent that stopped before the notification was marked as filed files
	// it again, and the Control Plane keeps one of each id.
	sum := sha256.Sum256([]byte(NoticeKindSignInEnded + ":" + id))
	ev.ID = hex.EncodeToString(sum[:16])
	if err := putNotice(NoticeKindSignInEnded+":"+id, ev); err != nil {
		log.Printf("teams: the notification could not be stored: %v", err)
		return
	}
	w.told = id
}

// register replaces the set of watched channels at the Control Plane and takes its answer.
func (w *MentionWatch) register(ctx context.Context, refs []messageRef) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	in := watchTeamsIn{Channels: []watchTeamsRef{}}
	for _, r := range refs {
		in.Channels = append(in.Channels, watchTeamsRef{r.Team, r.Channel})
	}
	w.mu.Lock()
	w.again = false
	w.mu.Unlock()
	var out watchTeamsOut
	if err := callWatch(ctx, http.MethodPut, "/internal/watch-teams", in, &out); err != nil {
		return err
	}
	var missed []watch.SubjectID
	w.mu.Lock()
	next := map[watch.SubjectID]*watchedChannel{}
	for _, a := range out.Channels {
		ref := messageRef{Team: a.Team, Channel: a.Channel}
		s := mentionSubject(ref)
		c := w.channels[s]
		if c == nil || c.id != a.ID {
			// Whether something was missed before this is for Poll, which has the last count read.
			c = &watchedChannel{ref: ref, id: a.ID, base: a.Seq, seq: a.Seq}
			missed = append(missed, s)
		} else if a.Seq > c.seq {
			c.gap, c.seq = true, a.Seq
			missed = append(missed, s)
		}
		c.live = a.Live
		if a.Live {
			c.err = nil
		}
		if !a.Maker {
			c.subscriptionState = subscriptionState{}
		} else {
			if c.secret != a.ClientState || c.subscription != a.Subscription {
				// Another term as the maker, or a subscription this process does not know the end of.
				// Taken to be due now, and to be looked for at Microsoft if renewing gets nowhere.
				c.expires = w.Now().Add(renewBefore)
			}
			c.maker, c.address, c.secret, c.subscription = true, a.URL, a.ClientState, a.Subscription
		}
		next[s] = c
	}
	w.channels = next
	w.mu.Unlock()
	for _, s := range missed {
		w.poke(s)
	}
	return nil
}

func (w *MentionWatch) poke(s watch.SubjectID) {
	if w.Poke != nil {
		w.Poke(s)
	}
}

type subscriptionIn struct {
	ChangeType   string `json:"changeType,omitempty"`
	Notification string `json:"notificationUrl,omitempty"`
	Lifecycle    string `json:"lifecycleNotificationUrl,omitempty"`
	Resource     string `json:"resource,omitempty"`
	Expires      string `json:"expirationDateTime"`
	ClientState  string `json:"clientState,omitempty"`
}

type graphSubscription struct {
	ID           string `json:"id"`
	Notification string `json:"notificationUrl"`
}

// keep makes or renews the subscription of a channel this Agent is the maker of, when it is time.
// The lease is extended only right before Microsoft is asked for a longer time, and not over and over
// for a subscription that is not there: a maker that gets nowhere loses the channel to another.
func (w *MentionWatch) keep(ctx context.Context, c *watchedChannel) {
	now := w.Now()
	w.mu.Lock()
	s := c.subscriptionState
	w.mu.Unlock()
	if now.Before(s.tryNext) || s.subscription != "" && !s.renew && s.expires.Sub(now) > renewBefore {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	done := func(wait time.Duration, err error, set func()) {
		w.mu.Lock()
		defer w.mu.Unlock()
		c.tryNext, c.err = now.Add(wait), err
		if set != nil {
			set()
		}
	}
	g, err := newGraph(ctx)
	if err != nil {
		// Without a sign-in nothing can be said to Microsoft. The lease runs out by itself.
		done(registerRetry, errors.New(describe(err).msg), nil)
		return
	}
	until := now.Add(subscribeFor)
	expires := until.UTC().Format("2006-01-02T15:04:05.000Z")
	lease := "/internal/watch-teams/" + url.PathEscape(c.id) + "/subscription"
	extend := func(subscription string) bool {
		var held struct{}
		err := callWatch(ctx, http.MethodPut, lease, leaseIn{subscription, until.Add(leaseMargin).Unix()}, &held)
		if err != nil {
			done(registerRetry, watchErrText(err), func() { w.again = true })
		}
		return err == nil
	}
	leave := func() {
		var held struct{}
		if err := callWatch(ctx, http.MethodDelete, lease, struct{}{}, &held); err != nil {
			log.Printf("teams: could not leave a channel to another member: %v", err)
		}
	}
	if s.subscription != "" && now.Before(s.expires) {
		if !extend("") {
			return
		}
		status, err := g.change(ctx, http.MethodPatch, "/subscriptions/"+url.PathEscape(s.subscription), subscriptionIn{Expires: expires}, nil)
		switch {
		case err == nil:
			done(0, nil, func() { c.expires, c.renew = until, false })
		case status == http.StatusNotFound:
			done(0, subscribeErr(err), func() { c.subscription = "" }) // the next round makes a new one
		case saysNo(status):
			log.Printf("teams: Microsoft refused to renew a channel's subscription: %v", err)
			if st, derr := g.change(ctx, http.MethodDelete, "/subscriptions/"+url.PathEscape(s.subscription), nil, nil); derr == nil || st == http.StatusNotFound {
				leave()
				done(refusedWait, subscribeErr(err), func() { c.subscription = "" })
				return
			}
			// It may live on until it expires, so the lease just extended has to run out.
			done(subscribeFor+leaseMargin, subscribeErr(err), nil)
		default:
			log.Printf("teams: could not renew a channel's subscription: %v", err)
			done(registerRetry, subscribeErr(err), nil)
		}
		return
	}
	// One that was made and whose answer was lost would refuse the next, and no other member could
	// end it. So ours are ended first, and nothing is made until it is sure that there are none.
	mine, more, err := collect[graphSubscription](ctx, g, "/subscriptions", maxSubscriptions)
	if err == nil && more {
		err = errors.New("Microsoft Graph: too many subscriptions")
	}
	for _, old := range mine {
		if err == nil && old.Notification == s.address {
			var status int
			if status, err = g.change(ctx, http.MethodDelete, "/subscriptions/"+url.PathEscape(old.ID), nil, nil); status == http.StatusNotFound {
				err = nil
			}
		}
	}
	if err != nil {
		log.Printf("teams: could not look for earlier subscriptions: %v", err)
		done(registerRetry, subscribeErr(err), nil)
		return
	}
	if !extend("") {
		return
	}
	var made graphSubscription
	status, err := g.change(ctx, http.MethodPost, "/subscriptions", subscriptionIn{ChangeType: "created,updated", Notification: s.address,
		Lifecycle: s.address, Resource: strings.TrimPrefix(channelPath(c.ref.Team, c.ref.Channel), "/") + "/messages", Expires: expires, ClientState: s.secret}, &made)
	if err == nil && made.ID == "" {
		err = errors.New("Microsoft Graph: the subscription has no id")
	}
	if err != nil {
		log.Printf("teams: could not subscribe to a channel: %v", err)
		wait := registerRetry
		if saysNo(status) {
			// Microsoft has none of ours, so another member may try at once.
			leave()
			wait = refusedWait
		}
		done(wait, subscribeErr(err), func() { c.subscription = "" })
		return
	}
	if !extend(made.ID) {
		// Unrecorded, it would look as if nobody reports on the channel. The next try ends it.
		w.mu.Lock()
		c.subscription = ""
		w.mu.Unlock()
		return
	}
	// Registering again tells of the time before the subscription was there.
	done(0, nil, func() { c.subscription, c.expires, c.renew, c.live, w.again = made.ID, until, false, true, true })
}

// saysNo is true for an answer that says no, and not only for now.
func saysNo(status int) bool {
	return status >= 400 && status < 500 && status != http.StatusTooManyRequests && status != http.StatusRequestTimeout
}

func subscribeErr(err error) error {
	var ge *GraphError
	if errors.As(err, &ge) {
		if ge.Status == http.StatusConflict {
			return errors.New("Microsoft already reports on this channel to another subscription of the same app, and allows only one")
		}
		return fmt.Errorf("Microsoft refused to report on this channel (%d %s)", ge.Status, ge.Code)
	}
	return errors.New("Microsoft Graph could not be reached to report on this channel")
}

// end takes back the subscription of a channel this Agent stops watching, so that another member who
// watches it can make one at once. When that is not certain, the lease runs out.
func (w *MentionWatch) end(ctx context.Context, c *watchedChannel) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	g, err := newGraph(ctx)
	if err != nil {
		return
	}
	if status, err := g.change(ctx, http.MethodDelete, "/subscriptions/"+url.PathEscape(c.subscription), nil, nil); err != nil && status != http.StatusNotFound {
		log.Printf("teams: could not end a channel's subscription: %v", err)
		return
	}
	var held struct{}
	if err := callWatch(ctx, http.MethodDelete, "/internal/watch-teams/"+url.PathEscape(c.id)+"/subscription", struct{}{}, &held); err != nil {
		log.Printf("teams: could not leave a channel: %v", err)
	}
}

type channelNewsIn struct {
	Channel    string        `json:"channel"`
	From       int64         `json:"from"`
	To         int64         `json:"to"`
	Messages   []newsMessage `json:"messages"`
	Incomplete bool          `json:"incomplete"`
	Renew      bool          `json:"renew"`
}

type channelNewsOut struct {
	Held bool `json:"held"`
}

// HandleNews (POST /teams/channel-news) takes what Microsoft reported, from the Control Plane. It
// names messages and carries none, so what a session hears always comes from the member's own read.
func (w *MentionWatch) HandleNews(rw http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(rw, r.Body, 64<<10)
	var in channelNewsIn
	if !httpx.DecodeJSON(rw, r, &in) {
		return
	}
	for _, m := range in.Messages {
		if !messageRE.MatchString(m.ID) || m.Root != "" && !messageRE.MatchString(m.Root) {
			httpx.WriteErr(rw, http.StatusBadRequest, "bad_message", "a message is named by its numeric id")
			return
		}
	}
	var subject watch.SubjectID
	w.mu.Lock()
	for s, c := range w.channels {
		if c.id == "" || c.id != in.Channel {
			continue
		}
		subject = s
		if in.To > c.seq {
			c.gap = c.gap || in.From != c.seq || in.Incomplete || len(c.news)+len(in.Messages) > maxNews
			c.seq = in.To
			if !c.gap {
				c.news = append(c.news, in.Messages...)
			}
		} else if in.To > in.From {
			c.gap = true // out of order: what came before was taken for the later one's gap
		}
		if in.Renew {
			w.again = true
			c.renew = c.maker
		}
	}
	w.mu.Unlock()
	if subject != "" && in.To > in.From {
		w.poke(subject)
	}
	httpx.WriteJSON(rw, http.StatusAccepted, channelNewsOut{Held: subject != ""})
}
