package mcpreg

import (
	"encoding/json"
	"net/http"
	"time"
)

// Posts to Microsoft Teams wait in the same list as the relay's held calls (ADR 0154 decision 5):
// one place where the Console asks, one answer route that takes only the member's own request.

// HeldPost is where a post goes, as whom, and exactly what it says.
type HeldPost struct {
	// TeamID, ChannelID and RootID name the destination for the audit; the names beside them are
	// Microsoft's, read by the Agent.
	TeamID    string `json:"teamId"`
	ChannelID string `json:"channelId"`
	RootID    string `json:"rootId,omitempty"`
	Team      string `json:"team"`
	Channel   string `json:"channel"`
	// Chat is set for a message to a chat. TeamID is then "chat", ChannelID the chat, RootID the
	// message it quotes, and Channel names the people for a Console that does not know chats.
	Chat *HeldChat `json:"chat,omitempty"`
	// Shared says people outside the team can read the channel.
	Shared bool `json:"shared,omitempty"`
	// RootFrom, RootSubject and RootText show the thread a reply goes to. The last two are excerpts,
	// and RootText starts with RootSubject.
	RootFrom    string `json:"rootFrom,omitempty"`
	RootSubject string `json:"rootSubject,omitempty"`
	RootText    string `json:"rootText,omitempty"`
	Account     string `json:"account"`
	Subject     string `json:"subject,omitempty"`
	// Text is the Markdown the caller wrote, and HTML what it becomes: exactly what is sent.
	Text string `json:"text"`
	HTML string `json:"html,omitempty"`
	// Files go with the post, in this order.
	Files []HeldFile `json:"files,omitempty"`
	// RepliesUntil (RFC 3339) makes this the question whether the session may answer the mentions of the
	// member in the channel without asking again until then. Nothing is posted by a yes, and Text says the
	// same for a Console that does not know the field.
	RepliesUntil string `json:"repliesUntil,omitempty"`
	// FileCount is all of Files that the audit may see.
	FileCount int `json:"-"`
}

// HeldChat is who receives a message to a chat.
type HeldChat struct {
	// Topic is a group's name, if it has one.
	Topic string `json:"topic,omitempty"`
	// People are the others in the chat, each with an address or id, and More counts those left out of the list.
	People []string `json:"people"`
	More   int      `json:"more,omitempty"`
	// Outside says that somebody in it is a guest or belongs to another organization, or that this is not known.
	Outside bool `json:"outside,omitempty"`
}

// HeldFile is a file of the workspace that goes with a post.
type HeldFile struct {
	Name string `json:"name"`
	// Path opens the file in the Console's file view.
	Path string `json:"path"`
	Size int64  `json:"size"`
}

func (p *HeldPost) size() int {
	if p == nil {
		return 0
	}
	lists := 0
	for _, f := range p.Files {
		lists += elicitItemCost + len(f.Name) + len(f.Path)
	}
	if p.Chat != nil {
		lists += len(p.Chat.Topic)
		for _, name := range p.Chat.People {
			lists += elicitItemCost + len(name)
		}
	}
	return lists + elicitItemCost + len(p.TeamID) + len(p.ChannelID) + len(p.RootID) + len(p.Team) + len(p.Channel) +
		len(p.RootFrom) + len(p.RootSubject) + len(p.RootText) + len(p.Account) + len(p.Subject) + len(p.Text) + len(p.HTML)
}

// place is the destination alone, which is all the audit may see.
func (p *HeldPost) place() *HeldPost {
	if p == nil {
		return nil
	}
	return &HeldPost{TeamID: p.TeamID, ChannelID: p.ChannelID, RootID: p.RootID, RepliesUntil: p.RepliesUntil, FileCount: len(p.Files)}
}

// HoldEnd is how a held post's card ended.
type HoldEnd int

const (
	HoldApproved HoldEnd = iota
	HoldDeclined
	HoldTimedOut
	// HoldGone: the caller gave up.
	HoldGone
	// HoldClosed: CloseHeld ended it.
	HoldClosed
)

// HoldPost puts a post to the member and waits for the first ending. Only HoldApproved may be
// followed by a send. args is the tool's own argument JSON, for a Console that does not know posts.
// An error means nobody was asked.
func HoldPost(r *http.Request, server ServerDef, tool string, args json.RawMessage, post HeldPost) (HoldEnd, PendingElicitation, error) {
	ctx := r.Context()
	call := elicitCall{tool: tool, params: map[string]json.RawMessage{"arguments": args}, post: &post}
	p, err := elicitations.reserve(ctx, server, "", call, inputRequired{inputs: []ElicitInput{}})
	if err != nil {
		return HoldDeclined, PendingElicitation{}, err
	}
	defer elicitations.remove(p.ID)
	name, verified := callerSession(r, "")
	if ctx.Err() != nil {
		return HoldGone, PendingElicitation{}, nil
	}
	elicitations.publish(p.ID, name, verified)
	held := p.PendingElicitation.clone()
	held.Session, held.SessionVerified = name, verified
	noticeHeld(held)
	timeout := time.NewTimer(time.Until(p.Deadline))
	defer timeout.Stop()
	// Whoever takes the entry off the list first decides: when it is already gone, the member's
	// answer is in the channel.
	end := HoldGone
	select {
	case a := <-p.answer:
		return a.end(), held, nil
	case <-timeout.C:
		end = HoldTimedOut
	case <-ctx.Done():
	}
	if elicitations.take(p.ID) {
		return end, held, nil
	}
	return (<-p.answer).end(), held, nil
}

func (a ElicitAnswer) end() HoldEnd {
	switch {
	case a.closed:
		return HoldClosed
	case a.Decline:
		return HoldDeclined
	}
	return HoldApproved
}

// CloseHeld ends every waiting call of one server, as when the account it would use is gone.
func CloseHeld(serverID string) {
	s := elicitations
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, p := range s.pending {
		if p.ServerID == serverID {
			s.bytes -= p.size
			delete(s.pending, id)
			p.answer <- ElicitAnswer{Decline: true, closed: true}
		}
	}
}
