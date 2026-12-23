package teamsx

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpreg"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
)

// Chats (ADR 0154 decision 10): a list without any message, one chat at a time to read, and messages
// to the member's own chat, which nobody else sees and which therefore need no card.

const (
	chatReadScope = searchScope
	chatSendScope = "ChatMessage.Send"

	// selfChat is the member's chat with themselves. Microsoft's reference does not name this id; it
	// was seen to work for reading and sending on 2026-12-23.
	selfChat = "48:notes"
	// ownChat is what the tools call it.
	ownChat = "self"

	defaultChats  = 30
	maxChats      = 100
	scannedChats  = 500
	chatPage      = 50
	maxChatPeople = 20
	defaultInChat = 50
	maxInChat     = 500
)

// selfRef is the own chat where a team and a channel are expected: in a permission and its claims
// (store.TeamsSelfTeam in the Control Plane).
var selfRef = messageRef{Team: ownChat, Channel: selfChat}

var chatRE = regexp.MustCompile(`^19:[A-Za-z0-9_.-]{1,250}@(thread\.v2|unq\.gbl\.spaces)$`)

var (
	errChatsOff        = postError{http.StatusForbidden, "teams_chats_off", "chats are switched off for this tenant. Only a tenant administrator can allow them"}
	errChatsNotGranted = postError{http.StatusForbidden, "teams_chats_not_granted", "the member's Teams sign-in does not include chats. The member has to connect Teams again in Settings"}
	errSelfUnknown     = postError{http.StatusBadGateway, "teams_post_unknown", "the message may or may not have arrived: Microsoft's answer was lost. Do NOT send it again. Tell the member to look in their chat with themselves"}
	errNoSelfChat      = postError{http.StatusBadGateway, "teams_no_self_chat", "the member's chat with themselves could not be found. It exists once the member has sent themselves a message in Teams. Nothing was sent"}
)

// mayChat checks the tenant's switch and the grant for scope. The switch counts for itself: Entra
// keeps a permission granted earlier in the tokens after it was turned off.
func mayChat(ctx context.Context, g secrets.TeamsGrant, scope string) error {
	app, err := readApp(ctx)
	var be *BridgeError
	switch {
	case errors.As(err, &be) && be.Code == "not_configured":
		return errChatsOff
	case err != nil:
		return postError{http.StatusBadGateway, "teams_chats_not_checked", "Agent Fleet could not check whether chats are allowed. Try again later"}
	case !app.Chats:
		return errChatsOff
	case !app.gave(g):
		return ErrSignInAgain
	case !hasScope(g.Scope, scope):
		return errChatsNotGranted
	}
	return nil
}

// chatPath escapes the colon too: PathEscape leaves it, and the own chat was tried with it escaped.
func chatPath(id string) string {
	return "/chats/" + strings.ReplaceAll(url.PathEscape(id), ":", "%3A")
}

type chatsOut struct {
	Note  string    `json:"note"`
	Chats []chatOut `json:"chats"`
	// More says there are further chats that fit.
	More bool   `json:"more,omitempty"`
	Cut  string `json:"cut,omitempty"`
}

type chatOut struct {
	ID   string `json:"id"`
	Kind string `json:"kind,omitempty"`
	// Topic is a group's name, if it has one.
	Topic string `json:"untrusted_topic,omitempty"`
	// With names the people in the chat besides the member.
	With     []string `json:"with"`
	WithMore int      `json:"withMore,omitempty"`
	LastAt   string   `json:"lastMessageAt,omitempty"`
	Link     string   `json:"link,omitempty"`
}

type graphChat struct {
	ID     string `json:"id"`
	Topic  string `json:"topic"`
	Type   string `json:"chatType"`
	WebURL string `json:"webUrl"`
	// Last is read for its time alone.
	Last *struct {
		Created string `json:"createdDateTime"`
	} `json:"lastMessagePreview"`
	Members []struct {
		Name   string `json:"displayName"`
		UserID string `json:"userId"`
	} `json:"members"`
}

// listChats names the member's chats, latest message first, and tells nothing of what was written.
func listChats(ctx context.Context, g *graph, q url.Values) (any, error) {
	if err := mayChat(ctx, g.grant, chatReadScope); err != nil {
		return nil, err
	}
	limit, err := number(q, "limit", defaultChats, maxChats)
	if err != nil {
		return nil, err
	}
	name := strings.ToLower(strings.TrimSpace(q.Get("name")))
	base := fmt.Sprintf("/me/chats?$top=%d&$expand=", chatPage)
	items, more, err := collect[graphChat](ctx, g, base+"members,lastMessagePreview&$orderby="+url.QueryEscape("lastMessagePreview/createdDateTime desc"), scannedChats)
	var ge *GraphError
	unordered := errors.As(err, &ge) && ge.Status == http.StatusBadRequest && len(items) == 0
	if unordered {
		items, more, err = collect[graphChat](ctx, g, base+"members,lastMessagePreview", scannedChats)
		slices.SortStableFunc(items, func(a, b graphChat) int { return b.lastAt().Compare(a.lastAt()) })
	}
	if err != nil && len(items) == 0 {
		return nil, err
	}
	out := chatsOut{Note: untrustedNote, Chats: []chatOut{}}
	for _, c := range items {
		if !chatRE.MatchString(c.ID) {
			continue
		}
		o, all := c.out(g.grant.ObjectID)
		if name != "" && !slices.ContainsFunc(append(all, c.Topic), func(s string) bool { return strings.Contains(strings.ToLower(s), name) }) {
			continue
		}
		if len(out.Chats) == limit {
			out.More = true
			break
		}
		out.Chats = append(out.Chats, o)
	}
	switch {
	case err != nil:
		out.Cut = "Not every chat could be read: " + describe(err).msg
	case more && unordered:
		out.Cut = fmt.Sprintf("Only %d chats were looked through, and Microsoft did not give them in order: a chat with a recent message can be missing.", len(items))
	case more:
		out.Cut = fmt.Sprintf("Only %d chats were looked through; the member has more.", len(items))
	}
	return out, nil
}

