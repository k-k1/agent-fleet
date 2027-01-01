package assistsrc

import (
	"encoding/json"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpc"
)

// How a result's records are keyed.
const (
	KeyedByID     = "id"     // every record has an id of its own: its key outlives a change
	KeyedByResult = "result" // the whole result is one record: its key holds while the result does
)

// Record is one thing a result holds. The Agent makes its key, never a model.
type Record struct {
	Key     string `json:"key"`
	Version string `json:"version"`
	// body is what the preview is cut from.
	body []byte
	// parts are scanned too, each by itself: a body joined from text and structured form does not
	// parse as one.
	parts [][]byte
}

// records keys what a result holds: one record per element when the result has structure and every
// element has an id, else the whole result as one. truncated is set when more than maxRecords
// were left out.
func records(source string, a mcpc.Answer) (keyedBy string, recs []Record, truncated bool) {
	raw := a.Structured
	if raw == nil {
		raw = json.RawMessage(a.Text)
	}
	if v, err := decode(raw); err == nil {
		if list, ok := listOf(v); ok {
			if out, ok := byID(source, list); ok {
				if len(out) > maxRecords {
					return KeyedByID, out[:maxRecords], true
				}
				return KeyedByID, out, false
			}
		}
	}
	whole := []byte(a.Text)
	if a.Structured != nil {
		if c, err := canonical(a.Structured); err == nil {
			whole = append(append(whole, '\n'), c...)
		}
	}
	if len(whole) == 0 {
		return KeyedByResult, nil, false
	}
	// Each part apart from the other, and from an id's spelling of the same bytes.
	var structured []byte
	if a.Structured != nil {
		structured = whole[len(a.Text):]
	}
	d := digest([]byte(source), []byte(KeyedByResult), []byte(a.Text), structured)
	return KeyedByResult, []Record{{Key: d[:32], Version: d[:32], body: whole,
		parts: [][]byte{[]byte(a.Text), structured}}}, false
}

// listOf finds the records of a structured result: an array, the one array of objects an object
// holds (items, events, messages), or an object with an id of its own.
func listOf(v any) ([]any, bool) {
	switch x := v.(type) {
	case []any:
		return x, true
	case map[string]any:
		var found []any
		n := 0
		for _, val := range x {
			if l, ok := val.([]any); ok && (len(l) == 0 || isObject(l[0])) {
				found, n = l, n+1
			}
		}
		// An object with an id of its own is that record, whatever lists it holds (an event's
		// attendees are not the events).
		if _, ok := idOf(x); ok {
			return []any{x}, true
		}
		if n == 1 {
			return found, true
		}
	}
	return nil, false
}

func isObject(v any) bool { _, ok := v.(map[string]any); return ok }

func idOf(v any) (string, bool) {
	o, ok := v.(map[string]any)
	if !ok {
		return "", false
	}
	switch id := o["id"].(type) {
	case string:
		return "s" + id, id != ""
	case json.Number:
		return "n" + id.String(), true
	}
	return "", false
}

func byID(source string, list []any) ([]Record, bool) {
	out := make([]Record, 0, len(list))
	seen := map[string]bool{}
	for _, e := range list {
		id, ok := idOf(e)
		if !ok || seen[id] {
			return nil, false
		}
		seen[id] = true
		body, err := encode(e)
		if err != nil {
			return nil, false
		}
		out = append(out, Record{
			Key:     digest([]byte(source), []byte(KeyedByID), []byte(id))[:32],
			Version: digest(body)[:32],
			body:    body,
		})
	}
	return out, true
}
