package opencode

// Reusing the previous reading of a conversation.
//
// A poll reads the whole conversation, tool outputs included, from the daemon's API or from
// opencode.db. Nearly always nothing, or only the newest message, has changed since the last one,
// so decoding it all again costs CPU and allocations in proportion to the history (measured: 500
// messages with 50 KB of output each, about 0.6 s and 300 MB per read). So:
//   - a tool output is cut to what is shown as soon as it is decoded (capOutputs);
//   - a page of the API, or a stored conversation, that has not changed is not decoded again;
//   - when nothing at all has changed, the turns are not rebuilt either (turnsFor).
//
// The API offers no cheaper "has anything changed" than the answer itself, so a page is still
// fetched every time and compared by hash: the same bytes decode to the same messages, so this
// path cannot serve an older reading. The store's rows are summed up without being read instead
// (storeStamp).
//
// Cached messages are shared between readers: they are read-only.

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"hash/maphash"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpreg"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
)

// v2CacheIdle is how long an entry nothing has read is kept: longer than any poller's interval,
// short enough that conversations nobody is looking at leave the Agent's heap.
//
// v2CacheBytes bounds each cache besides: the search index and the overview cards read every
// conversation of the workspace once, stopped ones too, and must not leave them all in the heap.
// Past it the least recently read go, and are simply decoded again.
const (
	v2CacheIdle  = 10 * time.Minute
	v2CacheBytes = 32 << 20
)

type recentCache[K comparable, V any] struct {
	mu    sync.Mutex
	m     map[K]*recentEntry[V]
	bytes int
	swept time.Time
}

type recentEntry[V any] struct {
	v    V
	size int
	used time.Time
}

func (c *recentCache[K, V]) get(k K) (v V, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	c.sweep(now)
	e := c.m[k]
	if e == nil {
		return v, false
	}
	e.used = now
	return e.v, true
}

// put keeps v under k; size is what it holds, near enough.
func (c *recentCache[K, V]) put(k K, v V, size int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	c.sweep(now)
	if c.m == nil {
		c.m = map[K]*recentEntry[V]{}
	}
	c.drop(k)
	// One entry over the whole budget is not kept: it would only push out all the others.
	if size > v2CacheBytes {
		return
	}
	for c.bytes+size > v2CacheBytes {
		var oldest K
		var at time.Time
		for key, e := range c.m {
			if at.IsZero() || e.used.Before(at) {
				oldest, at = key, e.used
			}
		}
		c.drop(oldest)
	}
	c.m[k] = &recentEntry[V]{v: v, size: size, used: now}
	c.bytes += size
}

// drop forgets k. The caller holds c.mu.
func (c *recentCache[K, V]) drop(k K) {
	if e := c.m[k]; e != nil {
		c.bytes -= e.size
		delete(c.m, k)
	}
}

// sweep drops idle entries, at most once a minute. The caller holds c.mu.
func (c *recentCache[K, V]) sweep(now time.Time) {
	if now.Sub(c.swept) < time.Minute {
		return
	}
	c.swept = now
	for k, e := range c.m {
		if now.Sub(e.used) > v2CacheIdle {
			c.drop(k)
		}
	}
}

// msgsSize is what decoded messages hold: their strings and a fixed cost for each struct.
func msgsSize(msgs []v2Msg) int {
	n := 0
	for i := range msgs {
		n += 512 + len(msgs[i].Text)
		for _, c := range msgs[i].Content {
			n += 256 + len(c.Text) + len(c.State.Input)
			for _, b := range c.State.Content {
				n += len(b.Text)
			}
		}
	}
	return n
}

// turnsSize is msgsSize for turns.
func turnsSize(turns []transcript.Turn) int {
	n := 0
	for i := range turns {
		n += 512 + len(turns[i].Text)
		for _, p := range turns[i].Parts {
			n += 512 + len(p.Text) + len(p.Output) + len(p.Prompt) + len(p.Answer)
			for _, e := range p.Edits {
				n += len(e.Old) + len(e.New)
			}
		}
	}
	return n
}

var v2Seed = maphash.MakeSeed()

// stampOf is one hash over values; a stamp of 0 elsewhere means "unknown, do not reuse".
func stampOf(values ...any) uint64 {
	var h maphash.Hash
	h.SetSeed(v2Seed)
	for _, v := range values {
		b, _ := json.Marshal(v)
		h.Write(b)
		h.WriteByte(0)
	}
	return h.Sum64()
}

// --- decoded messages -----------------------------------------------------------

// capOutputs cuts each tool output to what a turn shows (transcript.CapOutput), so that neither
// building the turns nor the cache pays for the rest. A question's answer, a generated image's
// result and a subagent's wrapped report are parsed out of the whole text, so those stay whole.
func capOutputs(msgs []v2Msg) {
	for i := range msgs {
		for j := range msgs[i].Content {
			c := &msgs[i].Content[j]
			if c.Type != "tool" || c.Name == "question" || c.Name == "subagent" ||
				mcpreg.IsAFToolName(c.Name, transcript.GenerateImageTool) {
				continue
			}
			whole := c.outputText()
			if cut := transcript.CapOutput(whole); len(cut) < len(whole) {
				// Cloned: a merely trimmed cut would keep the whole output alive.
				c.State.Content = []v2ToolBlock{{Type: "text", Text: strings.Clone(cut)}}
			}
		}
	}
}

