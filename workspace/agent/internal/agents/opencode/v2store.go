package opencode

// Reading an opencode 2 conversation without its daemon.
//
// v2 keeps a conversation in session_v2 / session_message and never writes the v1 tables, and the
// state readers (v2state.go) go through the daemon's API. The daemon folds up when nothing depends
// on it, and a stopped session is not a dependent, so a stopped session's history would read as
// empty although every message is still in opencode.db. When the daemon cannot be reached the
// transcript is read from the store, read-only, and run through the same v2Turns as the API's
// answer: session_message.data is the API's message without its id and type, which are columns,
// except that an assistant message's content lives in session_part, one row per element (measured
// on 2.5.1, where data.content is [] beside those rows).
//
// The same store reader serves a --standalone Terminal session, whose private server af cannot
// reach (v2TargetFor). This leans on a private schema, which is why it is not the default where a
// daemon can answer. Anything the store cannot answer (the form list, the inbox, the running set)
// degrades to "nothing" because those only exist on a running server; the transcript alone infers
// which subagents run (v2running.go).

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"slices"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// errStoreSkipped is why a settle did not take a store reading (settleUsageV2).
var errStoreSkipped = errors.New("opencode store: a row could not be decoded")

var errV2Offline = errors.New("opencode api: reading from the store, no daemon")

// daemonGone: err is a failure to reach the daemon, or a connection cut while its answer was being
// read, and not an answer from it. A refusal (statusError) and a body that arrives whole and does
// not parse (an HTML page, a truncated JSON document, a changed contract) are answers: the store
// would show an older conversation than the one the daemon holds, or hide that its contract moved.
func daemonGone(err error) bool {
	if err == nil {
		return false
	}
	var ue *url.Error
	var ne net.Error
	var be bodyReadError
	return errors.Is(err, errV2Down) || errors.As(err, &ue) || errors.As(err, &ne) || errors.As(err, &be)
}

// v2Kid is a subagent's conversation: when it was created (messages older than that are copies;
// with its record gone, the time of the message that called it stands in), what it said, and
// whether the daemon listed it as running (for a store reading, markStoreRunning says).
type v2Kid struct {
	Born    int64
	Msgs    []v2Msg
	Running bool
}

// v2Conv is a conversation read as one unit, the target it came from, and its subagents'.
type v2Conv struct {
	T    apiTarget
	Info *v2SessionInfo
	Msgs []v2Msg
	Kids []v2Kid
	// Partial: a read of the store failed, so messages or content may be missing. It can be
	// shown; it must not be accounted.
	Partial bool
	// Unread and KidUnread: the daemon answered a read of the conversation's own messages, or of a
	// subagent's record or messages, with an error. Only a settle looks at them (settleUsageV2): it
	// reads the store for the first and logs the second.
	Unread, KidUnread bool
	// Running: the daemon listed the conversation itself as running when its subagents were read.
	// Only asked when it has subagents. The store says nothing about it: for a store reading,
	// markStoreRunning says.
	Running bool
	// ActiveUnknown: the daemon did not say what runs, so no mark means anything, and an ordinary
	// usage pass takes nothing of the reading (readUsageV2).
	ActiveUnknown bool
	// Skipped: the store left out a message or part row it could not decode. Unlike Partial it
	// does not hide the reading from a reader that shows it, and an ordinary pass may account it
	// (a row that never decodes would otherwise block a standalone session's usage for good); a
	// settle does not take the store's reading on it (settleUsageV2).
	Skipped bool
	// stamp identifies what was read, for turnsFor; 0 when any of it could not be read.
	stamp uint64
}

