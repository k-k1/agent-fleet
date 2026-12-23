package watchingress

// Microsoft Teams channels — ADR 0155 decisions 2 and 3.
//
// An Entra app may hold one change subscription per channel, and every member of a tenant signs in
// to the same app. So the watching members share one. One of them, the maker, makes and renews it
// from their own workspace with their own token. This side keeps who watches and who the maker is,
// answers Microsoft, and hands message paths to the running workspaces, which read the messages
// themselves. No token and no text is held here.

import (
	"context"
	"crypto/hmac"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
	"github.com/k-k1/agent-fleet/control-plane/internal/webhookpoke"
)

const (
	MaxTeamsChannels = 20
	// TeamsWatchTTL is how long a registration lasts. The Agent renews well within it, and its next
	// renewal is also what notices that a channel has no maker any more.
	TeamsWatchTTL = 15 * time.Minute
	// teamsMakeLease is the time a new maker has to make the subscription.
	teamsMakeLease = 5 * time.Minute
	// teamsMaxLease bounds what a maker may claim. Subscriptions are made for an hour, so that a
	// maker who is gone blocks the channel no longer than that.
	teamsMaxLease = 70 * time.Minute
	// teamsRest is how long a maker who gave up is passed over.
	teamsRest = 10 * time.Minute
	// teamsTargets bounds the workspaces told of one notification. One that is left out, here or because
	// the others are slow, sees it by the count, as with any lost hand-over.
	teamsTargets = 1000
	// maxTeamsNews bounds the messages one hand-over names. The rest show as a gap.
	maxTeamsNews = 200
	// maxValidationToken is generous: Microsoft calls the token opaque.
	maxValidationToken = 4 << 10
)

// TeamsNews is POST /teams/channel-news's request. From and To are the count before and after this
// notification: an Agent whose last To is not From has missed some.
type TeamsNews struct {
	Channel  string         `json:"channel"`
	From     int64          `json:"from"`
	To       int64          `json:"to"`
	Messages []TeamsMessage `json:"messages"`
	// Incomplete says that not every reported change is in Messages.
	Incomplete bool `json:"incomplete,omitempty"`
	// Renew asks the maker to renew the subscription, or to make it again, now.
	Renew bool `json:"renew,omitempty"`
}

// TeamsMessage names a message. Root is the thread it is a reply to, "" when it starts one or
// when Microsoft did not say.
type TeamsMessage struct {
	ID   string `json:"id"`
	Root string `json:"root,omitempty"`
}

var (
	teamsTeamRE    = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)
	teamsChannelRE = regexp.MustCompile(`^19:[A-Za-z0-9_-]{1,200}@thread\.(tacv2|skype)$`)
	teamsSubRE     = regexp.MustCompile(`^[A-Za-z0-9-]{1,100}$`)
	teamsPathRE    = regexp.MustCompile(`^/?teams(?:\('|/)([^'()/]+)(?:'\))?/channels(?:\('|/)([^'()/]+)(?:'\))?` +
		`/messages(?:\('|/)([0-9]{1,20})(?:'\))?(?:/replies(?:\('|/)([0-9]{1,20})(?:'\))?)?$`)
)

// teamsSecret is the clientState of the current maker's subscription. It is derived, not stored, and a
// former maker's is worth nothing.
func teamsSecret(root []byte, c store.TeamsChannel) string {
	return string(derivedSecret(root, "af-teams-channel-secret/v1", c.ID+"/"+strconv.FormatInt(c.Generation, 10)))
}

// publicHTTPS is the address Microsoft can be given, "" when the deployment has none.
func (wi *Ingress) publicHTTPS() string {
	base := strings.TrimRight(wi.d.PublicBaseURL(), "/")
	if u, err := url.Parse(base); err != nil || u.Scheme != "https" || u.Host == "" {
		return ""
	}
	return base
}

