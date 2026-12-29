package opencode

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

var _ agents.FinalAnswerReader = agentImpl{}

// finalAnswerTail is how many of the newest messages are read; one execution's end needs a few.
const finalAnswerTail = 20

// FinalAnswer reads the conversation's newest idle message, which opencode writes when an execution
// ends and which says how, and the assistant message right before it.
//
// Only the conversation recorded for the slot is read. The fallback of v2Session, the newest one in
// the directory, can be another session's.
func (agentImpl) FinalAnswer(m session.Meta) (agents.FinalAnswer, bool) {
	sid := session.UUID(m.Dir, m.Name)
	id := sids.Read(sid)
	if id == "" {
		return agents.FinalAnswer{}, true
	}
	t := v2TargetFor(m)
	msgs, whole, err := t.newestMessages(id, finalAnswerTail)
	if err != nil {
		return agents.FinalAnswer{}, false
	}
	ans, ok := finalAnswerV2(msgs, whole)
	if ans.Text == "" {
		return ans, ok
	}
	// In a terminal the user can open another conversation, and its first turn can run before the
	// pane has recorded it for the slot.
	if m.Driver != session.DriverManaged {
		moved, err := t.unclaimedSince(m, id, ans.At)
		if err != nil {
			return agents.FinalAnswer{}, false
		}
		if moved {
			return agents.FinalAnswer{}, true
		}
	}
	if sids.Read(sid) != id {
		return agents.FinalAnswer{}, true
	}
	return ans, ok
}

// unclaimedSince reports a root conversation of the slot's directory, other than id, that was made
// after at and that no other session is known to own. The store does not say who owns one.
func (t apiTarget) unclaimedSince(m session.Meta, id string, at time.Time) (bool, error) {
	if !t.offline {
		var w struct {
			Data []struct {
				v2SessionInfo
				Metadata map[string]json.RawMessage `json:"metadata"`
			} `json:"data"`
		}
		err := t.get("/api/session?limit=100&order=desc&directory="+url.QueryEscape(m.CWD()), &w)
		if err != nil && !daemonGone(err) {
			return false, err
		}
		if err == nil {
			own, _ := json.Marshal(session.UUID(m.Dir, m.Name))
			for _, s := range w.Data {
				if s.ID == id || s.ParentID != "" || s.Time.Created < at.UnixMilli() {
					continue
				}
				owner, tagged := s.Metadata[metaSID]
				_, managed := s.Metadata[metaManaged]
				if string(owner) == string(own) || !tagged && !managed {
					return true, nil
				}
			}
			return false, nil
		}
	}
	db, err := openV2Store()
	if err != nil {
		return false, err
	}
	defer db.Close()
	var n int
	err = db.QueryRow(`SELECT COUNT(*) FROM session_v2 WHERE directory = ? AND id <> ?
		AND (parent_id IS NULL OR parent_id = '') AND time_created >= ?`, m.CWD(), id, at.UnixMilli()).Scan(&n)
	return n > 0, err
}

// newestMessages is the last n messages of conversation id, oldest first; whole says that there are
// no older ones. The store is read when the daemon is gone or does not have the conversation.
func (t apiTarget) newestMessages(id string, n int) (msgs []v2Msg, whole bool, err error) {
	if !t.offline {
		p, err := t.page(sessionPath(id) + "/message?order=desc&limit=" + strconv.Itoa(n))
		if err == nil {
			msgs = slices.Clone(p.msgs) // the page is shared with the cache
			slices.Reverse(msgs)
			return msgs, len(msgs) < n, nil
		}
		if !daemonGone(err) && !errors.Is(err, statusError(http.StatusNotFound)) {
			return nil, false, err
		}
	}
	if _, err := storeSessionByID(id); err != nil {
		return nil, false, err
	}
	msgs, err = storeNewest(id, n)
	return msgs, len(msgs) < n, err
}

// msgUnreadable stands for a stored message that does not decode.
const msgUnreadable = "unreadable"

