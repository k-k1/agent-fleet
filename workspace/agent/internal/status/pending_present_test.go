package status

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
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

// CarriedFresh judges the TTL without deleting: an expired carried file stays for the sweep.
func TestCarriedFreshNeverDeletes(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const sid = "sid-carried"
	old := Carried{Kind: "permission", Permission: "Bash", CapturedAt: time.Now().Add(-2 * CarriedTTL).Format(time.RFC3339)}
	if err := carriedFiles.Write(sid, old); err != nil {
		t.Fatal(err)
	}
	if CarriedFresh(sid) {
		t.Fatal("an expired carried interaction counted as fresh")
	}
	if _, err := os.Stat(carriedFiles.Path(sid)); err != nil {
		t.Fatalf("CarriedFresh removed the expired file: %v", err)
	}
	if !PutCarried(sid+"2", Carried{Kind: "permission", Permission: "Bash"}, "halt") || !CarriedFresh(sid+"2") {
		t.Fatal("a fresh carried interaction did not count")
	}
}