// readConv reads info's messages and its subagents' through t. Only an unreachable daemon is an
// error; any other failure leaves what was gathered, like the other readers.
func (t apiTarget) readConv(info *v2SessionInfo) (v2Conv, error) {
	c := v2Conv{T: t, Info: info}
	var msgStamp uint64
	var children []v2Child
	var running map[string]bool
	for again := true; ; again = false {
		var err error
		if c.Msgs, msgStamp, c.Skipped, err = t.messagesRead(info.ID); daemonGone(err) {
			return c, err
		}
		c.Partial = t.offline && err != nil
		c.Unread = !t.offline && err != nil
		children = v2Children(c.Msgs)
		// The store says nothing about what runs.
		if len(children) == 0 || t.offline {
			break
		}
		// Asked before the children's messages: one that ends in between is then only re-sent once.
		// Not from the cache, which can predate the child. A failed read leaves every child finished.
		running, err = t.activeNow()
		c.ActiveUnknown = err != nil
		// An execution or a compaction that ended between the two reads is not listed, while the
		// messages still lack its last figures: with no mark to hold them, the usage fold would
		// record them for good. Read once more, not until it agrees: a killed server leaves an
		// execution unended.
		if _, busy := busySince(c.Msgs); !again || !busy || c.Unread || c.ActiveUnknown || running[info.ID] {
			break
		}
	}
	whole := msgStamp != 0 && !c.Partial && !c.Unread
	var kidStamps []any
	c.Running = running[info.ID]
	for _, call := range children {
		child := call.ID
		k := v2Kid{Running: running[child]}
		ci, err := t.sessionInfo(child)
		if daemonGone(err) {
			return c, err
		}
		if err == nil {
			k.Born = ci.Time.Created
		} else {
			// Without the record there is no creation time, and a message copied from the parent
			// would be counted as the child's own. The child was created while the message that
			// called it ran, so nothing of its own is older than that message: what is, is a
			// copy. A copy made later than the call goes on being counted, as it was.
			k.Born = call.At + 1
		}
		// A child whose record is gone is not a failed read: it stays gone.
		c.Partial = c.Partial || (t.offline && err != nil && !errors.Is(err, statusError(http.StatusNotFound)))
		c.KidUnread = c.KidUnread || (!t.offline && err != nil && !errors.Is(err, statusError(http.StatusNotFound)))
		cm, stamp, skipped, err := t.messagesRead(child)
		if daemonGone(err) {
			return c, err
		}
		c.Skipped = c.Skipped || skipped
		c.Partial = c.Partial || (t.offline && err != nil)
		c.KidUnread = c.KidUnread || (!t.offline && err != nil && !errors.Is(err, statusError(http.StatusNotFound)))
		if err != nil && len(cm) == 0 {
			// A child that is gone stays gone; any other failure may pass by the next read.
			whole = whole && errors.Is(err, statusError(http.StatusNotFound))
			continue
		}
		whole = whole && err == nil && stamp != 0
		k.Msgs = cm
		c.Kids = append(c.Kids, k)
		kidStamps = append(kidStamps, []any{child, k.Born, k.Running, stamp})
	}
	if whole {
		c.stamp = stampOf(info.ID, info.Location.Directory, info.Time.Created, msgStamp, c.Running, kidStamps)
	}
	return c, nil
}

// conversation resolves the slot's conversation and reads it, subagents included, through the
// daemon. When the daemon cannot be reached at any step, everything is read again, whole, from the
// store: a partial answer from the API is never joined to the store's. The conversation carries the
// target every later read of it has to use.
func (t apiTarget) conversation(m session.Meta) (v2Conv, error) {
	info, err := t.v2Session(m)
	if err == nil && info != nil {
		var c v2Conv
		if c, err = t.readConv(info); !daemonGone(err) {
			return c, nil
		}
	}
	if !daemonGone(err) {
		return v2Conv{T: t, Info: info}, err
	}
	off := apiTarget{offline: true}
	info, err = off.v2Session(m)
	if err != nil || info == nil {
		return v2Conv{T: off, Info: info}, err
	}
	c, _ := off.readConv(info)
	return c, nil
}

