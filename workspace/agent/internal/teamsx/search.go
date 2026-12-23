package teamsx

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
)

// Finding the messages that mention the member. Microsoft's search covers the member's chats as well
// and has no filter for channels, so a hit is passed on only when it is in a channel, and its text is
// read from that channel, never taken from the hit (ADR 0154 decision 2).

const (
	defaultMentions = 10
	maxMentions     = 25
	searchPage      = 25
	// searchPages bounds the hits looked at when most of them are chats.
	searchPages = 8
	// maxSearchPos bounds how far into the list a caller may read on.
	maxSearchPos = 5000
)

const readInstead = ". Trying again does not help. Read the channels with list_messages and get_thread instead"

var (
	errNoSearch         = errors.New("Microsoft does not allow this account or app to search messages" + readInstead)
	errSearchOff        = postError{http.StatusForbidden, "teams_search_off", "the search for mentions is switched off for this tenant. Only a tenant administrator can allow it" + readInstead}
	errSearchNotGranted = postError{http.StatusForbidden, "teams_search_not_granted", "the member's Teams sign-in does not include the search for mentions. The member has to connect Teams again in Settings" + readInstead}
)

// maySearch checks the tenant's switch and the grant. The switch counts for itself: Entra keeps a
// permission granted earlier in the tokens after the tenant turned the search off.
func maySearch(ctx context.Context, g secrets.TeamsGrant) error {
	app, err := readApp(ctx)
	var be *BridgeError
	switch {
	case errors.As(err, &be) && be.Code == "not_configured":
		return errSearchOff
	case err != nil:
		return postError{http.StatusBadGateway, "teams_search_not_checked", "Agent Fleet could not check whether the search for mentions is allowed. Try again later"}
	case !app.Mentions:
		return errSearchOff
	case !app.gave(g):
		return ErrSignInAgain
	case !hasScope(g.Scope, searchScope):
		return errSearchNotGranted
	}
	return nil
}

type mentionsOut struct {
	Note     string       `json:"note"`
	Messages []mentionOut `json:"messages"`
	// More says there may be further mentions than these.
	More bool `json:"more,omitempty"`
	// NextAfter is where to go on. A mention that arrives in between moves the list, so one may come
	// twice.
	NextAfter string `json:"nextAfter,omitempty"`
	// ChatsLeftOut counts the hits that are not in a channel, and Unplaced those Microsoft gave no
	// usable team and channel for.
	ChatsLeftOut int    `json:"chatsLeftOut,omitempty"`
	Unplaced     int    `json:"unplaced,omitempty"`
	Cut          string `json:"cut,omitempty"`
}

type mentionOut struct {
	Team        string `json:"team"`
	Channel     string `json:"channel"`
	ChannelName string `json:"channelName,omitempty"`
	// Direct says the member was named, not a team, channel or tag.
	Direct bool `json:"direct"`
	// Unread says why the message itself is not here. Its link is given when the hit held one.
	Unread string `json:"unread,omitempty"`
	messageOut
}

type searchHit struct {
	ID              string `json:"id"`
	Created         string `json:"createdDateTime"`
	WebURL          string `json:"webUrl"`
	WebLink         string `json:"webLink"`
	ChannelIdentity struct {
		TeamID    string `json:"teamId"`
		ChannelID string `json:"channelId"`
	} `json:"channelIdentity"`
}

type searchAnswer struct {
	Value []struct {
		Containers []struct {
			Hits []struct {
				Resource searchHit `json:"resource"`
			} `json:"hits"`
			More bool `json:"moreResultsAvailable"`
		} `json:"hitsContainers"`
	} `json:"value"`
}

// place finds the channel message h is, and a link that leads to it. channel is false for a message in
// a chat; a message of a channel whose team is not known comes with an error.
func (h searchHit) place(directory string) (at found, channel bool, _ error) {
	at.created = h.Created
	id := h.ChannelIdentity
	for _, link := range []string{h.WebURL, h.WebLink} {
		l, err := parseLink(link, directory)
		if err == nil && l.Message == h.ID {
			at.ref, at.link = l, link
			break
		}
		// What a search returns (seen 2026-12-23): it opens in Teams, but names neither the team nor
		// the thread.
		if errors.Is(err, errNoTeam) && l.Message == h.ID && l.Channel == id.ChannelID {
			at.link = link
		}
	}
	if id.ChannelID == "" && at.ref.Channel == "" {
		return at, false, nil
	}
	if at.ref.Channel != "" && (id.ChannelID != "" && id.ChannelID != at.ref.Channel || id.TeamID != "" && !strings.EqualFold(id.TeamID, at.ref.Team)) {
		return at, true, errors.New("the hit names two places")
	}
	if at.ref.Channel == "" {
		at.ref = messageRef{Team: id.TeamID, Channel: id.ChannelID, Message: h.ID}
	}
	return at, true, at.ref.check()
}

// found is a hit in a channel. pos is its place in Microsoft's list.
type found struct {
	ref           messageRef
	link, created string
	pos           int
}

