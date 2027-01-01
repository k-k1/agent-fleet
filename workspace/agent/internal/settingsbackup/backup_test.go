package settingsbackup

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/testguard"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/userinstr"
)

func TestMain(m *testing.M) { os.Exit(testguard.Run(m, nil)) }

// clock gives the test a home of its own and a time it moves by hand.
func clock(t *testing.T) *time.Time {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	at := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	now = func() time.Time { return at }
	t.Cleanup(func() { now, syncFile, failed = time.Now, (*os.File).Sync, nil })
	return &at
}

func prefs(kv ...any) State {
	m := map[string]any{}
	for i := 0; i < len(kv); i += 2 {
		m[kv[i].(string)] = kv[i+1]
	}
	return State{Prefs: m}
}

// save is one successful write of the settings.
func save(before, after State) { Change(before, after)() }

func copies(t *testing.T) []Copy {
	t.Helper()
	c, _, err := Status()
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func read(t *testing.T, c Copy) File {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(Dir(), c.Name))
	if err != nil {
		t.Fatal(err)
	}
	var f File
	if err := json.Unmarshal(b, &f); err != nil {
		t.Fatal(err)
	}
	return f
}

func TestACopyIsTheStateBeforeTheFirstChangeAfterAQuietHour(t *testing.T) {
	at := clock(t)
	save(prefs("termSize", 1), prefs("termSize", 2))
	*at = at.Add(50 * time.Minute)
	save(prefs("termSize", 2), prefs("termSize", 3))
	// The hour runs from the last change, not from the last copy.
	*at = at.Add(50 * time.Minute)
	save(prefs("termSize", 3), prefs("termSize", 4))
	if got := copies(t); len(got) != 1 || read(t, got[0]).Prefs["termSize"] != 1.0 || got[0].Reason != ReasonChange {
		t.Fatalf("copies: %+v", got)
	}
	*at = at.Add(quiet)
	save(prefs("termSize", 4), prefs("termSize", 5))
	if got := copies(t); len(got) != 2 || read(t, got[0]).Prefs["termSize"] != 4.0 {
		t.Fatalf("copies: %+v", got)
	}
}

func TestLearnedDataNeitherCopiesNorRestartsTheHour(t *testing.T) {
	at := clock(t)
	save(prefs("termSize", 1), prefs("termSize", 2))
	*at = at.Add(50 * time.Minute)
	save(prefs("launchHistory", "a"), prefs("launchHistory", "b"))
	*at = at.Add(20 * time.Minute)
	save(prefs("quickReplies", "a"), prefs("quickReplies", "b"))
	if got := copies(t); len(got) != 1 {
		t.Fatalf("learned data made a copy: %+v", got)
	}
	// 70 minutes after the last change of a setting.
	save(prefs("termSize", 2), prefs("termSize", 3))
	if got := copies(t); len(got) != 2 {
		t.Fatalf("learned data restarted the hour: %+v", got)
	}
}

func TestACopyHoldsOnlyWhatTheListAllows(t *testing.T) {
	clock(t)
	token := "ghp_" + strings.Repeat("a1B2", 9)
	off := false
	before := prefs("termSize", 13, "quickReplies", []any{"sent once"}, "theme", "dark", "notAKey", 1,
		"ttsUserDict", map[string]any{"x": token})
	before.Instructions = userinstr.State{Text: "use " + token + "\n", Prefs: userinstr.Prefs{Enabled: &off}}
	save(before, prefs("termSize", 14))
	got := copies(t)
	f := read(t, got[0])
	if len(f.Prefs) != 1 || f.Prefs["termSize"] != 13.0 || f.Instructions.Text != nil || f.Instructions.Enabled == nil || *f.Instructions.Enabled {
		t.Fatalf("file: %+v", f)
	}
	for _, name := range []string{"connections", "mcp_servers", "learned_replies", "secret_scan:prefs.ttsUserDict", "secret_scan:instructions.text", "not_listed_preferences", "not_listed:prefs.quickReplies"} {
		if !slices.Contains(f.LeftOut, name) {
			t.Errorf("left_out lacks %s: %v", name, f.LeftOut)
		}
	}
	if f.Version != Version {
		t.Errorf("version %d", f.Version)
	}
	if b, _ := os.ReadFile(filepath.Join(Dir(), got[0].Name)); strings.Contains(string(b), token) {
		t.Error("the token is in the file")
	}
	for path, mode := range map[string]os.FileMode{Dir(): 0o700, filepath.Join(Dir(), got[0].Name): 0o600} {
		if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != mode {
			t.Errorf("%s: %v %v", path, fi, err)
		}
	}
}