// storeConversation is conversation id read from the store, never another one.
func storeConversation(id string) (v2Conv, error) {
	info, err := storeSessionByID(id)
	if err != nil {
		return v2Conv{}, err
	}
	return apiTarget{offline: true}.readConv(info)
}

// conversationByID reads conversation id and no other: through t, and from the store when the
// daemon cannot be reached or does not have it.
func (t apiTarget) conversationByID(id string) (v2Conv, error) {
	if !t.offline {
		info, err := t.sessionInfo(id)
		if err == nil {
			var c v2Conv
			if c, err = t.readConv(info); !daemonGone(err) {
				return c, nil
			}
		}
		if !daemonGone(err) && !errors.Is(err, statusError(http.StatusNotFound)) {
			return v2Conv{}, err
		}
	}
	return storeConversation(id)
}

// openV2Store opens the database the v2 opencode of this workspace writes.
func openV2Store() (*sql.DB, error) {
	db, ok := openRODB(dbPath())
	if !ok {
		return nil, errors.New("opencode store: not found")
	}
	return db, nil
}

const storeSessionCols = `SELECT id, COALESCE(parent_id, ''), COALESCE(agent, ''), COALESCE(model, ''),
	COALESCE(directory, ''), time_created, time_updated FROM session_v2`

func scanStoreSession(row interface{ Scan(...any) error }) (*v2SessionInfo, error) {
	var s v2SessionInfo
	var model string
	if err := row.Scan(&s.ID, &s.ParentID, &s.Agent, &model, &s.Location.Directory, &s.Time.Created, &s.Time.Updated); err != nil {
		return nil, err
	}
	_ = json.Unmarshal([]byte(model), &s.Model) // best-effort: only the model's name is shown
	return &s, nil
}

