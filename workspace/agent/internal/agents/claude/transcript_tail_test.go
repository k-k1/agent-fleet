package claude

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func turnLine(i int) string {
	return fmt.Sprintf(`{"type":"user","uuid":"u%06d","message":{"content":"%s"}}`, i, strings.Repeat("x", 40)) + "\n"
}

func turnLines(from, to int) string {
	var b strings.Builder
	for i := from; i < to; i++ {
		b.WriteString(turnLine(i))
	}
	return b.String()
}

// polledProbe is a transcript, a func that polls it and checks the answer against a whole read, and
// a func giving the bytes the polls read since it was last called.
func polledProbe(t *testing.T) (path string, poll func(what string) [][]byte, read func() int) {
	t.Helper()
	path = filepath.Join(t.TempDir(), "x.jsonl")
	var n int
	transcriptBytesRead = func(k int) { n += k }
	t.Cleanup(func() {
		transcriptBytesRead = func(int) {}
		polledMu.Lock()
		clear(polledFiles)
		polledMu.Unlock()
	})
	poll = func(what string) [][]byte {
		t.Helper()
		got, err := readPolled(path)
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		want, err := readJSONLLinesErr(path, false)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != len(want) || (len(want) > 0 && !reflect.DeepEqual(got, want)) {
			t.Fatalf("%s: %d lines, want the %d a whole read gives", what, len(got), len(want))
		}
		return got
	}
	return path, poll, func() int { k := n; n = 0; return k }
}

func keptFiles() int {
	polledMu.Lock()
	defer polledMu.Unlock()
	return len(polledFiles)
}

func put(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func appendTo(t *testing.T, path, s string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(s); err != nil {
		t.Fatal(err)
	}
}

func TestAPollReadsOnlyWhatIsNew(t *testing.T) {
	path, poll, read := polledProbe(t)
	put(t, path, turnLines(0, 5000))
	first := poll("first")
	if n := read(); n != 5000*len(turnLine(0)) {
		t.Fatalf("the first poll read %d bytes", n)
	}
	poll("unchanged")
	if n := read(); n != 0 {
		t.Errorf("a poll of an unchanged file read %d bytes", n)
	}
	for i := 5000; i < 5010; i++ {
		appendTo(t, path, turnLine(i))
		poll("appended")
		if n := read(); n > polledTail+len(turnLine(0)) {
			t.Errorf("a poll after one new line read %d bytes", n)
		}
	}
	if len(first) != 5000 || string(first[4999])+"\n" != turnLine(4999) {
		t.Error("the lines handed out first have changed")
	}
}

func TestAPollHoldsAHalfWrittenLineBack(t *testing.T) {
	path, poll, _ := polledProbe(t)
	put(t, path, turnLine(0)+turnLine(1)[:20])
	poll("half")
	appendTo(t, path, turnLine(1)[20:]+"\n  \n"+turnLine(2)[:7])
	poll("completed, with blank lines and another half")
	appendTo(t, path, turnLine(2)[7:])
	if got := poll("whole"); len(got) != 3 {
		t.Errorf("%d lines, want 3", len(got))
	}
}

func TestAPollSeesAChangedFile(t *testing.T) {
	const n = 3000 // several times polledTail
	base := turnLines(0, n)
	for name, change := range map[string]func(t *testing.T, path string){
		"shorter": func(t *testing.T, path string) { put(t, path, turnLines(0, 10)) },
		"empty":   func(t *testing.T, path string) { put(t, path, "") },
		"another file that goes on from the same end": func(t *testing.T, path string) {
			put(t, path+".new", strings.Replace(base, "u000001", "u999999", 1)+turnLines(n, n+5))
			if err := os.Rename(path+".new", path); err != nil {
				t.Fatal(err)
			}
		},
		"a line taken out at the start, then more": func(t *testing.T, path string) {
			put(t, path, turnLines(1, n+5))
		},
		"the last line taken out, then more": func(t *testing.T, path string) {
			put(t, path, turnLines(0, n-1)+turnLines(n, n+5))
		},
		"same size, other text": func(t *testing.T, path string) {
			put(t, path, strings.Replace(base, "u000001", "u999999", 1))
			later := time.Now().Add(time.Hour)
			if err := os.Chtimes(path, later, later); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			path, poll, _ := polledProbe(t)
			put(t, path, base)
			poll("before")
			change(t, path)
			poll("after")
			appendTo(t, path, turnLines(9000, 9002))
			poll("appended after")
		})
	}
}

