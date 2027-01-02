package chatx

import (
	"context"
	"errors"
	"slices"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// chatNotOffered are the kinds that do not run assistant chats, although they have a backend:
// the tools such a chat can use cannot be limited yet. Removing an entry offers the kind again
// everywhere (the Console follows the kind catalogue's assistantChat). One-shots and sessions do
// not look at this.
var chatNotOffered = map[string]bool{session.KindCursor: true}

// ChatOffered reports whether kind may run an assistant chat turn, as far as this switch goes.
func ChatOffered(kind string) bool { return !chatNotOffered[kind] }

// ErrChatNotOffered answers a turn that only a kind that is not offered could have run.
var ErrChatNotOffered = errors.New("cursor is not offered for assistant chats; sign in to claude, codex, opencode or agy under Settings > Agents")

// notOfferedChat refuses a turn without being any agent's backend, so that no agent's own
// switch or route answers for it instead.
type notOfferedChat struct{}

func (notOfferedChat) Send(context.Context, *ChatConversation, string) (string, error) {
	return "", ErrChatNotOffered
}

func (notOfferedChat) kind() string { return "" }

// offeredOrder is order without the kinds that are not offered.
func offeredOrder(order []string) []string {
	return slices.DeleteFunc(slices.Clone(order), func(k string) bool { return !ChatOffered(k) })
}

// onlyNotOffered reports whether the turn of a conversation pinned to pinned has nowhere to go
// because of the switch: no offered backend of order is signed in, and the pin or a signed-in
// backend is one that is not offered.
func onlyNotOffered(pinned string, order []string) bool {
	if slices.ContainsFunc(offeredOrder(order), headlessAgentAvailable) {
		return false
	}
	return !ChatOffered(pinned) || slices.ContainsFunc(order, func(k string) bool { return !ChatOffered(k) && headlessAgentAvailable(k) })
}