// storeSessionByID is one conversation's record; the not-found answer is the API's 404.
func storeSessionByID(id string) (*v2SessionInfo, error) {
	db, err := openV2Store()
	if err != nil {
		return nil, err
	}
	defer db.Close()
	s, err := scanStoreSession(db.QueryRow(storeSessionCols+` WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, statusError(http.StatusNotFound)
	}
	return s, err
}

// storeSession is v2Session on the store: the id recorded for the slot, else the newest root
// conversation in its directory that the slot can have opened. nil when there is none.
func storeSession(m session.Meta) (*v2SessionInfo, error) {
	if id := sids.Read(session.UUID(m.Dir, m.Name)); id != "" {
		switch s, err := storeSessionByID(id); {
		case err == nil:
			return s, nil
		case !errors.Is(err, statusError(http.StatusNotFound)):
			return nil, err
		}
	}
	db, err := openV2Store()
	if err != nil {
		return nil, err
	}
	defer db.Close()
	s, err := scanStoreSession(db.QueryRow(storeSessionCols+
		` WHERE directory = ? AND (parent_id IS NULL OR parent_id = '') AND time_created >= ?
		 ORDER BY time_updated DESC, id DESC LIMIT 1`, m.CWD(), metaCreatedMs(m)))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return s, err
}

// storeMessages reads a whole conversation, oldest first, as the API returns it.
func storeMessages(ses string) ([]v2Msg, error) {
	msgs, _, _, err := storeRead(ses)
	return msgs, err
}

// storeRead is storeMessages with the reading's stamp and whether it left a row out because it
// could not decode it. Such a row costs only itself to a reader that shows the conversation; a
// reader that accounts it has to know the reading lacks something (v2Conv.Skipped). A conversation
// whose rows sum up as they did is not read again.
func storeRead(ses string) (msgs []v2Msg, stamp uint64, skipped bool, err error) {
	db, err := openV2Store()
	if err != nil {
		return nil, 0, false, err
	}
	defer db.Close()
	// One read transaction, so a write between the queries cannot show a part twice or not at all
	// while opencode moves a message's inline content into rows, nor be summed up but not read.
	tx, err := db.Begin()
	if err != nil {
		return nil, 0, false, err
	}
	defer func() { _ = tx.Rollback() }()
	stamp = storeStamp(tx, ses)
	key := v2StoreKey{db: dbPath(), ses: ses}
	if e, ok := v2StoreReads.get(key); ok && stamp != 0 && e.stamp == stamp {
		return slices.Clone(e.msgs), stamp, e.skipped, nil
	}
	msgs, skipped, err = storeRows(tx, ses)
	capOutputs(msgs)
	if err != nil {
		return msgs, 0, skipped, err
	}
	if stamp != 0 {
		v2StoreReads.put(key, v2Stored{stamp: stamp, msgs: msgs, skipped: skipped}, msgsSize(msgs))
	}
	return slices.Clone(msgs), stamp, skipped, nil
}

// storeRows reads and decodes the conversation's rows.
func storeRows(tx *sql.Tx, ses string) (msgs []v2Msg, skipped bool, err error) {
	parts, partsSkipped, partsErr := storeParts(tx, ses)
	skipped = partsSkipped
	rows, err := tx.Query(`SELECT id, type, data FROM session_message WHERE session_id = ? ORDER BY seq`, ses)
	if err != nil {
		return nil, skipped, err
	}
	defer rows.Close()
	var out []v2Msg
	for rows.Next() {
		var id, typ, data string
		if err := rows.Scan(&id, &typ, &data); err != nil {
			return out, skipped, err
		}
		var msg v2Msg
		if json.Unmarshal([]byte(data), &msg) != nil {
			skipped = true // not a reason to show nothing, but a reason not to account the rest
			if typ != "idle" {
				continue
			}
			// The row's type alone says an execution ended; without it the conversation reads as
			// unfinished and every later row is held back (markStoreRunning).
			msg = v2Msg{}
		}
		msg.ID, msg.Type = id, typ
		if typ == "assistant" {
			msg.Content = joinContent(parts[id], msg.Content)
		}
		out = append(out, msg)
	}
	if err := rows.Err(); err != nil {
		return out, skipped, err
	}
	return out, skipped, partsErr
}

// storeHasParts is whether this store has the session_part table.
func storeHasParts(tx *sql.Tx) (bool, error) {
	var n int
	err := tx.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'session_part'`).Scan(&n)
	return n > 0, err
}

// storeParts is the conversation's session_part rows as content, by message id, in one query: the
// pollers read long conversations. A store without the table (an opencode that keeps content
// inline) has none. A row that does not parse is left out, and skipped says so.
func storeParts(tx *sql.Tx, ses string) (out map[string][]v2Content, skipped bool, err error) {
	if has, err := storeHasParts(tx); err != nil || !has {
		return nil, false, err
	}
	rows, err := tx.Query(`SELECT message_id, data FROM session_part WHERE session_id = ? ORDER BY message_id, ordinal`, ses)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	out = map[string][]v2Content{}
	for rows.Next() {
		var id, data string
		if err := rows.Scan(&id, &data); err != nil {
			return out, skipped, err
		}
		var c v2Content
		if json.Unmarshal([]byte(data), &c) != nil {
			skipped = true
			continue
		}
		out[id] = append(out[id], c)
	}
	return out, skipped, rows.Err()
}

// joinContent is a message's content from its rows and what is still inline: the rows first, then
// the inline elements, which is opencode's own order, all of them. The one exception is an inline
// tool call whose id a row has: the row is that call. Text and reasoning carry no id, and two equal
// ones are two elements.
func joinContent(parts, inline []v2Content) []v2Content {
	if len(parts) == 0 {
		return inline
	}
	out := parts
	for _, c := range inline {
		if c.Type == "tool" && c.ID != "" &&
			slices.ContainsFunc(parts, func(p v2Content) bool { return p.Type == "tool" && p.ID == c.ID }) {
			continue
		}
		out = append(out, c)
	}
	return out
}
