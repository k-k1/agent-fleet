package pi

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

type sessionTokens struct {
	Input      int                     `json:"input"`
	Output     int                     `json:"output"`
	CacheRead  int                     `json:"cacheRead"`
	CacheWrite int                     `json:"cacheWrite"`
	Total      optionalContextNumber   `json:"totalTokens"`
	Cost       struct{ Total float64 } `json:"cost"`
}

type optionalContextNumber int

func (n *optionalContextNumber) UnmarshalJSON(data []byte) error {
	// Context-only metadata must not drop an otherwise billable record.
	*n = 0
	var total int
	if json.Unmarshal(data, &total) == nil {
		*n = optionalContextNumber(total)
	}
	return nil
}

type sessionUsageRecord struct {
	EntryID   string
	Timestamp string
	Provider  string
	Model     string
	Tokens    sessionTokens
}

type sessionUsageFields struct {
	Provider string         `json:"provider"`
	Model    string         `json:"model"`
	Usage    *sessionTokens `json:"usage"`
}

// A null parent starts a native branch. Older linear records can omit it.
type sessionParent struct {
	id      string
	present bool
	valid   bool
	null    bool
}

func (p *sessionParent) UnmarshalJSON(data []byte) error {
	p.present = true
	p.null = string(data) == "null"
	p.valid = json.Unmarshal(data, &p.id) == nil
	return nil
}

type sessionUsageLine struct {
	Type       string          `json:"type"`
	ID         string          `json:"id"`
	Parent     sessionParent   `json:"parentId"`
	Version    json.RawMessage `json:"version"`
	Timestamp  string          `json:"timestamp"`
	CustomType string          `json:"customType"`
	Data       json.RawMessage `json:"data"`
	sessionUsageFields
	Message struct {
		Role       string          `json:"role"`
		Content    json.RawMessage `json:"content"`
		StopReason string          `json:"stopReason"`
		sessionUsageFields
	} `json:"message"`
}

// readSessionUsage reads all billable entries, including those that compaction
// and branch summaries hide from the conversation. Damage is reported beside
// the valid committed rows. An unterminated line is deferred until the next read.
func readSessionUsage(r io.Reader) ([]sessionUsageRecord, error) {
	var records []sessionUsageRecord
	err := scanSession(r, func(_ int, entry sessionUsageLine) error {
		if usage, ok := entry.billableUsage(); ok {
			records = append(records, sessionUsageRecord{
				EntryID: entry.ID, Timestamp: entry.Timestamp, Provider: usage.Provider,
				Model: usage.Model, Tokens: *usage.Usage,
			})
		}
		return nil
	}, nil)
	return records, err
}

func scanSession(r io.Reader, visit func(int, sessionUsageLine) error, onCorrupt func(int)) error {
	seen := make(map[string]struct{})
	var damage error
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), 64<<20)
	scanner.Split(scanSessionLine)
	for lineNumber := 1; scanner.Scan(); lineNumber++ {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var entry sessionUsageLine
		if err := json.Unmarshal(line, &entry); err != nil || entry.Type == "" {
			if damage == nil {
				damage = fmt.Errorf("invalid pi session record on line %d", lineNumber)
			}
			if onCorrupt != nil {
				onCorrupt(lineNumber)
			}
			continue
		}
		if _, billable := entry.billableUsage(); billable {
			if _, duplicate := seen[entry.ID]; entry.ID == "" || duplicate {
				if damage == nil {
					damage = fmt.Errorf("missing or duplicate pi usage entry ID on line %d", lineNumber)
				}
				if onCorrupt != nil {
					onCorrupt(lineNumber)
				}
				continue
			}
			seen[entry.ID] = struct{}{}
		}
		if err := visit(lineNumber, entry); err != nil {
			return err
		}
	}
	if err := scanner.Err(); err != nil {
		return errors.Join(damage, fmt.Errorf("read pi session: %w", err))
	}
	return damage
}

func (e sessionUsageLine) billableUsage() (sessionUsageFields, bool) {
	switch e.Type {
	case "usage", "compaction", "branch_summary":
		return e.sessionUsageFields, e.Usage != nil
	case "message":
		if e.Message.Role == "assistant" || e.Message.Role == "toolResult" {
			return e.Message.sessionUsageFields, e.Message.Usage != nil
		}
	}
	return sessionUsageFields{}, false
}

func scanSessionLine(data []byte, atEOF bool) (int, []byte, error) {
	if atEOF && len(data) > 0 && bytes.IndexByte(data, '\n') < 0 {
		return 0, nil, io.ErrUnexpectedEOF
	}
	return bufio.ScanLines(data, atEOF)
}
