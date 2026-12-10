package claude

import (
	"bytes"
	"testing"
	"time"
)

func TestToolResultWindow(t *testing.T) {
	use := []byte(`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"toolu_A","name":"Bash","input":{}}]}}`)
	res := []byte(`{"type":"user","timestamp":"2026-11-09T06:30:00.123Z","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_A","content":"denied"}]}}`)
	other := []byte(`{"type":"user","timestamp":"2026-11-09T06:30:00Z","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_AB","content":"ok"}]}}`)
	quoted := []byte(`{"type":"user","timestamp":"2026-11-09T06:30:00Z","message":{"content":"tool_result toolu_A"}}`)
	nonUser := bytes.Replace(res, []byte(`"type":"user"`), []byte(`"type":"assistant"`), 1)
	noClock := []byte(`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_A","content":"denied"}]}}`)
	if _, _, found := ToolResultWindow([][]byte{use}, "toolu_A"); found {
		t.Error("the tool_use alone counted as a result")
	}
	if _, _, found := ToolResultWindow([][]byte{use, other, quoted, nonUser, []byte(`{"broken`)}, "toolu_A"); found {
		t.Error("an unrelated or invalid record counted as a result")
	}
	if at, before, found := ToolResultWindow([][]byte{use, noClock}, "toolu_A"); !found || !at.IsZero() || !before.IsZero() {
		t.Errorf("result without a clock: %v %v %v", at, before, found)
	}
	for _, stamp := range []string{`42`, `{}`, `"invalid"`} {
		invalid := bytes.Replace(res, []byte(`"2026-11-09T06:30:00.123Z"`), []byte(stamp), 1)
		if at, before, found := ToolResultWindow([][]byte{invalid}, "toolu_A"); !found || !at.IsZero() || !before.IsZero() {
			t.Errorf("result with timestamp %s: %v %v %v", stamp, at, before, found)
		}
	}
	singleDigitHour := bytes.Replace(res, []byte(`"2026-11-09T06:30:00.123Z"`), []byte(`"2026-11-09T6:30:00Z"`), 1)
	if at, before, found := ToolResultWindow([][]byte{singleDigitHour}, "toolu_A"); !found || at.Hour() != 6 || before.Sub(at) != time.Second {
		t.Errorf("result with a one-digit hour: %v %v %v", at, before, found)
	}
	at, before, found := ToolResultWindow([][]byte{use, res}, "toolu_A")
	if want := time.Date(2026, 11, 9, 6, 30, 0, 123e6, time.UTC); !found || !at.Equal(want) || !before.Equal(want.Add(time.Millisecond)) {
		t.Errorf("window = [%v, %v), found=%v, want start=%v and one millisecond", at, before, found, want)
	}
	if _, _, found := ToolResultWindow([][]byte{use, res}, ""); found {
		t.Error("an empty id matched")
	}
}
