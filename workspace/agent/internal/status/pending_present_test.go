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

// CarriedOwed judges the TTL without deleting: an expired carried file stays for the sweep, and
// one that cannot be read counts as owed.
func TestCarriedOwedNeverDeletesAndKeepsWhatItCannotRead(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const sid = "sid-carried"
	old := Carried{Kind: "permission", Permission: "Bash", CapturedAt: time.Now().Add(-2 * CarriedTTL).Format(time.RFC3339)}
	if err := carriedFiles.Write(sid, old); err != nil {
		t.Fatal(err)
	}
	if CarriedOwed(sid) {
		t.Fatal("an expired carried interaction counted as owed")
	}
	if _, err := os.Stat(carriedFiles.Path(sid)); err != nil {
		t.Fatalf("CarriedFresh removed the expired file: %v", err)
	}
	if !PutCarried(sid+"2", Carried{Kind: "permission", Permission: "Bash"}, "halt") || !CarriedOwed(sid+"2") {
		t.Fatal("a fresh carried interaction did not count")
	}
	if CarriedOwed(sid + "absent") {
		t.Fatal("no file counted as owed")
	}
	if err := os.WriteFile(carriedFiles.Path(sid+"3"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !CarriedOwed(sid + "3") {
		t.Fatal("a carried file that cannot be read counted as none")
	}
	badTime := Carried{Kind: "question", Questions: json.RawMessage(`[{"question":"q"}]`), CapturedAt: "yesterday"}
	if err := carriedFiles.Write(sid+"4", badTime); err != nil {
		t.Fatal(err)
	}
	if !CarriedOwed(sid + "4") {
		t.Fatal("a carried question whose capture time cannot be parsed counted as expired")
	}
}
