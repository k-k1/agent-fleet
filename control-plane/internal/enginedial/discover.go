package enginedial

// discover.go — the button behind ADR 0082 decisions 6 and 7: what checkpoint, LoRA and
// VAE filenames an external ComfyUI's own /object_info says it currently has on disk, offered
// to the admin panel as CANDIDATES for a row.
//
// What this deliberately does NOT do, and why:
//
//   - it never writes a catalogue row. `base_model` — the one field a comfy row cannot generate
//     without — is not something ComfyUI publishes at all, and a guessed one would silence
//     `base_model_missing`, the row's only mark that it cannot generate (ADR 0082 decision 6,
//     ADR 0072 decision 2). This fills in a filename and, for a checkpoint, a family SUGGESTION
//     from modelsource.FamilyGuess — the same function the ingest form's upstream metadata already
//     goes through — and stops there. Turning a candidate into a row is PostModel, unchanged.
//   - it never polls. It runs once, when a person presses the button (ADR 0082 decision 7): the
//     machine on the other end is somebody's own PC, and its files change only when a person put
//     one there.
//   - it never calls EnsureReady / EnsureStarted. Those exist to buy a GPU box, and an external
//     row has no box here to buy (ADR 0076 decision 4) — this dials the row's URL directly, the
//     same way Healthy does, and answers "not reachable" rather than waiting on a start
//     that would never come.
//   - it only ever reads a REMOTE (borrowed) row's mirror over here, never its own network: that
//     catalogue is the far deployment's read-only mirror (ADR 0079 decision 7), and there is
//     nothing on THIS deployment's LAN behind it to discover.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/modelsource"
)

// comfyLoaders is the ComfyUI node this reads, the enum input it publishes the
// filenames under, and the catalogue kind those filenames become a candidate for. Three
// separate requests rather than the unscoped /object_info dump: that answer runs to several
// megabytes on a real installation (every node ComfyUI knows), while asking by name is the same
// few kilobytes CheckpointLoaderSimple's own enum is.
var comfyLoaders = []struct{ node, field, kind string }{
	{"CheckpointLoaderSimple", "ckpt_name", "checkpoint"},
	{"LoraLoader", "lora_name", "lora"},
	{"VAELoader", "vae_name", "vae"},
}

// Candidate is one file the external row's own folders hold, not yet a row.
type Candidate struct {
	Name string `json:"name"`
	// BaseModelSuggest is modelsource.FamilyGuess read off the filename, present only for a checkpoint
	// and only when it recognises one — never the field a person has not confirmed (ADR 0082
	// decision 6).
	BaseModelSuggest string `json:"base_model_suggest,omitempty"`
}

// Candidates is what the button answers with. A nil slice and an empty one are the
// same thing on the wire (both render "[]"); what distinguishes "this loader has nothing" from
// "this loader does not exist on this ComfyUI build" is not carried, on purpose — a person
// reads either as "nothing to offer here" and the distinction changes nothing they would do.
type Candidates struct {
	Checkpoints []Candidate `json:"checkpoints"`
	Loras       []Candidate `json:"loras"`
	Vaes        []Candidate `json:"vaes"`
}

// DiscoverCache is one row's last discovery, bounded and cached exactly like the warm
// probe next door (ADR 0076 decision 8's 2-second timeout and 10-second TTL, reused rather than
// duplicated): the lock is held ACROSS the call, so two panels open on the same row at once cost
// one round trip to the LAN box rather than two, and the cache is what keeps a person pressing
// the button twice from being a second one.
type DiscoverCache struct {
	mu     sync.Mutex
	at     time.Time
	result Candidates
	err    error
}

// Get answers the button. ctx carries the caller's deadline; the probe itself is
// bounded far tighter (warmTimeout) regardless of what the caller allows, for the
// same reason the health check is — this runs on the admin panel's own synchronous load path.
func (d *DiscoverCache) Get(ctx context.Context, t Target) (Candidates, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.at.IsZero() && time.Since(d.at) < warmTTL {
		return d.result, d.err
	}
	res, err := discoverProbe(ctx, t)
	d.result, d.err, d.at = res, err, time.Now()
	return res, err
}