func searchMentions(ctx context.Context, g *graph, q url.Values) (any, error) {
	limit, err := number(q, "limit", defaultMentions, maxMentions)
	if err != nil {
		return nil, err
	}
	start := 0
	if after := q.Get("after"); after != "" {
		if start, err = strconv.Atoi(after); err != nil || start < 0 || start > maxSearchPos {
			return nil, inputError("after must be the nextAfter of the previous answer")
		}
	}
	// "IsMentioned:true", documented for the same purpose, finds nothing (seen 2026-12-23 for a message
	// that this one finds).
	if !guidRE.MatchString(g.grant.ObjectID) {
		return nil, errors.New("the connected account has no usable id")
	}
	kql := "mentions:" + strings.ToLower(strings.ReplaceAll(g.grant.ObjectID, "-", ""))
	var first time.Time
	if since := q.Get("since"); since != "" {
		if first, err = time.ParseInLocation(time.DateOnly, since, time.Local); err != nil {
			return nil, inputError("since must be a day as YYYY-MM-DD")
		}
		// Microsoft documents neither the time zone of "sent" nor whether ">" leaves out the day itself,
		// so the search asks for more and the hits are compared here.
		kql += " sent>" + first.AddDate(0, 0, -2).Format(time.DateOnly)
	}

	if err := maySearch(ctx, g.grant); err != nil {
		return nil, err
	}
	out := mentionsOut{Note: untrustedNote, Messages: []mentionOut{}}
	var hits []found
	seen := map[messageRef]bool{}
	next, more := start, true
search:
	for n := 0; n < searchPages && len(hits) < limit && more; n++ {
		var a searchAnswer
		if err := g.query(ctx, "/search/query", searchBody(kql, next), &a); err != nil {
			var ge *GraphError
			if errors.As(err, &ge) && ge.Status == http.StatusForbidden {
				err = fmt.Errorf("%w (%s)", errNoSearch, ge.Code)
			}
			if len(hits) == 0 {
				return nil, err
			}
			out.Cut = "The search ended early: " + describe(err).msg + "."
			break
		}
		more = false
		for _, v := range a.Value {
			for _, c := range v.Containers {
				more = more || c.More && len(c.Hits) > 0
				for _, h := range c.Hits {
					at, channel, err := h.Resource.place(g.grant.DirectoryID)
					at.pos = next
					sent, terr := time.Parse(time.RFC3339, at.created)
					switch {
					case terr == nil && sent.Before(first):
					case !channel:
						out.ChatsLeftOut++
					case err != nil:
						out.Unplaced++
					case seen[at.ref]:
					case len(hits) == limit:
						more = true
						break search
					default:
						seen[at.ref] = true
						hits = append(hits, at)
					}
					next++
				}
			}
		}
	}

	threads := threadFinder{g: g, channels: map[string]*channelThreads{}}
	names := map[string]string{}
	budget := maxAnswer
	for i, at := range hits {
		m := readMention(ctx, &threads, at)
		key := at.ref.Team + "/" + at.ref.Channel
		if _, ok := names[key]; !ok {
			var c channelOut
			// A name is a convenience: without it the ids still say where.
			_ = g.get(ctx, channelPath(at.ref.Team, at.ref.Channel)+"?$select=id,displayName", &c)
			names[key] = clip(c.Name, 300)
		}
		m.ChannelName = names[key]
		b, _ := json.Marshal(m)
		if budget -= len(b); budget < 0 && i > 0 {
			more, next = true, at.pos
			out.Cut = strings.TrimSpace(out.Cut + fmt.Sprintf(" Only the first %d of the %d messages found are here, because of their size.", i, len(hits)))
			break
		}
		out.Messages = append(out.Messages, m)
	}
	if out.More = more; more && next <= maxSearchPos {
		out.NextAfter = strconv.Itoa(next)
	} else if more {
		out.Cut = strings.TrimSpace(out.Cut + " The search does not go further back than this. Ask with a later since, and say in any summary that older mentions may be missing.")
	}
	return out, nil
}

func searchBody(kql string, from int) []byte {
	b, _ := json.Marshal(map[string]any{"requests": []any{map[string]any{
		"entityTypes": []string{"chatMessage"},
		"query":       map[string]string{"queryString": kql},
		"from":        from,
		"size":        searchPage,
	}}})
	return b
}

// readMention reads the message from its channel. Of a hit that cannot be read there only the place,
// the time and the link are passed on.
func readMention(ctx context.Context, threads *threadFinder, at found) mentionOut {
	ref, g := at.ref, threads.g
	out := mentionOut{Team: ref.Team, Channel: ref.Channel}
	path := channelPath(ref.Team, ref.Channel) + "/messages/"
	if ref.Parent != "" && ref.Parent != ref.Message {
		path += ref.Parent + "/replies/"
	}
	var m graphMessage
	err := g.get(ctx, path+ref.Message, &m)
	var ge *GraphError
	if ref.Parent == "" && errors.As(err, &ge) && ge.Status == http.StatusNotFound {
		// Graph has a reply only under its thread, which a hit does not name.
		sent, _ := time.Parse(time.RFC3339, at.created)
		m, err = threads.reply(ctx, ref, sent)
	}
	if err == nil && m.ID != ref.Message {
		err = errors.New("Microsoft Graph answered with another message than the one asked for")
	}
	if err != nil {
		out.Unread = describe(err).msg
		out.messageOut = messageOut{ID: ref.Message, SentAt: at.created, Link: at.link}
		return out
	}
	out.messageOut = m.out()
	for _, who := range m.Mentions {
		if u := who.Mentioned.User; u != nil && strings.EqualFold(u.ID, g.grant.ObjectID) {
			out.Direct = true
		}
	}
	return out
}