// handleTeams (POST /webhooks/teams/{id}) takes Microsoft's notifications.
func (wi *Ingress) handleTeams(w http.ResponseWriter, r *http.Request) {
	if !wi.pre.allow(wi.Now()) {
		tooMany(w)
		return
	}
	c, ok, err := wi.d.Store().GetTeamsChannel(r.Context(), r.PathValue("id"))
	if err != nil {
		log.Printf("teams ingress: channel lookup: %v", err)
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
		return
	}
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	// Microsoft checks the address before it makes a subscription: the token comes back as it is, as
	// plain text and never as a page.
	if token := r.URL.Query().Get("validationToken"); token != "" {
		if len(token) > maxValidationToken {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = io.WriteString(w, token)
		return
	}
	var in struct {
		Value []struct {
			SubscriptionID string `json:"subscriptionId"`
			ClientState    string `json:"clientState"`
			Resource       string `json:"resource"`
			Lifecycle      string `json:"lifecycleEvent"`
		} `json:"value"`
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, webhookpoke.MaxBody))
	if err != nil {
		var big *http.MaxBytesError
		if errors.As(err, &big) {
			http.Error(w, "too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if json.Unmarshal(body, &in) != nil || len(in.Value) == 0 {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	secret := teamsSecret(wi.d.SigningRoot(), c)
	news := TeamsNews{Channel: c.ID, Messages: []TeamsMessage{}}
	changes, verified, removed := 0, false, ""
	seen := map[TeamsMessage]bool{}
	for _, v := range in.Value {
		// Each entry proves itself: Microsoft may put several subscriptions into one request.
		if !hmac.Equal([]byte(v.ClientState), []byte(secret)) {
			continue
		}
		verified = true
		if v.Lifecycle != "" {
			// "missed" is not sent for Teams today. It means what a gap means.
			news.Renew = true
			if v.Lifecycle != "reauthorizationRequired" {
				changes, news.Incomplete = changes+1, true
			}
			if v.Lifecycle == "subscriptionRemoved" {
				removed = v.SubscriptionID
			}
			continue
		}
		changes++
		m, ok := teamsMessage(v.Resource, c)
		if !ok || len(news.Messages) >= maxTeamsNews {
			news.Incomplete = true
			continue
		}
		if !seen[m] {
			seen[m] = true
			news.Messages = append(news.Messages, m)
		}
	}
	if !verified {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if !wi.allowVerified("teams|" + c.ID) {
		tooMany(w) // Microsoft sends it again
		return
	}
	// The count is stored before the answer. After the answer Microsoft forgets the notification, so
	// this is what lets an Agent notice one that was lost on the way to it. The write also checks that
	// the maker whose secret was used is still the maker.
	to, ok, err := wi.d.Store().RaiseTeamsChannel(r.Context(), c.ID, c.Generation, changes)
	if err != nil {
		log.Printf("teams ingress: count: %v", err)
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
		return
	}
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	news.From, news.To = to-int64(changes), to
	if removed != "" {
		if err := wi.d.Store().LapseTeamsChannel(r.Context(), c.ID, removed); err != nil {
			log.Printf("teams ingress: lapse: %v", err)
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
	}
	wi.tellTeams(news)
	w.WriteHeader(http.StatusAccepted)
}

// teamsMessage reads the message a notification names. ok is false for anything but a message of
// channel c.
func teamsMessage(resource string, c store.TeamsChannel) (TeamsMessage, bool) {
	if u, err := url.PathUnescape(resource); err == nil {
		resource = u
	}
	m := teamsPathRE.FindStringSubmatch(resource)
	if m == nil || !strings.EqualFold(m[1], c.TeamID) || m[2] != c.ChannelID {
		return TeamsMessage{}, false
	}
	if m[4] != "" {
		return TeamsMessage{ID: m[4], Root: m[3]}, true
	}
	return TeamsMessage{ID: m[3]}, true
}

// tellTeams hands n to the running workspaces that watch the channel, in the background: Microsoft
// waits three seconds. A hand-over that fails is not repeated, the count shows it.
func (wi *Ingress) tellTeams(n TeamsNews) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	go func() {
		defer cancel()
		targets, err := wi.d.Store().TeamsChannelTargets(ctx, n.Channel, wi.Now().Unix(), teamsTargets)
		if err != nil {
			log.Printf("teams ingress: targets: %v", err)
			return
		}
		for _, t := range targets {
			select {
			case wi.slots <- struct{}{}:
			case <-ctx.Done():
				return
			}
			go func() {
				defer func() { <-wi.slots }()
				ctx, cancel := context.WithTimeout(context.Background(), pokeTimeout)
				defer cancel()
				ws, ok, err := wi.d.Store().GetWorkspaceByMembership(ctx, t.MembershipID)
				if err != nil || !ok || ws.ID != t.WorkspaceID || ws.State != "running" {
					return // stopped between the read and now: never started for this
				}
				if _, active, err := wi.d.Store().GetMembershipByID(ctx, t.MembershipID); err != nil || !active {
					return
				}
				if err := wi.TellTeams(ctx, ws, n); err != nil {
					log.Printf("teams ingress: ws %s: %v", ws.ID, err)
				}
			}()
		}
	}()
}

type teamsChannelRef struct {
	Team    string `json:"team"`
	Channel string `json:"channel"`
}

type teamsChannelWire struct {
	ID      string `json:"id"`
	Team    string `json:"team"`
	Channel string `json:"channel"`
	Seq     int64  `json:"seq"`
	// Live says that somebody's subscription reports on the channel.
	Live bool `json:"live"`
	// Maker says that the caller makes and renews the subscription. Only then are the fields below set.
	Maker        bool   `json:"maker"`
	Subscription string `json:"subscription,omitempty"`
	LeaseUntil   int64  `json:"lease_until,omitempty"`
	URL          string `json:"url,omitempty"`
	ClientState  string `json:"client_state,omitempty"`
}

type teamsChannelsResp struct {
	Channels   []teamsChannelWire `json:"channels"`
	TTLSeconds int                `json:"ttl_seconds"`
}

// putTeams (PUT /internal/watch-teams) replaces the set of channels the caller watches, and tells
// it for which of them it is the maker.
func (wi *Ingress) putTeams(w http.ResponseWriter, r *http.Request, mv store.MembershipView) {
	var in struct {
		Channels []teamsChannelRef `json:"channels"`
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil || in.Channels == nil {
		writeErr(w, &apiError{http.StatusBadRequest, "invalid", `body must be {"channels":[{"team":"...","channel":"..."}]}`})
		return
	}
	base := wi.publicHTTPS()
	clientID := ""
	// Withdrawing works whatever the deployment looks like now.
	if len(in.Channels) > 0 {
		if base == "" {
			writeErr(w, &apiError{http.StatusConflict, "no_public_url", "this deployment has no public https address, so Microsoft could not reach it"})
			return
		}
		var err error
		if clientID, err = wi.d.TeamsClientID(r.Context(), mv.TenantID); err != nil {
			writeErr(w, internalErr(err))
			return
		}
		if clientID == "" {
			writeErr(w, &apiError{http.StatusConflict, "teams_not_configured", "the tenant has no Microsoft Teams app"})
			return
		}
	}
	seen := map[store.TeamsChannelRef]bool{}
	refs := []store.TeamsChannelRef{}
	for _, c := range in.Channels {
		ref := store.TeamsChannelRef{TeamID: strings.ToLower(c.Team), ChannelID: c.Channel}
		if !teamsTeamRE.MatchString(ref.TeamID) || !teamsChannelRE.MatchString(ref.ChannelID) {
			writeErr(w, &apiError{http.StatusBadRequest, "invalid_channel", "a channel is named by its team's id and its own id"})
			return
		}
		if !seen[ref] {
			seen[ref] = true
			refs = append(refs, ref)
		}
	}
	sort.Slice(refs, func(i, j int) bool {
		if refs[i].TeamID != refs[j].TeamID {
			return refs[i].TeamID < refs[j].TeamID
		}
		return refs[i].ChannelID < refs[j].ChannelID
	})
	now := wi.Now()
	rows, err := wi.d.Store().WatchTeamsChannels(r.Context(), mv.MembershipID, mv.TenantID, clientID, refs,
		now.Unix(), now.Add(TeamsWatchTTL).Unix(), now.Add(teamsMakeLease).Unix(), MaxTeamsChannels)
	if errors.Is(err, store.ErrWatchLimit) {
		writeErr(w, &apiError{http.StatusBadRequest, "too_many", "at most 20 Teams channels per workspace"})
		return
	}
	if err != nil {
		writeErr(w, internalErr(err))
		return
	}
	out := teamsChannelsResp{Channels: []teamsChannelWire{}, TTLSeconds: int(TeamsWatchTTL / time.Second)}
	for _, c := range rows {
		t := teamsChannelWire{ID: c.ID, Team: c.TeamID, Channel: c.ChannelID, Seq: c.Seq, Live: c.SubscriptionID != "" && c.LeaseUntil > now.Unix()}
		if c.MakerID == mv.MembershipID && c.LeaseUntil > now.Unix() {
			t.Maker, t.Subscription, t.LeaseUntil = true, c.SubscriptionID, c.LeaseUntil
			t.URL, t.ClientState = base+"/webhooks/teams/"+c.ID, teamsSecret(wi.d.SigningRoot(), c)
		}
		out.Channels = append(out.Channels, t)
	}
	writeJSON(w, http.StatusOK, out)
}

type teamsLeaseResp struct {
	LeaseUntil int64 `json:"lease_until"`
}

// holdTeams (PUT /internal/watch-teams/{id}/subscription) extends the maker's lease. The maker calls it
// without a subscription before it asks Microsoft for one that ends no later, and again with the id.
func (wi *Ingress) holdTeams(w http.ResponseWriter, r *http.Request, mv store.MembershipView) {
	var in struct {
		Subscription string `json:"subscription"`
		ExpiresAt    int64  `json:"expires_at"`
	}
	now := wi.Now()
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil || (in.Subscription != "" && !teamsSubRE.MatchString(in.Subscription)) ||
		in.ExpiresAt <= now.Unix() || in.ExpiresAt > now.Add(teamsMaxLease).Unix() {
		writeErr(w, &apiError{http.StatusBadRequest, "invalid", "an expiry within 70 minutes is needed, and a subscription id when there is one"})
		return
	}
	ok, err := wi.d.Store().HoldTeamsChannel(r.Context(), r.PathValue("id"), mv.MembershipID, in.Subscription, now.Unix(), in.ExpiresAt)
	if err != nil {
		writeErr(w, internalErr(err))
		return
	}
	if !ok {
		writeErr(w, &apiError{http.StatusConflict, "not_maker", "another member makes the subscription of this channel now"})
		return
	}
	writeJSON(w, http.StatusOK, teamsLeaseResp{in.ExpiresAt})
}

// leaveTeams (DELETE /internal/watch-teams/{id}/subscription) is a maker whom Microsoft refused the
// subscription, or who saw it deleted, so that another member's workspace can take over at once. A maker
// who does not know whether one is left lets the lease run out instead.
func (wi *Ingress) leaveTeams(w http.ResponseWriter, r *http.Request, mv store.MembershipView) {
	ok, err := wi.d.Store().LeaveTeamsChannel(r.Context(), r.PathValue("id"), mv.MembershipID, wi.Now().Add(teamsRest).Unix())
	if err != nil {
		writeErr(w, internalErr(err))
		return
	}
	if !ok {
		writeErr(w, &apiError{http.StatusConflict, "not_maker", "another member makes the subscription of this channel now"})
		return
	}
	writeJSON(w, http.StatusOK, teamsLeaseResp{0})
}
