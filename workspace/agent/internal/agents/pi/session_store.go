package pi

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/routes"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/usagex"
)

const stateDir = "pi-sessions"

// The route cannot change within a native conversation. Record it from the
// child that passed startup, so history still has evidence after a key is replaced.
type storedConversation struct {
	Identity    conversation          `json:"identity"`
	Route       agents.RouteSelection `json:"route"`
	Model       string                `json:"model"`
	Persisted   bool                  `json:"persisted,omitempty"`
	ModelWindow optionalContextNumber `json:"modelWindow,omitempty"`
}

type sessionStore struct{ dir string }

func openStore(m session.Meta) sessionStore {
	dir, _ := slotDir(session.UUID(m.Dir, m.Name))
	return sessionStore{dir}
}

// The same saved reading backs chat and usage. A child can finish between
// reading a complete prefix and publishing it, so record that it was provisional.
func readSessionHistory(m session.Meta, accounting bool) (agents.TranscriptData, error) {
	mayWrite := historyMayGrow(m.Name)
	td, err := openStore(m).readTurns(accounting)
	snapshot := transcript.Context{Preferred: true, Unknown: true}
	if stored := transcript.LatestContextSnapshot(td.Turns); stored != nil {
		snapshot = *stored
	}
	snapshot.Incomplete = err != nil || mayWrite || historyMayGrow(m.Name)
	td.Context = &snapshot
	if len(td.Turns) > 0 {
		td.Turns[len(td.Turns)-1].ContextSnapshot = td.Context
	}
	return td, err
}

func slotDir(sid string) (string, bool) {
	if !filepath.IsLocal(sid) || filepath.Base(sid) != sid || sid == "." {
		return "", false
	}
	return filepath.Join(paths.AgentStateDir(), stateDir, sid), true
}

func (s sessionStore) load() (storedConversation, error) {
	var record storedConversation
	raw, err := os.ReadFile(filepath.Join(s.dir, "conversation.json"))
	if err != nil {
		return record, err
	}
	if err := json.Unmarshal(raw, &record); err != nil {
		return record, fmt.Errorf("read pi conversation reference: %w", err)
	}
	provider, _ := storedPiProvider(record.Route.Route)
	if !validConversation(record.Identity) || provider == "" || record.Route.Connection == "" ||
		!strings.HasPrefix(record.Model, provider+"/") {
		return storedConversation{}, errors.New("invalid stored pi conversation")
	}
	return record, nil
}

func storedPiProvider(route string) (provider, billing string) {
	if route == routes.RouteChatGPTSubscription {
		return "openai", usagex.BillingUnknown
	}
	provider, _ = memberAPIRoute(route).provider()
	return provider, usagex.BillingMetered
}

func (s sessionStore) save(record storedConversation) error {
	raw, err := json.Marshal(record)
	if err != nil {
		return err
	}
	return agents.WriteFileAtomic(filepath.Join(s.dir, "conversation.json"), raw, 0600)
}

func (s sessionStore) markPersisted() error {
	record, err := s.load()
	if err != nil || record.Persisted {
		return err
	}
	file, err := s.openNative(record.Identity)
	if err != nil {
		return err
	}
	defer file.Close()
	var header sessionUsageLine
	if err := json.NewDecoder(file).Decode(&header); err != nil {
		return err
	}
	if header.Type != "session" || header.ID != record.Identity.ID {
		return errors.New("pi conversation file belongs to another session")
	}
	record.Persisted = true
	return s.save(record)
}

func (s sessionStore) historyOffset(identity conversation) (int64, error) {
	record, err := s.load()
	if err != nil {
		return 0, err
	}
	if record.Identity != identity {
		return 0, errors.New("pi conversation identity changed")
	}
	f, err := s.openNative(identity)
	if errors.Is(err, os.ErrNotExist) && !record.Persisted {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return 0, err
	}
	return info.Size(), nil
}

func (s sessionStore) received(prompt string, start agents.UnconfirmedStart) bool {
	_, ok := s.receivedRow(prompt, start)
	return ok
}