type v2PageKey struct{ addr, path string }

// v2Page is one decoded page of a message listing and the hash of the bytes it came from.
type v2Page struct {
	sum  uint64
	msgs []v2Msg
	next string
}

var v2Pages recentCache[v2PageKey, v2Page]

// v2Bodies holds the buffers pages are read into: an unchanged page is read and thrown away, and
// decoding copies out of the buffer.
var v2Bodies = sync.Pool{New: func() any { return new(bytes.Buffer) }}

// page is one page of a message listing, decoded once per content.
func (t apiTarget) page(path string) (v2Page, error) {
	buf := v2Bodies.Get().(*bytes.Buffer)
	// A buffer grown past the cache's own bound is left to the collector.
	defer func() {
		if buf.Cap() <= v2CacheBytes {
			v2Bodies.Put(buf)
		}
	}()
	buf.Reset()
	if err := t.getBody(path, buf); err != nil {
		return v2Page{}, err
	}
	body := buf.Bytes()
	key := v2PageKey{t.Addr, path}
	sum := maphash.Bytes(v2Seed, body)
	if p, ok := v2Pages.get(key); ok && p.sum == sum {
		return p, nil
	}
	var w struct {
		Data   []v2Msg `json:"data"`
		Cursor struct {
			Next string `json:"next"`
		} `json:"cursor"`
	}
	if err := json.Unmarshal(body, &w); err != nil {
		return v2Page{}, err
	}
	capOutputs(w.Data)
	p := v2Page{sum: sum, msgs: w.Data, next: w.Cursor.Next}
	v2Pages.put(key, p, msgsSize(p.msgs))
	return p, nil
}

// --- stored conversations -------------------------------------------------------

type v2StoreKey struct{ db, ses string }

type v2Stored struct {
	stamp   uint64
	msgs    []v2Msg
	skipped bool
}

var v2StoreReads recentCache[v2StoreKey, v2Stored]

// storeStamp identifies a conversation's rows without reading their content: each row's key,
// time_updated and data length. opencode moves time_updated when it writes a message or part row,
// and octet_length is answered from the record's header. Row by row, so that changes in two rows
// cannot make up for each other. 0 when the store cannot be asked this.
func storeStamp(tx *sql.Tx, ses string) uint64 {
	var h maphash.Hash
	h.SetSeed(v2Seed)
	if !hashRows(tx, &h, `SELECT id, seq, time_updated, octet_length(data) FROM session_message
		WHERE session_id = ? ORDER BY seq`, ses) {
		return 0
	}
	has, err := storeHasParts(tx)
	if err != nil {
		return 0
	}
	if has && !hashRows(tx, &h, `SELECT message_id, ordinal, time_updated, octet_length(data) FROM session_part
		WHERE session_id = ? ORDER BY message_id, ordinal`, ses) {
		return 0
	}
	return h.Sum64()
}

// hashRows adds the rows of a query of one key and three numbers to h; false when it failed.
func hashRows(tx *sql.Tx, h *maphash.Hash, query, ses string) bool {
	rows, err := tx.Query(query, ses)
	if err != nil {
		return false
	}
	defer rows.Close()
	var line []byte
	for rows.Next() {
		var key sql.RawBytes
		var a, b, c int64
		if err := rows.Scan(&key, &a, &b, &c); err != nil {
			return false
		}
		line = append(line[:0], key...)
		for _, n := range [3]int64{a, b, c} {
			line = strconv.AppendInt(append(line, ' '), n, 10)
		}
		h.Write(append(line, '\n'))
	}
	// Between the tables, so a row cannot move from one to the other unnoticed.
	h.WriteByte(0)
	return rows.Err() == nil
}

// --- turns ----------------------------------------------------------------------

type v2TurnsKey struct{ addr, db, ses string }

type v2Turned struct {
	stamp uint64
	win   map[string]int
	turns []transcript.Turn
}

var v2TurnReads recentCache[v2TurnsKey, v2Turned]

// turnsFor is v2Turns for the transcript, not rebuilt while the conversation and the declared
// model windows read the same. The answer is the caller's own: /messages rewrites turns in place.
func turnsFor(c v2Conv) []transcript.Turn {
	if c.stamp == 0 {
		return v2Turns(c, false)
	}
	key := v2TurnsKey{addr: c.T.Addr, ses: c.Info.ID}
	if c.T.offline {
		key.db = dbPath()
	}
	win := modelWindows()
	if e, ok := v2TurnReads.get(key); ok && e.stamp == c.stamp && maps.Equal(e.win, win) {
		return cloneTurns(e.turns)
	}
	turns := v2Turns(c, false)
	v2TurnReads.put(key, v2Turned{stamp: c.stamp, win: win, turns: turns}, turnsSize(turns))
	return cloneTurns(turns)
}

// cloneTurns copies turns down to every slice a reader could write into.
func cloneTurns(in []transcript.Turn) []transcript.Turn {
	out := slices.Clone(in)
	for i := range out {
		out[i].Parts = slices.Clone(out[i].Parts)
		for j := range out[i].Parts {
			p := &out[i].Parts[j]
			p.Files = slices.Clone(p.Files)
			p.Edits = slices.Clone(p.Edits)
			p.Questions = slices.Clone(p.Questions)
			for q := range p.Questions {
				p.Questions[q].Options = slices.Clone(p.Questions[q].Options)
			}
		}
	}
	return out
}
