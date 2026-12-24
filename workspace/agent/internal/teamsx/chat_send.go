package teamsx

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpreg"
)

// Messages to other people's chats (ADR 0154 decision 10). Each one waits for the member's card, also
// where a schedule's permission lets posts out without one.

const (
	// ToolChat sends to a chat the member already has.
	ToolChat = "send_to_chat"
	// chatTeam stands where a channel has its team: on the card, in the audit and in the record.
	chatTeam = "chat"
	// maxMembers is above what Teams lets into a group chat.
	maxMembers = 2000
)

var (
	errChatRun     = postError{http.StatusForbidden, "teams_post_not_permitted", "a scheduled run that posts without a confirmation cannot send to other people's chats. Nothing was sent"}
	errChatChanged = postError{http.StatusConflict, "teams_chat_changed", "the people in this chat, or the quoted message, changed while the message waited for confirmation, so it was not sent. Tell the member; they can ask for it again to see the chat as it is now"}
	errChatUnknown = postError{http.StatusBadGateway, "teams_post_unknown", "the message may or may not have arrived: Microsoft's answer was lost. Do NOT send it again. Tell the member to look in the chat"}
)

type chatIn struct {
	Chat  string `json:"chat"`
	Quote string `json:"quote"`
	Text  string `json:"text"`
}

// quoteReply is Graph's request for a message that quotes others.
type quoteReply struct {
	MessageIDs []string        `json:"messageIds"`
	Reply      json.RawMessage `json:"replyMessage"`
}

// HandleChatSend — POST /connections/teams/chat, for `mcp-run teams`. Like HandlePost it answers once
// the message was sent or the card ended another way.
func HandleChatSend(w http.ResponseWriter, r *http.Request) { answerSend(w, r, sendToChat) }

func sendToChat(r *http.Request, in chatIn) (postOut, error) {
	_, text, err := checkText(postIn{Text: in.Text})
	if err != nil {
		return postOut{}, err
	}
	if in.Quote != "" && !messageRE.MatchString(in.Quote) {
		return postOut{}, inputError("quote must be the id of a message from read_chat")
	}
	if name, _ := callerSession(r); name != "" {
		if _, open := openRun(name); open {
			return postOut{}, errChatRun
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), postPrepare)
	defer cancel()
	g, err := newGraph(ctx)
	if err != nil {
		return postOut{}, err
	}
	// Reading is needed too: the card names the people and shows the quoted message.
	for _, scope := range []string{chatReadScope, chatSendScope} {
		if err := mayChat(ctx, g.grant, scope); err != nil {
			return postOut{}, err
		}
	}
	id, err := chatRef(in.Chat, g.grant.DirectoryID)
	if err != nil {
		return postOut{}, err
	}
	if id == selfChat {
		return postOut{}, inputError("this is the member's chat with themselves; use send_to_self")
	}
	card, shown, err := describeChat(ctx, g, id, in.Quote)
	if err != nil {
		return postOut{}, err
	}
	card.Account, card.Text, card.HTML = accountLabel(&g.grant), text, postHTML(text)
	done, err := waitOnce(strings.Join([]string{chatTeam, id, in.Quote, text}, "\x00"))
	if err != nil {
		return postOut{}, err
	}
	defer done()
	held, err := askMember(r, ToolChat, struct {
		Chat  string `json:"chat"`
		Quote string `json:"quote,omitempty"`
		Text  string `json:"text"`
	}{card.Channel, card.RootText, text}, card)
	if err != nil {
		return postOut{}, err
	}

	// Approved: the caller leaving no longer stops it.
	ctx, cancel = context.WithTimeout(context.WithoutCancel(r.Context()), sendBudget(0)+readBudget)
	defer cancel()
	now, err := sameSignIn(ctx, g.grant)
	if err != nil {
		return postOut{}, err
	}
	if err := mayChat(ctx, now, chatSendScope); err != nil {
		return postOut{}, err
	}
	// The yes was for the people and the quote on the card. Graph takes no condition with a message, so
	// what changes between this and the send is not noticed.
	g.grant = now
	_, found, err := describeChat(ctx, g, id, in.Quote)
	if err != nil {
		return postOut{}, err
	}
	if found != shown {
		return postOut{}, errChatChanged
	}
	out, sent, err := send(ctx, now, card, nil, held.ID, false, nil)
	if sent.state == postUnknown {
		err = errChatUnknown
	}
	return out, err
}