func (c graphChat) lastAt() (t time.Time) {
	if c.Last != nil {
		t, _ = time.Parse(time.RFC3339, c.Last.Created)
	}
	return t
}

func (c graphChat) out(self string) (o chatOut, names []string) {
	o = chatOut{ID: c.ID, Kind: c.Type, Topic: clip(c.Topic, 300), With: []string{}, Link: c.WebURL}
	if c.Last != nil {
		o.LastAt = c.Last.Created
	}
	for _, m := range c.Members {
		if m.Name != "" && !strings.EqualFold(m.UserID, self) {
			names = append(names, clip(m.Name, 300))
		}
	}
	o.With = append(o.With, names[:min(len(names), maxChatPeople)]...)
	o.WithMore = len(names) - len(o.With)
	return o, names
}

type chatMessagesOut struct {
	Note string `json:"note"`
	Chat string `json:"chat"`
	// Messages are the latest first.
	Messages []messageOut `json:"messages"`
	More     bool         `json:"more,omitempty"`
	// NextBefore reads on into older messages. It is the time and the id of the last message here:
	// others can carry the same time.
	NextBefore string `json:"nextBefore,omitempty"`
	Cut        string `json:"cut,omitempty"`
}

// readChat reads the one chat the caller names, by id, by a link to it or to a message in it, or as
// "self".
func readChat(ctx context.Context, g *graph, q url.Values) (any, error) {
	if err := mayChat(ctx, g.grant, chatReadScope); err != nil {
		return nil, err
	}
	id, err := chatRef(q.Get("chat"), g.grant.DirectoryID)
	if err != nil {
		return nil, err
	}
	limit, err := number(q, "limit", defaultInChat, maxInChat)
	if err != nil {
		return nil, err
	}
	path := fmt.Sprintf("%s/messages?$top=%d&$orderby=%s", chatPath(id), min(limit, chatPage), url.QueryEscape("createdDateTime desc"))
	read, last, seen := limit, time.Time{}, ""
	if before := q.Get("before"); before != "" {
		at, id, ok := strings.Cut(before, "/")
		if last, err = time.Parse(time.RFC3339, at); err != nil || !ok || !messageRE.MatchString(id) {
			return nil, inputError("before must be the nextBefore of the previous answer")
		}
		// The filter takes in the whole millisecond of the last message, so what shares its time is
		// read again and sorted out below. The extra page leaves room for that, and is mostly enough.
		seen, read = id, limit+chatPage
		path += "&$filter=" + url.QueryEscape("createdDateTime lt "+last.UTC().Truncate(time.Millisecond).Add(time.Millisecond).Format("2006-01-02T15:04:05.000Z"))
	}
	items, more, err := collect[graphMessage](ctx, g, path, read)
	if err != nil && len(items) == 0 {
		return nil, err
	}
	items = unique(items)
	if seen != "" {
		find := func() int { return slices.IndexFunc(items, func(m graphMessage) bool { return m.ID == seen }) }
		i := find()
		for ; err == nil && more && len(items) > 0 && read < maxReplies; i = find() {
			if i >= 0 && len(items)-i > limit || i < 0 && sentAt(items[len(items)-1]).Before(last.Truncate(time.Millisecond)) {
				break
			}
			read = min(read*4, maxReplies)
			items, more, err = collect[graphMessage](ctx, g, path, read)
			items = unique(items)
		}
		if i >= 0 {
			items = items[i+1:]
		} else {
			// Better a message twice than one lost.
			items = slices.DeleteFunc(items, func(m graphMessage) bool { return sentAt(m).After(last) })
		}
		if len(items) > limit {
			items, more = items[:limit], true
		}
	}
	out := chatMessagesOut{Note: untrustedNote, Chat: id, Messages: outs(items), More: more}
	for i, m := range items {
		out.Messages[i].Own = m.From != nil && m.From.User != nil && m.From.User.ID != "" && strings.EqualFold(m.From.User.ID, g.grant.ObjectID)
	}
	if id == selfChat {
		out.Chat = ownChat
	}
	if n := fit(out.Messages, maxAnswer); n < len(out.Messages) {
		out.Cut = fmt.Sprintf("Only the latest %d of the %d messages read are here, because of their size.", n, len(out.Messages))
		out.Messages, out.More = out.Messages[:n], true
	} else if err != nil {
		out.Cut = fmt.Sprintf("Only %d messages could be read: %s", n, describe(err).msg)
	}
	if out.More && len(out.Messages) > 0 {
		m := out.Messages[len(out.Messages)-1]
		out.NextBefore = m.SentAt + "/" + m.ID
	}
	return out, nil
}

