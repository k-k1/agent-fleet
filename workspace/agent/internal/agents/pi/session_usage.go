package pi

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
)

type sessionTokens struct {
	Input      int                     `json:"input"`
	Output     int                     `json:"output"`
	CacheRead  int                     `json:"cacheRead"`
	CacheWrite int                     `json:"cacheWrite"`
	Cost       struct{ Total float64 } `json:"cost"`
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

type sessionUsageLine struct {
	Type      string `json:"type"`
	ID        string `json:"id"`
	Timestamp string `json:"timestamp"`
	sessionUsageFields
	Message struct {
		Role       string          `json:"role"`
		Content    json.RawMessage `json:"content"`
		StopReason string          `json:"stopReason"`
		sessionUsageFields
	} `json:"message"`
}

// readSessionUsage reads all billable entries, including those that compaction
// and branch summaries hide from the conversation. An incomplete read returns
// its valid prefix with an error so a ledger cannot advance past a partial row.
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
	})
	return records, err
}

func scanSession(r io.Reader, visit func(int, sessionUsageLine) error) error {
	seen := make(map[string]struct{})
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
			return fmt.Errorf("invalid pi session record on line %d", lineNumber)
		}
		if _, billable := entry.billableUsage(); billable {
			if _, duplicate := seen[entry.ID]; entry.ID == "" || duplicate {
				return fmt.Errorf("missing or duplicate pi usage entry ID on line %d", lineNumber)
			}
			seen[entry.ID] = struct{}{}
		}
		if err := visit(lineNumber, entry); err != nil {
			return err
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("read pi session: %w", err)
	}
	return nil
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