func TestAnItemWithoutAClassIsNotWritten(t *testing.T) {
	var l itemList
	if err := json.Unmarshal([]byte(`{"prefs":[{"key":"a","items":[{"id":"x","class":"ordinary"}]},
		{"key":"b","items":[{"id":"y","class":""}]},{"key":"c","items":[]}]}`), &l); err != nil {
		t.Fatal(err)
	}
	if got := allowedKeys(l.Prefs); len(got) != 1 || !got["a"] {
		t.Fatalf("allowed: %v", got)
	}
	// The Console's test holds the file to the list; this one holds it to what is read here: no field
	// this side would not understand, and every entry accepted.
	keys, fields := allowed()
	d := json.NewDecoder(bytes.NewReader(itemsJSON))
	d.DisallowUnknownFields()
	l = itemList{}
	if err := d.Decode(&l); err != nil {
		t.Fatal(err)
	}
	if len(keys) != len(l.Prefs) || len(keys) < 50 || !keys["agentLaunchDefaults"] || keys["launchHistory"] || keys["quickReplies"] {
		t.Fatalf("keys: %d of %d", len(keys), len(l.Prefs))
	}
	if !fields["text"] || !fields["enabled"] || !fields["targets"] || len(fields) != 3 {
		t.Fatalf("fields: %v", fields)
	}
}

func TestTheOldestCopiesGoEachSortOnItsOwn(t *testing.T) {
	at := clock(t)
	for i := range keepBefore + 3 {
		*at = at.Add(time.Minute)
		if _, err := Before(ReasonImport, prefs("termSize", i)); err != nil {
			t.Fatal(err)
		}
	}
	for i := range keepChange + 3 {
		*at = at.Add(2 * time.Hour)
		save(prefs("termSize", i), prefs("termSize", i+1))
	}
	got := copies(t)
	imports := 0
	for _, c := range got {
		if c.Reason == ReasonImport {
			imports++
		}
	}
	if imports != keepBefore || len(got)-imports != keepChange {
		t.Fatalf("%d of imports, %d of changes", imports, len(got)-imports)
	}
	if oldest := read(t, got[len(got)-1]); oldest.Prefs["termSize"] != 3.0 {
		t.Fatalf("the oldest left: %v", oldest.Prefs)
	}
}

func TestACopyIsNeverWrittenOver(t *testing.T) {
	clock(t)
	for i := range 2 {
		if _, err := Before(ReasonImport, prefs("termSize", i)); err != nil {
			t.Fatal(err)
		}
	}
	got := copies(t)
	if len(got) != 2 || read(t, got[0]).Prefs["termSize"] == read(t, got[1]).Prefs["termSize"] {
		t.Fatalf("copies: %+v", got)
	}
}

// A full disk fails at the write or at the sync: the older copies stay, none is pruned, and no part
// of a file is left under a copy's name.
func TestAFailedCopyTouchesNoOlderOne(t *testing.T) {
	at := clock(t)
	for i := range keepBefore {
		*at = at.Add(time.Minute)
		if _, err := Before(ReasonImport, prefs("termSize", i)); err != nil {
			t.Fatal(err)
		}
	}
	had := copies(t)
	syncFile = func(*os.File) error { return errors.New("no space left on device") }
	if _, err := Before(ReasonImport, prefs("termSize", 99)); err == nil {
		t.Fatal("the copy was reported made")
	}
	if got := copies(t); !slices.Equal(got, had) {
		t.Fatalf("copies changed: %+v", got)
	}
	if left, _ := filepath.Glob(filepath.Join(Dir(), ".new-*")); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}

	// The first sort: the write goes on, the failure is kept for Settings, and the next change tries again.
	save(prefs("termSize", 1), prefs("termSize", 2))
	if _, f, _ := Status(); f == nil || f.Reason != ReasonChange {
		t.Fatalf("failure: %+v", f)
	}
	syncFile = (*os.File).Sync
	*at = at.Add(time.Minute)
	save(prefs("termSize", 2), prefs("termSize", 3))
	got, f, _ := Status()
	if f != nil || len(got) != keepBefore+1 || read(t, got[0]).Prefs["termSize"] != 2.0 {
		t.Fatalf("after the disk is back: %+v %+v", f, got[0])
	}
}

