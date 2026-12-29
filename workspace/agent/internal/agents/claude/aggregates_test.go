package claude

import (
	"fmt"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
)

// aggregateLines is a conversation that moves every aggregate, some of them across several lines.
func aggregateLines() [][]byte {
	src := []string{
		`{"type":"user","uuid":"u1","parentUuid":null,"message":{"role":"user","content":"go"}}`,
		`{"type":"assistant","uuid":"a1","parentUuid":"u1","message":{"content":[{"type":"tool_use","id":"t1","name":"TaskCreate","input":{"subject":"one"}},{"type":"tool_use","id":"t2","name":"TaskCreate","input":{"tasks":[{"subject":"two"},{"subject":"three"}]}}]}}`,
		`{"type":"assistant","uuid":"a2","parentUuid":"a1","message":{"content":[{"type":"tool_use","id":"q1","name":"AskUserQuestion","input":{"questions":[]}}]}}`,
		`{"type":"queue-operation","operation":"enqueue","content":"first"}`,
		`{"type":"queue-operation","operation":"enqueue","content":"second"}`,
		`{"type":"user","uuid":"r1","parentUuid":"a2","timestamp":"2026-12-29T10:00:00Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"q1","content":"yes"}]}}`,
		`{"type":"assistant","uuid":"a3","parentUuid":"r1","message":{"content":[{"type":"tool_use","id":"t3","name":"TaskUpdate","input":{"taskId":"1","status":"completed"}},{"type":"tool_use","id":"p1","name":"ExitPlanMode","input":{"plan":"do it"}}]}}`,
		`{"type":"queue-operation","operation":"remove","content":"first"}`,
		`{"type":"user","uuid":"r2","parentUuid":"a3","timestamp":"2026-12-29T10:05:00Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"p1","is_error":true,"content":"The user doesn't want to proceed"}]}}`,
		`{"type":"user","uuid":"u2","parentUuid":"a3","message":{"role":"user","content":"stopped"}}`,
		`{"type":"user","uuid":"u3","parentUuid":"a3","message":{"role":"user","content":"instead"}}`,
		`not json`,
		`{"type":"assistant","uuid":"a4","parentUuid":"u3","message":{"content":[{"type":"tool_use","id":"d1","name":"Agent","input":{"prompt":"x"}}]}}`,
		`{"type":"user","uuid":"r3","parentUuid":"a4","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"d1","content":"done"}]}}`,
		`{"type":"queue-operation","operation":"enqueue","content":"third"}`,
	}
	out := make([][]byte, len(src))
	for i, l := range src {
		out[i] = []byte(l)
	}
	return out
}

func fromScratch(lines [][]byte) Aggregates {
	return Aggregates{Rewound: RewoundPrompts(lines), Answers: CollectInteractionAnswers(lines), Settled: SettledAt(lines),
		Tasks: CollectTasks(lines), Queued: CollectQueued(lines)}
}

func sameAggregates(t *testing.T, what string, got, want Aggregates) {
	t.Helper()
	if len(got.Queued) == 0 && len(want.Queued) == 0 {
		got.Queued, want.Queued = nil, nil
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s:\n got %+v\nwant %+v", what, got, want)
	}
}

// countFolded returns a func giving the lines folded since it was last called.
func countFolded(t *testing.T) func() int {
	t.Helper()
	n := 0
	aggregateFolded = func(k int) { n += k }
	t.Cleanup(func() { aggregateFolded = func(int) {} })
	return func() int { k := n; n = 0; return k }
}

func TestAggregatesOfAGrowingTranscript(t *testing.T) {
	lines := aggregateLines()
	full := fromScratch(lines)
	if len(full.Rewound) == 0 || len(full.Answers) != 3 || full.Settled.Question.IsZero() || full.Settled.Plan.IsZero() ||
		len(full.Tasks) != 3 || len(full.Queued) != 1 {
		t.Fatalf("the sample leaves an aggregate empty: %+v", full)
	}
	folded := countFolded(t)
	for i := 0; i <= len(lines); i++ {
		sameAggregates(t, fmt.Sprintf("%d lines", i), ReadAggregates(t.Name(), lines[:i]), fromScratch(lines[:i]))
		if n := folded(); n != min(i, 1) {
			t.Errorf("%d lines: %d parsed, want the new one only", i, n)
		}
	}
	ReadAggregates(t.Name(), lines)
	if n := folded(); n != 0 {
		t.Errorf("unchanged: %d lines parsed again", n)
	}
}

func TestAggregatesStartOverWhenTheTranscriptIsAnotherOne(t *testing.T) {
	lines := aggregateLines()
	changed := append([][]byte(nil), lines...)
	changed[1] = []byte(strings.Replace(string(lines[1]), `"one"`, `"uno"`, 1)) // same length, in the middle
	for name, next := range map[string][][]byte{"shorter": lines[:4], "changed": changed, "changed and longer": append(changed[:len(changed):len(changed)], lines[1]), "empty": nil} {
		path := t.Name() + name
		ReadAggregates(path, lines)
		sameAggregates(t, name, ReadAggregates(path, next), fromScratch(next))
		sameAggregates(t, name+", then the first again", ReadAggregates(path, lines), fromScratch(lines))
	}
}

func TestAggregatesBelongToTheCaller(t *testing.T) {
	lines := aggregateLines()
	a := ReadAggregates(t.Name(), lines)
	clear(a.Rewound)
	clear(a.Answers)
	a.Tasks[0].Subject, a.Queued[0] = "changed", "changed"
	_ = append(a.Queued[:0], "x")
	sameAggregates(t, "after a caller changed its copy", ReadAggregates(t.Name(), lines), fromScratch(lines))
}

func TestAggregatesAreBoundedAndSafeTogether(t *testing.T) {
	lines := aggregateLines()
	want := fromScratch(lines)
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range 60 {
				n := len(lines) - (i+g)%3
				got := ReadAggregates(fmt.Sprintf("%s-%d", t.Name(), i%(aggregatesKept+4)), lines[:n])
				if n == len(lines) && !reflect.DeepEqual(got.Answers, want.Answers) {
					t.Error("a wrong answer beside other readers")
				}
			}
		}()
	}
	wg.Wait()
	if n := len(aggregates); n > aggregatesKept {
		t.Errorf("%d states kept, want at most %d", n, aggregatesKept)
	}
}

func BenchmarkAggregates(b *testing.B) {
	path := os.Getenv("AF_BENCH_TRANSCRIPT")
	if path == "" {
		b.Skip("AF_BENCH_TRANSCRIPT is not set")
	}
	lines, err := readJSONLLinesErr(path, false)
	if err != nil {
		b.Fatal(err)
	}
	b.Run("scratch", func(b *testing.B) {
		for b.Loop() {
			fromScratch(lines)
		}
	})
	b.Run("remembered", func(b *testing.B) {
		ReadAggregates(path, lines)
		for b.Loop() {
			ReadAggregates(path, lines)
		}
	})
}
