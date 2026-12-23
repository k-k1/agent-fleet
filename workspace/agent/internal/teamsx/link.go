package teamsx

import (
	"net/url"
	"regexp"
	"strings"
)

// messageRef names one message of a channel. Parent is the root the link claims for it, "" when the
// link names none.
type messageRef struct {
	Team, Channel, Message, Parent string
}

// inputError is a refusal of what the caller asked for, worded for the model.
type inputError string

func (e inputError) Error() string { return string(e) }

const (
	errChatLink       = inputError("this is a link to a chat, not to a channel thread. Chats are read with read_chat, if that tool is offered")
	errOtherDirectory = inputError("the link belongs to another Microsoft organization than the connected account")
	errNotLink        = inputError("this is not a link to a channel message. In Teams, use \"Copy link\" on the message; it starts with https://teams.microsoft.com/l/message/")
)

var (
	guidRE    = regexp.MustCompile(`^[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$`)
	channelRE = regexp.MustCompile(`^19:[A-Za-z0-9_-]{1,200}@thread\.(tacv2|skype)$`)
	messageRE = regexp.MustCompile(`^[0-9]{1,20}$`)

	linkHosts = map[string]bool{"teams.microsoft.com": true, "teams.cloud.microsoft": true}
)

const errNoTeam = inputError("the link does not name its team (groupId). Copy it again from the message in Teams, or give team, channel and message")

func checkTeam(id string) error {
	if !guidRE.MatchString(id) {
		return inputError("team must be the id from list_teams")
	}
	return nil
}

// checkChannel also keeps chats out: their ids end in @thread.v2 or @unq.gbl.spaces.
func checkChannel(id string) error {
	if !channelRE.MatchString(id) {
		return inputError("channel must be the id of a channel from list_channels")
	}
	return nil
}

func (m messageRef) check() error {
	if err := checkTeam(m.Team); err != nil {
		return err
	}
	if err := checkChannel(m.Channel); err != nil {
		return err
	}
	if !messageRE.MatchString(m.Message) || (m.Parent != "" && !messageRE.MatchString(m.Parent)) {
		return inputError("message must be the numeric id of a message")
	}
	return nil
}

// parseChannelLink reads "Get link to channel", which ends in the channel's name. ok is false for any
// other link.
func parseChannelLink(raw, directory string) (m messageRef, ok bool, _ error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "https" || u.User != nil || !linkHosts[strings.ToLower(u.Host)] {
		return m, false, nil
	}
	seg := strings.Split(strings.Trim(u.EscapedPath(), "/"), "/")
	if len(seg) < 3 || len(seg) > 4 || seg[0] != "l" || seg[1] != "channel" {
		return m, false, nil
	}
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil || len(q["groupId"]) != 1 || len(q["tenantId"]) > 1 {
		return m, true, errNotLink
	}
	if t := q.Get("tenantId"); t != "" && !strings.EqualFold(t, directory) {
		return m, true, errOtherDirectory
	}
	if m.Channel, err = url.PathUnescape(seg[2]); err != nil {
		return m, true, errNotLink
	}
	m.Team = q.Get("groupId")
	if checkTeam(m.Team) != nil || checkChannel(m.Channel) != nil {
		return m, true, errNotLink
	}
	return m, true, nil
}

// parseLink reads a Teams message link as data; nothing fetches it. directory is the connection's:
// a link into another one is refused rather than followed there.
func parseLink(raw, directory string) (messageRef, error) {
	var m messageRef
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "https" || u.User != nil || !linkHosts[strings.ToLower(u.Host)] {
		return m, errNotLink
	}
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return m, errNotLink
	}
	for _, k := range []string{"tenantId", "groupId", "parentMessageId", "context"} {
		if len(q[k]) > 1 {
			return m, inputError("the link names " + k + " more than once")
		}
	}
	// Split before unescaping, so an escaped slash stays inside its segment.
	seg := strings.Split(strings.Trim(u.EscapedPath(), "/"), "/")
	if len(seg) != 4 || seg[0] != "l" || seg[1] != "message" {
		return m, errNotLink
	}
	if m.Channel, err = url.PathUnescape(seg[2]); err != nil {
		return m, errNotLink
	}
	if m.Message, err = url.PathUnescape(seg[3]); err != nil {
		return m, errNotLink
	}
	if strings.Contains(strings.ToLower(strings.ReplaceAll(q.Get("context"), " ", "")), `"contexttype":"chat"`) ||
		strings.HasSuffix(m.Channel, "@thread.v2") || strings.HasSuffix(m.Channel, "@unq.gbl.spaces") {
		return m, errChatLink
	}
	if t := q.Get("tenantId"); t != "" && !strings.EqualFold(t, directory) {
		return m, errOtherDirectory
	}
	m.Team, m.Parent = q.Get("groupId"), q.Get("parentMessageId")
	if m.Team == "" {
		return m, errNoTeam
	}
	if m.check() != nil {
		return m, errNotLink
	}
	return m, nil
}