type chatMember struct {
	// ID is the membership's, which everybody has; a caller from outside Microsoft 365 has no UserID.
	ID        string   `json:"id"`
	Name      string   `json:"displayName"`
	Email     string   `json:"email"`
	UserID    string   `json:"userId"`
	Directory string   `json:"tenantId"`
	Roles     []string `json:"roles"`
}

type chatMembers []chatMember

func readMembers(ctx context.Context, g *graph, id string) (chatMembers, error) {
	all, more, err := collect[chatMember](ctx, g, chatPath(id)+"/members", maxMembers)
	if err == nil && more {
		err = inputError("this chat has too many people to show them on the confirmation")
	}
	return all, err
}

// ids tells whether two readings of a chat found the same people.
func (ms chatMembers) ids() string {
	var ids []string
	for _, m := range ms {
		ids = append(ids, strings.ToLower(cmp.Or(m.UserID, m.ID)))
	}
	slices.Sort(ids)
	return strings.Join(ids, "\n")
}

// label names a person with their address, or their id where Graph gives none: two people can share a
// name.
func (m chatMember) label() string {
	name, email := clip(strings.TrimSpace(m.Name), 300), clip(strings.TrimSpace(m.Email), 300)
	if email == "" {
		email = "ID: " + clip(cmp.Or(m.UserID, m.ID, "?"), 300)
	}
	if name == "" || name == email {
		return email
	}
	return name + " (" + email + ")"
}

// describeChat reads who is in the chat, and the quoted message, from Graph and never from the caller.
// state is what a second reading is compared by before the send: the people, and the quoted text.
func describeChat(ctx context.Context, g *graph, id, quote string) (card mcpreg.HeldPost, state string, _ error) {
	card = mcpreg.HeldPost{TeamID: chatTeam, ChannelID: id, RootID: quote, Team: "Chat"}
	var chat struct {
		Topic string `json:"topic"`
	}
	if err := g.get(ctx, chatPath(id), &chat); err != nil {
		return card, "", err
	}
	members, err := readMembers(ctx, g, id)
	if err != nil {
		return card, "", err
	}
	state = members.ids()
	to := &mcpreg.HeldChat{Topic: clip(chat.Topic, 300), People: []string{}}
	for _, m := range members {
		if m.UserID != "" && strings.EqualFold(m.UserID, g.grant.ObjectID) {
			continue
		}
		to.People = append(to.People, m.label())
		to.Outside = to.Outside || slices.Contains(m.Roles, "guest") || !strings.EqualFold(m.Directory, g.grant.DirectoryID)
	}
	if len(to.People) == 0 {
		return card, "", inputError("nobody but the member is in this chat")
	}
	slices.Sort(to.People)
	if n := len(to.People) - maxChatPeople; n > 0 {
		to.People, to.More = to.People[:maxChatPeople], n
	}
	// An older Console shows Channel alone, in whichever language it speaks.
	card.Chat, card.Channel = to, strings.Join(to.People, ", ")
	if to.More > 0 {
		card.Channel += fmt.Sprintf(" +%d", to.More)
	}
	if to.Topic != "" {
		card.Channel = to.Topic + ": " + card.Channel
	}
	if to.Outside {
		card.Channel += " [組織外の人がいる可能性があります / may include people outside your organization]"
	}
	if quote == "" {
		return card, state, nil
	}
	var m graphMessage
	if err := g.get(ctx, chatPath(id)+"/messages/"+quote, &m); err != nil {
		return card, "", err
	}
	state += "\x00" + m.Edited + "\x00" + m.Body.Content
	o := m.out()
	if m.Deleted != "" || o.Event {
		return card, "", inputError("this message was deleted or is not one a person wrote, so it cannot be quoted")
	}
	card.RootFrom, card.RootText = clip(o.From, 300), cmp.Or(excerpt(o.Text), "—")
	return card, state, nil
}