// receivedRow uses the first user row appended after dispatch and returns its entry ID. Pi
// does not persist the RPC ID, so a changed identity or unreadable suffix is no proof.
func (s sessionStore) receivedRow(prompt string, start agents.UnconfirmedStart) (string, bool) {
	record, err := s.load()
	if err != nil || record.Identity.ID != start.SessionID || start.HistoryOffset < 0 {
		return "", false
	}
	f, err := s.openNative(record.Identity)
	if err != nil {
		return "", false
	}
	defer f.Close()
	var header sessionUsageLine
	if err := json.NewDecoder(f).Decode(&header); err != nil || header.Type != "session" || header.ID != start.SessionID {
		return "", false
	}
	if start.HistoryOffset > 0 {
		var boundary [1]byte
		if _, err := f.ReadAt(boundary[:], start.HistoryOffset-1); err != nil || boundary[0] != '\n' {
			return "", false
		}
	}
	if _, err := f.Seek(start.HistoryOffset, io.SeekStart); err != nil {
		return "", false
	}
	match := errors.New("pi recorded the input")
	mismatch := errors.New("the next pi user input differs")
	corrupt := false
	expansionDigest := ""
	matchedReceipt := false
	row := ""
	err = scanSession(f, func(_ int, entry sessionUsageLine) error {
		if entry.Type == "custom" && entry.CustomType == "af-skill-input" {
			var receipt struct{ Original, Expanded string }
			if err := json.Unmarshal(entry.Data, &receipt); err == nil &&
				receipt.Original == fmt.Sprintf("%x", sha256.Sum256([]byte(prompt))) {
				matchedReceipt, expansionDigest = true, receipt.Expanded
			}
		}
		if entry.Type == "message" && entry.Message.Role == "user" {
			text, _ := readContent(entry.Message.Content)
			matches := text == prompt
			if matchedReceipt {
				matches = expansionDigest == fmt.Sprintf("%x", sha256.Sum256([]byte(text)))
			}
			if matches {
				row = entry.ID
				return match
			}
			return mismatch
		}
		return nil
	}, func(int) { corrupt = true })
	return row, err == match && !corrupt
}

func (s sessionStore) readTurns(accounting bool) (agents.TranscriptData, error) {
	record, err := s.load()
	if err != nil {
		return agents.TranscriptData{}, err
	}
	file, err := s.openNative(record.Identity)
	if err != nil {
		if record.Persisted && errors.Is(err, os.ErrNotExist) {
			return agents.TranscriptData{}, errors.New("pi conversation file is missing")
		}
		return agents.TranscriptData{}, err
	}
	defer file.Close()
	turns, err := readTurns(file, record, accounting)
	return agents.TranscriptData{Turns: turns, Path: filepath.Join(s.dir, record.Identity.File)}, err
}

func (s sessionStore) openNative(identity conversation) (*os.File, error) {
	root, err := os.OpenRoot(s.dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	info, err := root.Lstat(identity.File)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("pi conversation is not a regular file")
	}
	return root.Open(identity.File)
}

func readTurns(r io.Reader, record storedConversation, accounting bool) ([]transcript.Turn, error) {
	var turns []transcript.Turn
	context := storedContext{indexes: make(map[string]int)}
	header := false
	provider, billing := storedPiProvider(record.Route.Route)
	err := scanSession(r, func(index int, entry sessionUsageLine) error {
		if !header {
			if index != 1 || entry.Type != "session" || entry.ID != record.Identity.ID {
				return errors.New("pi conversation file belongs to another session")
			}
			header = true
			if len(entry.Version) != 0 {
				var version int
				context.linked = json.Unmarshal(entry.Version, &version) != nil || version >= 2
			}
			return nil
		}
		context.observe(entry)
		role := entry.Message.Role
		u, metered := entry.billableUsage()
		message := entry.Type == "message" && (role == "user" || role == "assistant")
		if !message && (!accounting || !metered) {
			return nil
		}
		if accounting && role == "assistant" && !metered {
			return nil
		}
		if !message {
			role = "assistant"
		}
		turn := transcript.Turn{Role: role, Idx: index, TS: entry.Timestamp, AnchorID: entry.ID}
		if message {
			turn.Text, turn.Parts = readContent(entry.Message.Content)
			if entry.Message.StopReason == "error" {
				turn.Parts = append(turn.Parts, transcript.Part{Kind: "error", Text: "Pi reported a provider error"})
			}
		}
		if metered {
			if accounting {
				turn.UsageKey = record.Identity.ID + "/" + entry.ID
			}
			turn.Model = u.Model
			turn.InTok, turn.OutTok = u.Usage.Input, u.Usage.Output
			turn.CacheRead, turn.CacheCreate = u.Usage.CacheRead, u.Usage.CacheWrite
			if billing == usagex.BillingMetered {
				turn.CostUSD = u.Usage.Cost.Total
			}
			if record.Route.Connection != "" && provider != "" && (u.Provider == "" || u.Provider == provider) {
				turn.Route, turn.Connection = record.Route.Route, record.Route.Connection
				turn.Billing = billing
			}
		}
		turns = append(turns, turn)
		if accounting && metered {
			// Pi persists each billed call once. Close its accounting group
			// so the fold records its full input and cache, including the
			// last call of a settled turn, without changing the prompt's trigger.
			turns = append(turns, transcript.Turn{Role: "user", Compact: true})
		}
		return nil
	}, func(index int) {
		if header && !accounting {
			turns = append(turns, transcript.Turn{
				Role: "assistant", Idx: index,
				Parts: []transcript.Part{{Kind: "error", Text: "Skipped a damaged Pi history record"}},
			})
		}
	})
	if err == nil && !header {
		err = io.ErrUnexpectedEOF
	}
	if len(turns) > 0 {
		snapshot := &transcript.Context{Preferred: true, Unknown: true, Incomplete: err != nil, Model: record.Model}
		if tokens := context.latestTokens(); err == nil && tokens > 0 && record.ModelWindow > 0 {
			snapshot.Unknown, snapshot.Tokens = false, tokens
			snapshot.Window, snapshot.WindowSource = int(record.ModelWindow), "recorded"
		}
		turns[len(turns)-1].ContextSnapshot = snapshot
	}
	return turns, err
}

