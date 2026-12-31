package enginegw

// usage.go — counting what a member spent on the fleet's own engines (ADR 0071
// decision 9, ADR 0029's ledger).
//
// The ledger is a file inside the Workspace (workspace/agent/internal/usagex), which is
// where every other feature's rows live and where the Console reads its usage graph from.
// The gateway is the only party that sees an engine response, so it reads the `usage` object
// out and posts one row to the Agent — the same direction the CP already calls in for
// /work-items/fetch and /notifications.
//
// Posting it is best-effort and asynchronous: nothing here may block somebody's answer on a
// bookkeeping call.
//
// 🔴 A row that cannot be delivered is KEPT, in the CP's own store, and this is a change
// (ADR 0079 open question 7). It used to be logged and dropped, on the grounds that a queue
// whose loss on a CP restart would be invisible is no better than nothing — a durable table is
// not that queue. What forced it is lending: a borrowing membership is purpose-made and has no
// Workspace at all (ADR 0079 decision 3), so on a deployment that lends its engines EVERY row
// took the undeliverable branch and the operator who paid for the GPU was left with a bill and
// no name. The same branch was quietly losing an ordinary member's row whenever their workspace
// stopped between the answer and the bookkeeping.
//
// ⚠️ Kept is not delivered. Nothing re-posts these into a Workspace ledger later — see
// keepUndelivered — and this store is NOT a second ledger: ADR 0029's ledger stays the file in
// the Workspace, the usage graph still reads only that, and nothing here feeds it.
//
// No prompt and no completion text ever leaves this file — token counts and metadata only,
// which is the ledger's own non-negotiable.

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/engine"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginerun"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// Usage is the OpenAI-compatible usage object, reduced to what the ledger keeps.
type Usage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	// Model is not part of `usage`; it is the response's own `model` field, carried here so
	// one struct is all that has to be threaded through.
	Model string `json:"-"`
}

func (u Usage) empty() bool { return u.PromptTokens == 0 && u.CompletionTokens == 0 }

