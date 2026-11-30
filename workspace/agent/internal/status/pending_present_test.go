package status

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Only a file the file system says does not exist is absent: one that cannot even be stat'ed may
// still hold the member's question.
func TestPendingPayloadPresentCountsWhatCannotBeStated(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	const sid = "sid-present"
	if PendingPayloadPresent(sid) {
		t.Fatal("present with no files")
	}
	WritePendingQuestion(sid, json.RawMessage(`[{"question":"q"}]`))
	if !PendingPayloadPresent(sid) {
		t.Fatal("absent with a question file")
	}
	dir := filepath.Dir(pendingQuestions.Path(sid))
	if !strings.HasPrefix(dir, home+string(filepath.Separator)) {
		t.Fatalf("the store is outside the test's home: %s", dir)
	}
	if err := os.Chmod(dir, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	if _, err := os.Lstat(pendingQuestions.Path(sid)); err == nil {
		t.Skip("the file can still be stat'ed (running as root?)")
	}
	if !PendingPayloadPresent(sid) {
		t.Fatal("a question that cannot be stat'ed was taken for none")
	}
}
