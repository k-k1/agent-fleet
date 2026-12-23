package teamsx

import (
	"cmp"
	"context"
	"encoding/json"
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
	card, err := describeChat(ctx, g, id, in.Quote)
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
	ctx, cancel = context.WithTimeout(context.WithoutCancel(r.Context()), sendBudget(0))
	defer cancel()
	now, err := sameSignIn(ctx, g.grant)
	if err != nil {
		return postOut{}, err
	}
	if err := mayChat(ctx, now, chatSendScope); err != nil {
		return postOut{}, err
	}
	out, sent, err := send(ctx, now, card, nil, held.ID, nil)
	if sent.state == postUnknown {
		err = errChatUnknown
	}
	return out, err
}

// describeChat reads who is in the chat, and the quoted message, from Graph and never from the caller.
func describeChat(ctx context.Context, g *graph, id, quote string) (mcpreg.HeldPost, error) {
	card := mcpreg.HeldPost{TeamID: chatTeam, ChannelID: id, RootID: quote, Team: "Chat"}
	var chat struct {
		Topic string `json:"topic"`
	}
	if err := g.get(ctx, chatPath(id), &chat); err != nil {
		return card, err
	}
	members, more, err := collect[struct {
		Name      string `json:"displayName"`
		Email     string `json:"email"`
		UserID    string `json:"userId"`
		Directory string `json:"tenantId"`
	}](ctx, g, chatPath(id)+"/members", maxMembers)
	if err != nil {
		return card, err
	}
	if more {
		return card, inputError("this chat has too many people to show them on the confirmation")
	}
	to := &mcpreg.HeldChat{Topic: clip(chat.Topic, 300), People: []string{}}
	for _, m := range members {
		if m.UserID != "" && strings.EqualFold(m.UserID, g.grant.ObjectID) {
			continue
		}
		to.People = append(to.People, clip(cmp.Or(strings.TrimSpace(m.Name), m.Email, "?"), 300))
		to.Outside = to.Outside || !strings.EqualFold(m.Directory, g.grant.DirectoryID)
	}
	if len(to.People) == 0 {
		return card, inputError("nobody but the member is in this chat")
	}
	slices.Sort(to.People)
	if n := len(to.People) - maxChatPeople; n > 0 {
		to.People, to.More = to.People[:maxChatPeople], n
	}
	card.Chat, card.Channel = to, strings.Join(to.People, ", ")
	if to.More > 0 {
		card.Channel += ", …"
	}
	if to.Topic != "" {
		card.Channel = to.Topic + " (" + card.Channel + ")"
	}
	if quote == "" {
		return card, nil
	}
	var m graphMessage
	if err := g.get(ctx, chatPath(id)+"/messages/"+quote, &m); err != nil {
		return card, err
	}
	o := m.out()
	if m.Deleted != "" || o.Event {
		return card, inputError("this message was deleted or is not one a person wrote, so it cannot be quoted")
	}
	card.RootFrom, card.RootText = clip(o.From, 300), cmp.Or(excerpt(o.Text), "—")
	return card, nil
}
