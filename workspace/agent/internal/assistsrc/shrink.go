package assistsrc

// What of a tool's definition the planning call is given. A server's schema can be far longer than
// a choice needs, so the model gets a copy with the long texts cut; the arguments it answers with
// are still checked against the full schema.

import (
	"encoding/json"
	"slices"
	"strings"
)

const (
	maxSchema      = 256 << 10 // bytes of a full schema: a guard on memory, not on the model's input
	maxShownSchema = 8 << 10   // bytes of the copy of one schema given to the model
	maxShownTools  = 48 << 10  // bytes of all descriptions and schemas of one server together
	maxDescription = 4 << 10   // bytes of a tool's description given to the model
)

// shownCuts are the lengths the texts inside a schema are cut to, one after another, until it fits.
var shownCuts = []int{maxShownSchema, 6 << 10, 4 << 10, 3 << 10, 2 << 10, 1 << 10, 512, 200, 0}

// shrink is the copy of schema with every description cut to at most n bytes and the x-* keys
// dropped; names, types, enums and required stay. nil when it is no JSON.
func shrink(schema json.RawMessage, n int) json.RawMessage {
	if len(schema) == 0 {
		return schema
	}
	var doc any
	d := json.NewDecoder(strings.NewReader(string(schema)))
	d.UseNumber()
	if d.Decode(&doc) != nil {
		return nil
	}
	shrinkNode(doc, n)
	b, err := encode(doc)
	if err != nil {
		return nil
	}
	return b
}

// shrinkNode cuts one schema. Only the places that hold schemas are walked: under "properties" and
// the like a key is a name, which may well be "description" or start with "x-".
func shrinkNode(node any, n int) {
	switch t := node.(type) {
	case []any:
		for _, e := range t {
			shrinkNode(e, n)
		}
	case map[string]any:
		for k, v := range t {
			if strings.HasPrefix(k, "x-") {
				delete(t, k)
				continue
			}
			switch k {
			case "description", "title", "$comment":
				if s, ok := v.(string); ok {
					if n == 0 {
						delete(t, k)
					} else {
						t[k] = cutBytes(s, n)
					}
				}
			case "properties", "patternProperties", "$defs", "definitions", "dependentSchemas":
				if m, ok := v.(map[string]any); ok {
					for _, e := range m {
						shrinkNode(e, n)
					}
				}
			case "enum", "const", "default", "required", "examples", "dependentRequired":
			case "dependencies":
				// Keyed by property names, each a list of names or a schema.
				if m, ok := v.(map[string]any); ok {
					for _, e := range m {
						if _, list := e.([]any); !list {
							shrinkNode(e, n)
						}
					}
				}
			default:
				shrinkNode(v, n)
			}
		}
	}
}

// cutSchema makes the copy of t's schema at the first level from at on that is within the bound of
// one tool; false when no level is.
func cutSchema(t *planTool, at int) bool {
	for ; at < len(shownCuts); at++ {
		if b := shrink(t.full, shownCuts[at]); len(b) <= maxShownSchema {
			t.InputSchema, t.level = b, at
			return true
		}
	}
	return false
}

// minDescription is what a tool's description is not cut below for the bound of all.
const minDescription = 200

// fitTools shortens the copies, each already within its own bound, until all fit theirs together,
// taking from the largest first. It returns the tools that can be given and how many had to go.
func fitTools(tools []planTool) ([]planTool, int) {
	size := func(t planTool) int { return len(t.Description) + len(t.InputSchema) }
	out, total, dropped := slices.Clone(tools), 0, 0
	for _, t := range out {
		total += size(t)
	}
	// Every turn shortens a description, moves a schema a level on or leaves a tool out.
	for total > maxShownTools {
		big := -1
		for i, t := range out {
			if (t.level+1 < len(shownCuts) || len(t.Description) > minDescription) && (big < 0 || size(t) > size(out[big])) {
				big = i
			}
		}
		if big < 0 {
			total -= size(out[len(out)-1])
			out, dropped = out[:len(out)-1], dropped+1
			continue
		}
		t := &out[big]
		total -= size(*t)
		schemaDone := t.level+1 >= len(shownCuts)
		if len(t.Description) > minDescription && (len(t.Description) > len(t.InputSchema) || schemaDone) {
			t.Description = cutBytes(t.Description, max(minDescription, len(t.Description)/2))
		} else if !cutSchema(t, t.level+1) {
			t.level = len(shownCuts) // no shorter copy there is
		}
		total += size(*t)
	}
	return out, dropped
}