func TestAPollOfAMissingFileFailsAndRecovers(t *testing.T) {
	path, poll, _ := polledProbe(t)
	put(t, path, turnLines(0, 3))
	poll("before")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if got, err := readPolled(path); err == nil || got != nil {
		t.Fatalf("a deleted file gave %d lines, err %v", len(got), err)
	}
	if keptFiles() != 0 {
		t.Error("a deleted file is still kept")
	}
	put(t, path, turnLines(0, 4))
	poll("back")
}

func TestPolledTranscriptsAreBounded(t *testing.T) {
	old := polledBytes
	t.Cleanup(func() { polledBytes = old })
	path, poll, read := polledProbe(t)
	body := turnLines(0, 100)
	put(t, path, body)
	polledBytes = int64(len(body)) * 7 / 2 // two fit with their slices, three would without
	dir := t.TempDir()
	poll("first")
	for i := range 5 {
		p := filepath.Join(dir, fmt.Sprint(i))
		put(t, p, body)
		if _, err := readPolled(p); err != nil {
			t.Fatal(err)
		}
	}
	if n := keptFiles(); n != 2 {
		t.Errorf("%d files kept, want 2", n)
	}
	polledBytes = 10
	poll("too large to keep")
	polledMu.Lock()
	kept := polledFiles[path] != nil
	polledMu.Unlock()
	if kept {
		t.Error("a file over the bound is kept")
	}
	read()
	poll("too large to keep, again")
	if n := read(); n != len(body) {
		t.Errorf("read %d bytes, want the whole file", n)
	}
}

func TestPolledTranscriptsAreDroppedWhenNobodyPolls(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		path, poll, _ := polledProbe(t)
		polledMu.Lock()
		polledTimer = nil // one of another test runs on the real clock
		polledMu.Unlock()
		kept := func() int {
			synctest.Wait()
			return keptFiles()
		}
		put(t, path, turnLines(0, 3))
		for range 10 {
			poll("polled")
			time.Sleep(polledIdle / 2)
		}
		if kept() != 1 {
			t.Error("dropped while it is polled")
		}
		time.Sleep(2 * polledIdle)
		if kept() != 0 {
			t.Error("still kept after nobody polled it")
		}
	})
}

func TestPollsBesideAWriter(t *testing.T) {
	path, _, _ := polledProbe(t)
	transcriptBytesRead = func(int) {}
	const n = 400
	put(t, path, turnLine(0))
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for seen := 0; seen < n; {
				lines, err := readPolled(path)
				if err != nil || len(lines) < seen {
					t.Errorf("%d lines after %d, err %v", len(lines), seen, err)
					return
				}
				for i := seen; i < len(lines); i++ {
					if string(lines[i])+"\n" != turnLine(i) {
						t.Errorf("line %d is %q", i, lines[i])
						return
					}
				}
				seen = len(lines)
			}
		})
	}
	for i := 1; i < n; i++ {
		appendTo(t, path, turnLine(i)[:30])
		appendTo(t, path, turnLine(i)[30:])
	}
	wg.Wait()
}

func TestFileHasTurn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.jsonl")
	stub := `{"type":"summary","summary":"x"}` + "\n"
	for _, marker := range []string{`"type":"user"`, `"type":"assistant"`} {
		// Every way a marker can lie across the first two blocks.
		for at := resumableBlock - 5; at < resumableBlock+2*len(marker)+20; at++ {
			put(t, path, strings.Repeat(" ", at)+marker)
			if !fileHasTurn(path) {
				t.Fatalf("%s at %d is not found", marker, at)
			}
		}
	}
	put(t, path, strings.Repeat(stub, 5000))
	if fileHasTurn(path) {
		t.Error("a stub counts as a conversation")
	}
	if fileHasTurn(path + ".gone") {
		t.Error("a missing file counts as a conversation")
	}
}
