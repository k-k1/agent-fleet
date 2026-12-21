package pi

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
)

type sessionTokens struct {
	Input      int `json:"input"`
	Output     int `json:"output"`
	CacheRead  int `json:"cacheRead"`
	CacheWrite int `json:"cacheWrite"`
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
		Role string `json:"role"`
		sessionUsageFields
	} `json:"message"`
}

// readSessionUsage reads all billable entries, including those that compaction
// and branch summaries hide from the conversation. An incomplete read returns
// its valid prefix with an error so a ledger cannot advance past a partial row.
func readSessionUsage(r io.Reader) ([]sessionUsageRecord, error) {
	var records []sessionUsageRecord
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
			return records, fmt.Errorf("invalid pi session record on line %d", lineNumber)
		}
		usage, ok := entry.billableUsage()
		if !ok {
			continue
		}
		if _, duplicate := seen[entry.ID]; entry.ID == "" || duplicate {
			return records, fmt.Errorf("missing or duplicate pi usage entry ID on line %d", lineNumber)
		}
		seen[entry.ID] = struct{}{}
		records = append(records, sessionUsageRecord{
			EntryID: entry.ID, Timestamp: entry.Timestamp, Provider: usage.Provider,
			Model: usage.Model, Tokens: *usage.Usage,
		})
	}
	if err := scanner.Err(); err != nil {
		return records, fmt.Errorf("read pi session usage: %w", err)
	}
	return records, nil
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