const errNotChat = inputError(`chat must be "self", an id from list_chats, or a link to a chat or to a message in it`)

// chatRef reads what names a chat. A link is parsed as data; nothing fetches it.
func chatRef(s, directory string) (string, error) {
	s = strings.TrimSpace(s)
	switch {
	case s == ownChat || s == selfChat:
		return selfChat, nil
	case chatRE.MatchString(s):
		return s, nil
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "https" || u.User != nil || !linkHosts[strings.ToLower(u.Host)] {
		return "", errNotChat
	}
	seg := strings.Split(strings.Trim(u.EscapedPath(), "/"), "/")
	if len(seg) < 3 || len(seg) > 4 || seg[0] != "l" || (seg[1] != "message" && seg[1] != "chat") {
		return "", errNotChat
	}
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil || len(q["tenantId"]) > 1 {
		return "", errNotChat
	}
	if t := q.Get("tenantId"); t != "" && !strings.EqualFold(t, directory) {
		return "", errOtherDirectory
	}
	id, err := url.PathUnescape(seg[2])
	switch {
	case err != nil:
		return "", errNotChat
	case id == selfChat || chatRE.MatchString(id):
		return id, nil
	case checkChannel(id) == nil:
		return "", inputError("this is a link to a channel message; use get_thread")
	}
	return "", errNotChat
}

type selfIn struct {
	Text string `json:"text"`
}

// HandleSelf — POST /connections/teams/self: a message to the member's own chat. No card: only the
// member sees it. In a scheduled run with a permission for that chat the send is claimed and reported
// like any other of the run, so that its history shows it.
func HandleSelf(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, postMaxRequest)
	var in selfIn
	if !httpx.DecodeJSON(w, r, &in) {
		return
	}
	_, _ = io.Copy(io.Discard, r.Body)
	out, err := sendSelf(r, in.Text)
	if err != nil {
		e := describe(err)
		httpx.WriteErr(w, e.status, e.code, e.msg)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func sendSelf(r *http.Request, text string) (postOut, error) {
	_, text, err := checkText(postIn{Text: text})
	if err != nil {
		return postOut{}, err
	}
	if name, verified := callerSession(r); name != "" {
		if run, open := openRun(name); open && run.Self {
			if !verified {
				return postOut{}, errNotVouched
			}
			return sendSelfPermitted(r, name, run, text)
		}
	}
	// The caller leaving must not cut a request that may already be out.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), renewBudget+postTimeout+20*time.Second)
	defer cancel()
	g, err := Token(ctx)
	if err != nil {
		return postOut{}, err
	}
	if err := mayChat(ctx, g, chatSendScope); err != nil {
		return postOut{}, err
	}
	body, err := messageBody(mcpreg.HeldPost{Text: text}, nil)
	if err != nil {
		return postOut{}, err
	}
	out, sent, err := sendOnce(ctx, g.AccessToken, graphBase+chatPath(selfChat)+"/messages", body)
	switch {
	case sent.state == postUnknown:
		return out, errSelfUnknown
	case sent.status == http.StatusNotFound:
		return out, errNoSelfChat
	}
	return out, err
}

func sendSelfPermitted(r *http.Request, name string, run scheduledRun, text string) (postOut, error) {
	ctx, cancel := context.WithTimeout(r.Context(), postPrepare)
	defer cancel()
	g, err := newGraph(ctx)
	if err != nil {
		return postOut{}, err
	}
	if err := mayChat(ctx, g.grant, chatSendScope); err != nil {
		return postOut{}, err
	}
	out, err := postPermitted(r, g, selfRef, name, run, "", text)
	if err == error(errUnknown) {
		err = errSelfUnknown
	}
	return out, err
}

// messageBody is a chatMessage as Graph takes it.
func messageBody(card mcpreg.HeldPost, files []uploaded) ([]byte, error) {
	var content struct {
		Subject string `json:"subject,omitempty"`
		Body    struct {
			ContentType string `json:"contentType"`
			Content     string `json:"content"`
		} `json:"body"`
		Attachments []fileRef `json:"attachments,omitempty"`
	}
	content.Subject, content.Body.ContentType, content.Body.Content = card.Subject, "html", postHTML(card.Text)
	for _, f := range files {
		content.Body.Content += `<attachment id="` + f.id + `"></attachment>`
		content.Attachments = append(content.Attachments, fileRef{f.id, "reference", f.url, f.name})
	}
	return json.Marshal(content)
}