// parseEngineUsage pulls the usage out of a whole non-streamed response body.
func parseEngineUsage(body []byte) Usage {
	var doc struct {
		Model string `json:"model"`
		Usage Usage  `json:"usage"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return Usage{}
	}
	doc.Usage.Model = doc.Model
	return doc.Usage
}

// engineUsageScanner reads the usage out of a stream as it goes past, without holding the
// stream up or keeping it in memory.
//
// It works because the AI SDK's openai-compatible provider — the one opencode uses, and the
// one ADR 0071 has the Workspace configure — sends `stream_options: {include_usage: true}`,
// so llama.cpp emits a final chunk carrying `usage`. When it does not, the row is written
// with measured="none" rather than with zeros: "the engine reported nothing" and "the engine
// reported nothing was spent" are different facts and the graph must not merge them.
type engineUsageScanner struct {
	buf   []byte
	usage Usage
}

// engineScannerMaxLine caps one buffered SSE line. A chunk is a few hundred bytes; anything
// past this is not a line this scanner understands, and holding it would let an engine grow
// the CP's memory one unterminated write at a time.
const engineScannerMaxLine = 1 << 20

func (s *engineUsageScanner) feed(p []byte) {
	s.buf = append(s.buf, p...)
	for {
		i := bytes.IndexByte(s.buf, '\n')
		if i < 0 {
			if len(s.buf) > engineScannerMaxLine {
				s.buf = s.buf[:0]
			}
			return
		}
		line := s.buf[:i]
		s.buf = s.buf[i+1:]
		data, ok := bytes.CutPrefix(bytes.TrimSpace(line), []byte("data:"))
		if !ok {
			continue
		}
		data = bytes.TrimSpace(data)
		if len(data) == 0 || bytes.Equal(data, []byte("[DONE]")) {
			continue
		}
		// Only the chunks that actually carry a usage object are parsed. A generation is
		// hundreds of chunks and all but the last one would be parsed for nothing.
		if !bytes.Contains(data, []byte(`"usage"`)) {
			// The model id rides on the first chunk, so it is taken from whichever chunk has
			// it — the last one to carry usage often does not repeat it.
			if s.usage.Model == "" && bytes.Contains(data, []byte(`"model"`)) {
				var doc struct {
					Model string `json:"model"`
				}
				if json.Unmarshal(data, &doc) == nil {
					s.usage.Model = doc.Model
				}
			}
			continue
		}
		var doc struct {
			Model string `json:"model"`
			Usage *Usage `json:"usage"`
		}
		if json.Unmarshal(data, &doc) != nil || doc.Usage == nil {
			continue
		}
		model := s.usage.Model
		if doc.Model != "" {
			model = doc.Model
		}
		s.usage = *doc.Usage
		s.usage.Model = model
	}
}

// UsageRow is the wire the Agent's POST /engine/usage takes. It is deliberately the
// ledger's own vocabulary (feature / in / out / measured) rather than the gateway's, so the
// Agent side is a translation of names it already knows and not a second definition of what
// a usage row means.
type UsageRow struct {
	Feature  string `json:"feature"`  // "engine.llm"
	Provider string `json:"provider"` // "llamacpp"
	Session  string `json:"session"`  // the ledger's `ref`
	Model    string `json:"model"`
	In       int    `json:"in"`
	Out      int    `json:"out"`
	MS       int    `json:"ms"`
	OK       bool   `json:"ok"`
	Measured string `json:"measured"` // "exact" | "none"
}

// engineUsageFeature is the ledger's feature name for one call to a self-hosted engine. It
// joins the enumeration in ADR 0029 §2 next to tool.imagegen.
func engineUsageFeature(key string) string { return "engine." + key }

// engineUsageRowFor builds the row for one call, or reports that this engine's consumption is
// not the gateway's to count.
//
// Only the token-bearing engines are counted here. An image engine's response has no `usage`
// in it at all — what it spends is pixels, and the party that can count those is the Agent,
// which writes the tool.imagegen row as it stores the file (ADR 0071 decision 9, ADR 0069
// decision 9). Writing one from here as well would put an `engine.image` line with
// measured="none" next to every real one, in a graph whose categories are a frozen
// enumeration (ADR 0029 §2).
func engineUsageRowFor(def engine.Def, claims engine.SessionClaims, u Usage,
	took time.Duration, ok bool) (UsageRow, bool) {

	if def.APIFamily() != engine.APIChat {
		return UsageRow{}, false
	}
	row := UsageRow{
		Feature:  engineUsageFeature(def.Key),
		Provider: def.Provider,
		Session:  claims.Session,
		Model:    strings.TrimSpace(u.Model),
		In:       u.PromptTokens,
		Out:      u.CompletionTokens,
		MS:       int(took.Milliseconds()),
		OK:       ok,
		Measured: "exact",
	}
	if u.empty() {
		row.Measured = "none"
	}
	return row, true
}

// headerModel is X-AF-Model, the Workspace's own declaration of which model it asked for. Chat
// responses carry `model` in their own JSON (u.Model already has it); an image engine's answer
// never does — sd-server and ComfyUI both answer with pixels, not a model field — so a header is
// the only way this file can learn what an IMAGE request actually used. It only ever WIDENS what
// is known (u.Model wins when the response itself said something), never overrides it, and it
// changes nothing for the ledger row below (engineUsageRowFor still only counts chat engines) —
// it exists purely so warm-model tracking (ADR 0072 decision 7) is not blind to every image
// request the way it always has been.
func (g Gateway) RecordUsage(ctx context.Context, eng *enginerun.State,
	claims engine.SessionClaims, mv store.MembershipView, u Usage, took time.Duration, ok bool, headerModel string) {

	if strings.TrimSpace(u.Model) == "" {
		u.Model = strings.TrimSpace(headerModel)
	}
	row, count := engineUsageRowFor(eng.Def, claims, u, took, ok)
	// Before the ledger, and whether or not there is one to write to: this is where the CP finds
	// out which model the router actually answered as, and the swap count that comes out of it
	// is the visible price of --models-max 1 (ADR 0072 decision 3) — or, for comfy, simply which
	// checkpoint is now loaded (ADR 0072 decision 7's warm_model).
	eng.NoteServed(u.Model, ok)
	if g.Store == nil {
		return
	}
	// Detached from the request: the client's context is done the moment the answer is
	// delivered, and a row dropped because the reader hung up is a row nobody is billed for.
	bg := context.WithoutCancel(ctx)
	g.detach(func() {
		// Who the work was for (ADR 0079 open question 7). OUTSIDE the `count` gate on purpose:
		// the image role never produces a ledger row at all, so requests-by-membership is the
		// only count it can have — and an operator asking "whose box was that" must not be made
		// to read two tables and add them up, so the counted roles land here too.
		g.noteEngineMembershipHour(bg, eng.Def.Key, mv, u, took, ok)
		if count {
			g.PostUsage(bg, mv, row, eng.Def.Key)
		}
	})
}

// noteEngineMembershipHour accumulates one relayed request into (engine, membership, hour).
//
// This is the deployment's own bookkeeping and says nothing about price (ADR 0048 decision 2,
// ADR 0071 decision 9). It exists because engine_hourly answers "was the GPU up" and has no
// membership axis: until a deployment LENDS its engines there was always somewhere else to look
// for the owner — the member's own ledger inside their Workspace — and a borrowing membership
// has no Workspace (ADR 0079 decision 3).
func (g Gateway) noteEngineMembershipHour(ctx context.Context, key string, mv store.MembershipView,
	u Usage, took time.Duration, ok bool) {

	if g.Store == nil || strings.TrimSpace(mv.MembershipID) == "" {
		return
	}
	// No Requests here: the gateway already counted the request where it was ADMITTED, which is
	// also where the box is bought (gateway.go's demand mark). Counting it again would
	// double every successful call — and counting it ONLY here would miss every call that never
	// got an answer, which is what the live run of 2026-09-13 found.
	c := store.EngineMembershipHourCounters{
		MS:  int(took.Milliseconds()),
		In:  u.PromptTokens,
		Out: u.CompletionTokens,
	}
	if ok {
		c.OKRequests = 1
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	// UTC, like every other hourly bucket in this deployment: the client shifts to local time
	// (store.HourFmt, enginectl/uptime.go).
	hour := time.Now().UTC().Format(store.HourFmt)
	if err := g.Store.AddEngineMembershipHour(ctx, key, mv.MembershipID, mv.TenantID, hour, c); err != nil {
		log.Printf("engine usage: attributing %s to membership %s: %v", key, mv.MembershipID, err)
	}
}

// noteEngineMembershipRequest counts one ADMITTED request against (engine, membership, hour).
//
// Separate from noteEngineMembershipHour because the two happen at different moments and only
// one of them is guaranteed to happen at all: a request that never gets an answer — the far
// engine never came up, the upstream answered 5xx — still bought a GPU box for this membership,
// and that is precisely the spend a lending operator cannot otherwise attribute.
func (g Gateway) noteEngineMembershipRequest(ctx context.Context, key string, mv store.MembershipView) {
	if g.Store == nil || strings.TrimSpace(mv.MembershipID) == "" {
		return
	}
	g.detach(func() {
		ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		hour := time.Now().UTC().Format(store.HourFmt)
		if err := g.Store.AddEngineMembershipHour(ctx, key, mv.MembershipID, mv.TenantID, hour,
			store.EngineMembershipHourCounters{Requests: 1}); err != nil {
			log.Printf("engine usage: attributing a %s request to membership %s: %v", key, mv.MembershipID, err)
		}
	})
}

// keepUndelivered stores a row the Agent never got, instead of dropping it (ADR 0079 open
// question 7).
//
// 🔴 It is NOT re-delivered when the Workspace comes back. A row that arrived days late would
// land in the ledger under the hour it was written rather than the hour it happened, and a
// ledger that quietly rewrites its own past is worse than one with a hole an operator can see.
// What this buys is that the hole is now readable.
func (g Gateway) keepUndelivered(ctx context.Context, mv store.MembershipView, row UsageRow,
	engineKey, reason string) {

	if g.Store == nil || strings.TrimSpace(mv.MembershipID) == "" {
		return
	}
	err := g.Store.AddEngineUsageUndelivered(ctx, store.EngineUsageRow{
		TS:           time.Now().UTC().Format(time.RFC3339),
		MembershipID: mv.MembershipID,
		TenantID:     mv.TenantID,
		EngineKey:    engineKey,
		Reason:       reason,
		Feature:      row.Feature,
		Provider:     row.Provider,
		Session:      row.Session,
		Model:        row.Model,
		In:           row.In,
		Out:          row.Out,
		MS:           row.MS,
		OK:           row.OK,
		Measured:     row.Measured,
	})
	if err != nil {
		log.Printf("engine usage: keeping the undelivered row for membership %s: %v", mv.MembershipID, err)
	}
}

func (g Gateway) PostUsage(ctx context.Context, mv store.MembershipView, row UsageRow, engineKey string) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	identityID, ok, err := g.Store.IdentityIDForMembership(ctx, mv.MembershipID)
	if err != nil || !ok {
		log.Printf("engine usage: no identity for membership %s (%v)", mv.MembershipID, err)
		g.keepUndelivered(ctx, mv, row, engineKey, "no_identity")
		return
	}
	// 🔴 Asked BEFORE AgentOf, because resolveByMembership CREATES a workspace for a
	// membership that has none (resolver.go's buildResolved -> createWorkspace) — it allocates a
	// port, mints an agent token and writes the row. Bookkeeping must not provision anything, and
	// on a lending deployment it would provision for every borrowing membership: the row would
	// then flip `has_workspace` on the issue-token screen, which exists to warn the operator that
	// a membership with a workspace looks like a PERSON's and must not be lent (decision 3). The
	// screen would be warning about a workspace this file had just created.
	if _, ok, err := g.Store.GetWorkspaceByMembership(ctx, mv.MembershipID); err != nil || !ok {
		g.keepUndelivered(ctx, mv, row, engineKey, "no_workspace")
		return
	}
	endpoint, token, ok := g.Host.AgentOf(ctx, identityID, mv.MembershipID)
	if !ok {
		// The workspace is stopped. That is not an error: the only caller that can produce
		// engine usage is a session inside a running workspace, so this means it went away
		// between the answer and the bookkeeping.
		//
		// 🔴 It is also the ORDINARY case on a deployment that lends its engines: a borrowing
		// membership is purpose-made and never has a workspace (ADR 0079 decision 3), so every
		// borrowed conversation used to end here and leave the lender nothing at all. The row
		// is kept rather than dropped, which is open question 7's answer for the chat role.
		g.keepUndelivered(ctx, mv, row, engineKey, "no_workspace")
		return
	}
	body, _ := json.Marshal(row)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint+"/engine/usage", bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := g.AgentClient.Do(req)
	if err != nil {
		log.Printf("engine usage: posting to the agent failed: %v", err)
		g.keepUndelivered(ctx, mv, row, engineKey, "post_failed")
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		// An older Agent has no such route. Say so once per row rather than silently losing
		// the accounting — a CP newer than the image it launched must degrade visibly.
		log.Printf("engine usage: the agent answered %s (an older workspace image has no /engine/usage)", resp.Status)
		g.keepUndelivered(ctx, mv, row, engineKey, "post_failed")
	}
}
