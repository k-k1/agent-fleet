package copilot

import (
	"os"
	"strings"
	"testing"
)

// hugeEvent is one events.jsonl line past transcript.LineScanner's limit.
var hugeEvent = `{"type":"tool.execution_complete","data":{"toolCallId":"t","success":true,"result":{"content":"` +
	strings.Repeat("x", 9<<20) + `"}},"timestamp":"2026-11-13T01:00:02Z"}` + "\n"

func TestOversizedLineKeepsLaterEvents(t *testing.T) {
	p := writeFixture(t, `{"type":"user.message","data":{"content":"before"}}`+"\n"+hugeEvent+
		`{"type":"user.message","data":{"content":"after"}}`+"\n")
	turns := parseEvents(p)
	if len(turns) != 2 || turns[1].Text != "after" || turns[1].Idx != 3 {
		t.Fatalf("turns after an oversized line: %d, want \"after\" at line 3", len(turns))
	}
}

func TestOversizedLineKeepsLaterFailure(t *testing.T) {
	p := writeFixture(t, hugeEvent+
		`{"type":"session.error","data":{"message":"stream died","errorType":"query"}}`+"\n")
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if got := failureFrom(f, 0, false); got != "stream died" {
		t.Fatalf("failure after an oversized line = %q", got)
	}
}

// A damaged row, however long, is no sign that the turn recovered.
func TestOversizedDamagedRowKeepsFailure(t *testing.T) {
	p := writeFixture(t, `{"type":"session.error","data":{"message":"stream died","errorType":"query"}}`+"\n"+
		`{"type":"assistant.message","data":{"content":"`+strings.Repeat("x", 9<<20)+`"}}}`+"\n")
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if got := failureFrom(f, 0, false); got != "stream died" {
		t.Fatalf("failure = %q", got)
	}
}