// storeNewest is newestMessages on the store.
func storeNewest(id string, n int) ([]v2Msg, error) {
	db, err := openV2Store()
	if err != nil {
		return nil, err
	}
	defer db.Close()
	tx, err := db.Begin() // one reading of messages and parts, as in storeRead
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	hasParts, err := storeHasParts(tx)
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(`SELECT id, type, data FROM session_message WHERE session_id = ? ORDER BY seq DESC LIMIT ?`, id, n)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var msgs []v2Msg
	for rows.Next() {
		var mid, typ, data string
		if err := rows.Scan(&mid, &typ, &data); err != nil {
			return nil, err
		}
		var msg v2Msg
		if json.Unmarshal([]byte(data), &msg) != nil {
			typ = msgUnreadable
		}
		msg.ID, msg.Type = mid, typ
		msgs = append(msgs, msg)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range msgs {
		if msgs[i].Type != "assistant" || !hasParts {
			continue
		}
		parts, ok, err := storeMessageParts(tx, id, msgs[i].ID)
		if err != nil {
			return nil, err
		}
		if !ok {
			msgs[i].Type = msgUnreadable
		}
		msgs[i].Content = joinContent(parts, msgs[i].Content)
	}
	slices.Reverse(msgs)
	return msgs, nil
}

// storeMessageParts is one message's rows as content; ok=false when one does not decode.
func storeMessageParts(tx *sql.Tx, ses, msg string) (parts []v2Content, ok bool, err error) {
	rows, err := tx.Query(`SELECT data FROM session_part WHERE session_id = ? AND message_id = ? ORDER BY ordinal`, ses, msg)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	ok = true
	for rows.Next() {
		var data string
		if err := rows.Scan(&data); err != nil {
			return nil, false, err
		}
		var c v2Content
		if json.Unmarshal([]byte(data), &c) != nil {
			ok = false
			continue
		}
		parts = append(parts, c)
	}
	return parts, ok, rows.Err()
}

// finalAnswerV2 is the verdict over the newest messages; ok=false when one that matters cannot be
// read, or when they ran out first and are not the whole conversation.
func finalAnswerV2(msgs []v2Msg, whole bool) (ans agents.FinalAnswer, ok bool) {
	var end *v2Msg
	for i := len(msgs) - 1; i >= 0; i-- {
		msg := &msgs[i]
		switch msg.Type {
		case "system", "model-switched", "agent-switched":
			continue // written beside the turns, by a switch or a notice
		case msgUnreadable:
			return agents.FinalAnswer{}, false
		case "idle":
			if end != nil {
				return agents.FinalAnswer{}, true
			}
			// This ends a compaction, not an answer. One the user asked for is an execution of its
			// own and leaves the turn before it as it was; one inside a turn has no idle before it,
			// so nothing is quoted.
			if i > 0 && msgs[i-1].Type == "compaction" {
				i--
				continue
			}
			if msg.Outcome != "succeeded" || msg.Error != nil || msg.Time.Created == 0 {
				return agents.FinalAnswer{}, true
			}
			end = msg
			continue
		}
		// "stop" is the one finish that says the model had nothing left to do: "length" is a text
		// that was cut off, "tool-calls" one said on the way.
		if end == nil || msg.Type != "assistant" || msg.Error != nil || msg.Time.Completed == 0 || msg.Finish != "stop" {
			return agents.FinalAnswer{}, true
		}
		text := closingText(msg.Content)
		if text == "" {
			return agents.FinalAnswer{}, true
		}
		return agents.FinalAnswer{Text: text, At: time.UnixMilli(end.Time.Created)}, true
	}
	return agents.FinalAnswer{}, whole
}

// closingText is the text content ends on: what stands before a tool call was said on the way.
func closingText(content []v2Content) string {
	var out []string
	for _, c := range content {
		switch c.Type {
		case "text":
			if strings.TrimSpace(c.Text) != "" {
				out = append(out, c.Text)
			}
		case "tool":
			out = nil
		}
	}
	return strings.Join(out, "\n\n")
}