// discoverProbe is the three dials, concurrent so the wall-clock cost is one round trip
// and not three, all bounded by the one timeout ADR 0076 decision 8 set for a call an admin
// panel's synchronous list handler pays for.
func discoverProbe(ctx context.Context, t Target) (Candidates, error) {
	c, cancel := context.WithTimeout(ctx, warmTimeout)
	defer cancel()

	type outcome struct {
		kind  string
		names []string
		err   error
	}
	out := make(chan outcome, len(comfyLoaders))
	for _, l := range comfyLoaders {
		go func(node, field, kind string) {
			names, err := objectInfoEnum(c, t, node, field)
			out <- outcome{kind, names, err}
		}(l.node, l.field, l.kind)
	}

	var res Candidates
	var firstErr error
	answered := 0
	for range comfyLoaders {
		o := <-out
		if o.err != nil {
			if firstErr == nil {
				firstErr = o.err
			}
			continue
		}
		answered++
		cands := make([]Candidate, 0, len(o.names))
		for _, name := range o.names {
			name = strings.TrimSpace(name)
			if name == "" {
				continue
			}
			cand := Candidate{Name: name}
			if o.kind == "checkpoint" {
				cand.BaseModelSuggest = modelsource.FamilyGuess(t.Def.Provider, name)
			}
			cands = append(cands, cand)
		}
		sort.Slice(cands, func(i, j int) bool { return cands[i].Name < cands[j].Name })
		switch o.kind {
		case "checkpoint":
			res.Checkpoints = cands
		case "lora":
			res.Loras = cands
		case "vae":
			res.Vaes = cands
		}
	}
	// Every loader failed the same way a health check does: the host is not answering at all,
	// and the honest answer is the same sentence EnsureStarted refuses a generation with, not an
	// empty list that reads as "this PC has nothing installed".
	if answered == 0 {
		return Candidates{}, firstErr
	}
	return res, nil
}

// comfyObjectInfoNode is the one shape this reads out of ComfyUI's /object_info/<node> answer:
// each input's enum is `[[...names...], {...}]`, and everything else about the node (outputs,
// category, display name) is ignored.
type comfyObjectInfoNode struct {
	Input struct {
		Required map[string]json.RawMessage `json:"required"`
	} `json:"input"`
}

// objectInfoEnum asks one ComfyUI loader node what it enumerates for one field, and
// returns the file names. A short, capped body: this is a single node's schema, not the whole
// tree — real installations answer the unscoped /object_info in megabytes, which is why this
// asks by name at all.
func objectInfoEnum(ctx context.Context, t Target, node, field string) ([]string, error) {
	url := strings.TrimRight(t.Def.URL, "/") + "/object_info/" + node
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	if t.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+t.APIKey)
	}
	resp, err := Do(t, req)
	if err != nil {
		return nil, errNotAnswering(t)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
		return nil, fmt.Errorf("%s answered object_info/%s with status %d", t.Def.URL, node, resp.StatusCode)
	}
	var doc map[string]comfyObjectInfoNode
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&doc); err != nil {
		return nil, fmt.Errorf("%s answered object_info/%s with unreadable JSON: %w", t.Def.URL, node, err)
	}
	n, ok := doc[node]
	if !ok {
		// A build of ComfyUI that does not have this node at all — a stripped-down install with
		// no LoraLoader, say. Not "the host is down": the other two loaders may still answer, and
		// discoverProbe's `answered == 0` is what tells the two cases apart.
		return nil, fmt.Errorf("%s does not have a node called %s", t.Def.URL, node)
	}
	raw, ok := n.Input.Required[field]
	if !ok {
		return nil, fmt.Errorf("%s's %s declares no %s input", t.Def.URL, node, field)
	}
	var enum []json.RawMessage
	if err := json.Unmarshal(raw, &enum); err != nil || len(enum) == 0 {
		return nil, fmt.Errorf("%s's %s.%s is not an enumeration", t.Def.URL, node, field)
	}
	var names []string
	if err := json.Unmarshal(enum[0], &names); err != nil {
		return nil, fmt.Errorf("%s's %s.%s is not a list of names", t.Def.URL, node, field)
	}
	return names, nil
}

// errNotAnswering is what a dial failure means for this row: exactly what EnsureStarted refuses
// a generation with, so the operator reads the same sentence whichever door found the machine
// off (ADR 0082 decision 7).
func errNotAnswering(t Target) error {
	return fmt.Errorf("%s", UnreachableMsg(t.Def))
}
