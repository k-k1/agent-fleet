package teamsx

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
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
)

var errNoSearch = errors.New("Microsoft does not allow this app to search messages with the permissions it has. Trying again does not help. Read the channels with list_messages and get_thread instead")

type mentionsOut struct {
	Note     string       `json:"note"`
	Messages []mentionOut `json:"messages"`
	// More says there may be further mentions than these.
	More bool `json:"more,omitempty"`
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
	// Unread says why the message itself is not here; the link still leads to it.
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

// place finds the channel message h is. channel is false for a message in a chat; a message of a
// channel whose team is not known comes with an error.
func (h searchHit) place(directory string) (ref messageRef, channel bool, _ error) {
	for _, link := range []string{h.WebURL, h.WebLink} {
		if l, err := parseLink(link, directory); err == nil && l.Message == h.ID {
			ref = l
			break
		}
	}
	id := h.ChannelIdentity
	if id.ChannelID == "" && ref.Channel == "" {
		return ref, false, nil
	}
	if ref.Channel != "" && (id.ChannelID != "" && id.ChannelID != ref.Channel || id.TeamID != "" && !strings.EqualFold(id.TeamID, ref.Team)) {
		return ref, true, errors.New("the hit names two places")
	}
	if ref.Channel == "" {
		ref = messageRef{Team: id.TeamID, Channel: id.ChannelID, Message: h.ID}
	}
	return ref, true, ref.check()
}

func searchMentions(ctx context.Context, g *graph, q url.Values) (any, error) {
	limit, err := number(q, "limit", defaultMentions, maxMentions)
	if err != nil {
		return nil, err
	}
	kql := "IsMentioned:true"
	if since := q.Get("since"); since != "" {
		day, err := time.Parse(time.DateOnly, since)
		if err != nil {
			return nil, inputError("since must be a day as YYYY-MM-DD")
		}
		// Microsoft documents "sent" with ">" alone.
		kql += " sent>" + day.AddDate(0, 0, -1).Format(time.DateOnly)
	}

	out := mentionsOut{Note: untrustedNote, Messages: []mentionOut{}, More: true}
	var found []messageRef
	var hits []searchHit
	seen := map[messageRef]bool{}
	for n := 0; n < searchPages && len(found) < limit && out.More; n++ {
		var a searchAnswer
		if err := g.query(ctx, "/search/query", searchBody(kql, n*searchPage), &a); err != nil {
			var ge *GraphError
			if errors.As(err, &ge) && ge.Status == http.StatusForbidden {
				err = fmt.Errorf("%w (%s)", errNoSearch, ge.Code)
			}
			if len(found) == 0 {
				return nil, err
			}
			out.Cut = "The search ended early: " + describe(err).msg + "."
			break
		}
		out.More = false
		for _, v := range a.Value {
			for _, c := range v.Containers {
				out.More = out.More || c.More && len(c.Hits) > 0
				for _, h := range c.Hits {
					ref, channel, err := h.Resource.place(g.grant.DirectoryID)
					switch {
					case !channel:
						out.ChatsLeftOut++
					case err != nil:
						out.Unplaced++
					case seen[ref]:
					case len(found) == limit:
						out.More = true
					default:
						seen[ref] = true
						found, hits = append(found, ref), append(hits, h.Resource)
					}
				}
			}
		}
	}

	names := map[string]string{}
	budget := maxAnswer
	for i, ref := range found {
		m := readMention(ctx, g, ref, hits[i])
		key := ref.Team + "/" + ref.Channel
		if _, ok := names[key]; !ok {
			var c channelOut
			// A name is a convenience: without it the ids still say where.
			_ = g.get(ctx, channelPath(ref.Team, ref.Channel)+"?$select=id,displayName", &c)
			names[key] = clip(c.Name, 300)
		}
		m.ChannelName = names[key]
		b, _ := json.Marshal(m)
		if budget -= len(b); budget < 0 && i > 0 {
			out.More = true
			out.Cut = strings.TrimSpace(out.Cut + fmt.Sprintf(" Only the first %d of the %d messages found are here, because of their size.", i, len(found)))
			break
		}
		out.Messages = append(out.Messages, m)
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
func readMention(ctx context.Context, g *graph, ref messageRef, h searchHit) mentionOut {
	out := mentionOut{Team: ref.Team, Channel: ref.Channel}
	path := channelPath(ref.Team, ref.Channel) + "/messages/"
	if ref.Parent != "" && ref.Parent != ref.Message {
		path += ref.Parent + "/replies/"
	}
	var m graphMessage
	err := g.get(ctx, path+ref.Message, &m)
	if err == nil && m.ID != ref.Message {
		err = errors.New("Microsoft Graph answered with another message than the one asked for")
	}
	if err != nil {
		out.Unread = describe(err).msg
		out.messageOut = messageOut{ID: ref.Message, SentAt: h.Created}
		for _, link := range []string{h.WebURL, h.WebLink} {
			if _, err := parseLink(link, g.grant.DirectoryID); err == nil {
				out.Link = link
				break
			}
		}
		return out
	}
	out.messageOut = m.out()
	for _, at := range m.Mentions {
		if u := at.Mentioned.User; u != nil && strings.EqualFold(u.ID, g.grant.ObjectID) {
			out.Direct = true
		}
	}
	return out
}