func TestAStateThatCouldNotBeReadIsNotCopied(t *testing.T) {
	clock(t)
	bad := State{Prefs: map[string]any{}, Err: errors.New("unreadable")}
	if _, err := Before(ReasonRestore, bad); err == nil {
		t.Fatal("copied as empty")
	}
	save(bad, prefs("termSize", 2))
	if got, f, _ := Status(); len(got) != 0 || f == nil {
		t.Fatalf("%+v %+v", got, f)
	}
}

// A password under a name, deep inside an allowed preference: only the name of the preference shows.
func TestASecretInsideACompoundValueIsLeftOut(t *testing.T) {
	clock(t)
	secret := "Zq8vK2mXw9" + "RtL4bNc7Hs"
	for _, v := range []any{
		map[string]any{"old": map[string]any{"password": secret}},
		[]any{map[string]any{"client_secret": []any{secret}}},
	} {
		save(prefs("keybindings", v), prefs("keybindings", "x"))
		got := copies(t)
		b, err := os.ReadFile(filepath.Join(Dir(), got[0].Name))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), secret) || !slices.Contains(read(t, got[0]).LeftOut, "secret_scan:prefs.keybindings") {
			t.Fatalf("%s", b)
		}
		if err := os.RemoveAll(Dir()); err != nil {
			t.Fatal(err)
		}
	}
}

// A clock set back neither stops the copies nor makes the newest one the first to go.
func TestTheClockGoingBack(t *testing.T) {
	at := clock(t)
	save(prefs("termSize", 1), prefs("termSize", 2))
	// The marker is on disk, as after a restart, and ahead of the clock.
	*at = at.Add(-48 * time.Hour)
	save(prefs("termSize", 2), prefs("termSize", 3))
	got := copies(t)
	if len(got) != 2 || read(t, got[0]).Prefs["termSize"] != 2.0 {
		t.Fatalf("copies: %+v", got)
	}
	for i := range keepChange - 1 {
		*at = at.Add(2 * time.Hour)
		save(prefs("termSize", 100+i), prefs("termSize", 101+i))
	}
	got = copies(t)
	if len(got) != keepChange || read(t, got[len(got)-1]).Prefs["termSize"] != 2.0 {
		t.Fatalf("the one made after the clock went back was not kept: %d, oldest %v", len(got), read(t, got[len(got)-1]).Prefs)
	}
}

func TestTheFolderIsTheMembersAloneAndAnUndurableCopyIsTakenBack(t *testing.T) {
	clock(t)
	if err := os.MkdirAll(Dir(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(Dir(), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Before(ReasonImport, prefs("termSize", 1)); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(Dir()); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("%v %v", fi.Mode(), err)
	}
	// The file is written and named, and the folder cannot be synced.
	syncFile = func(f *os.File) error {
		if fi, err := f.Stat(); err != nil || fi.IsDir() {
			return errors.New("input/output error")
		}
		return nil
	}
	if _, err := Before(ReasonImport, prefs("termSize", 2)); err == nil {
		t.Fatal("reported made")
	}
	if got := copies(t); len(got) != 1 {
		t.Fatalf("a copy that failed is listed: %+v", got)
	}
}

func TestAnUnknownKeyIsNotWritten(t *testing.T) {
	clock(t)
	if _, err := Before(ReasonImport, prefs("someone@example.com", 1, "launchTemplates", 2)); err != nil {
		t.Fatal(err)
	}
	got := copies(t)
	b, err := os.ReadFile(filepath.Join(Dir(), got[0].Name))
	if err != nil {
		t.Fatal(err)
	}
	left := read(t, got[0]).LeftOut
	if strings.Contains(string(b), "someone") || !slices.Contains(left, "not_listed_preferences") || !slices.Contains(left, "not_listed:prefs.launchTemplates") {
		t.Fatalf("%s", b)
	}
}

// A copy reported made is one the list shows, and nothing is removed for one that is not.
func TestNumbersUsedUp(t *testing.T) {
	at := clock(t)
	for i := range keepBefore {
		*at = at.Add(time.Minute)
		if _, err := Before(ReasonImport, prefs("termSize", i)); err != nil {
			t.Fatal(err)
		}
	}
	last := fmt.Sprintf("%s%d-%s-%s%s", prefix, uint64(maxSeq-1), at.Format(timeFormat), ReasonImport, suffix)
	if err := os.WriteFile(filepath.Join(Dir(), last), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	had := copies(t)
	if name, err := Before(ReasonImport, prefs("termSize", 99)); err == nil {
		t.Fatalf("reported made: %s", name)
	}
	if got := copies(t); !slices.Equal(got, had) {
		t.Fatalf("copies changed: %d of %d", len(got), len(had))
	}
}