type storedContext struct {
	indexes map[string]int
	entries []contextEntry
	linked  bool
}

type contextEntry struct {
	parent int
	tokens int
	reset  bool
}

const (
	contextRoot   = -1
	contextBroken = -2
)

// Link entries to committed parents instead of using chronological adjacency,
// which crosses between branches.
func (c *storedContext) observe(e sessionUsageLine) {
	parent := len(c.entries) - 1
	c.linked = c.linked || e.Parent.present
	if c.linked {
		parent = contextBroken
		if e.ID == "" {
			// Native Pi identifies every entry, including nonbilling metadata.
			c.entries = append(c.entries, contextEntry{parent: parent})
			return
		}
		if e.Parent.null {
			parent = contextRoot
		} else if index, ok := c.indexes[e.Parent.id]; e.Parent.valid && ok {
			parent = index
		}
	}
	if e.ID != "" {
		if previous, duplicate := c.indexes[e.ID]; duplicate {
			if previous >= 0 {
				c.entries[previous].parent = contextBroken
			}
			parent, c.indexes[e.ID] = contextBroken, contextBroken
		} else {
			c.indexes[e.ID] = len(c.entries)
		}
	}
	c.entries = append(c.entries, contextEntry{
		parent: parent, tokens: e.assistantContextTokens(),
		reset: e.Type == "compaction" || e.Type == "context_edit",
	})
}

func (c *storedContext) latestTokens() int {
	var tokens int
	var decided bool
	index := len(c.entries) - 1
	for index >= 0 {
		entry := c.entries[index]
		if !decided && (entry.reset || entry.tokens > 0) {
			decided, tokens = true, entry.tokens
		}
		index = entry.parent
	}
	if index != contextRoot {
		return 0
	}
	return tokens
}

// assistantContextTokens follows Pi's usage basis for the last valid answer.
func (e sessionUsageLine) assistantContextTokens() int {
	m := e.Message
	if e.Type != "message" || m.Role != "assistant" || m.Usage == nil || m.StopReason == "aborted" || m.StopReason == "error" {
		return 0
	}
	u := m.Usage
	if u.Total > 0 {
		return int(u.Total)
	}
	return u.Input + u.Output + u.CacheRead + u.CacheWrite
}

func readContent(raw json.RawMessage) (string, []transcript.Part) {
	var text string
	if json.Unmarshal(raw, &text) == nil && text != "" {
		return text, []transcript.Part{{Kind: "text", Text: text}}
	}
	var blocks []struct{ Type, Text, Thinking string }
	_ = json.Unmarshal(raw, &blocks)
	var combined strings.Builder
	var parts []transcript.Part
	for _, b := range blocks {
		switch b.Type {
		case "text":
			if b.Text != "" {
				combined.WriteString(b.Text)
				parts = append(parts, transcript.Part{Kind: "text", Text: b.Text})
			}
		case "thinking":
			if b.Thinking != "" {
				parts = append(parts, transcript.Part{Kind: "thinking", Text: b.Thinking})
			}
		}
	}
	return combined.String(), parts
}
