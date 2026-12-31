package uiprefs

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func parsed(t *testing.T, s string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatalf("%s: %v", s, err)
	}
	return m
}

func changes(t *testing.T, s string) []Change {
	t.Helper()
	var c []Change
	if err := json.Unmarshal([]byte(s), &c); err != nil {
		t.Fatalf("%s: %v", s, err)
	}
	return c
}

func TestApply(t *testing.T) {
	const prefs = `{"wrap":false,"hidden":{"claude":["fable"],"codex":["a"]},"nothing":null,"launch":{"claude":{"model":"opus","effort":"high"}}}`
	for name, c := range map[string]struct {
		changes  string
		want     string     // the result, or
		conflict [][]string // the places refused, or
		bad      bool
	}{
		"a value":                        {changes: `[{"path":["wrap"],"was":false,"now":true}]`, want: `{"wrap":true,"hidden":{"claude":["fable"],"codex":["a"]},"nothing":null,"launch":{"claude":{"model":"opus","effort":"high"}}}`},
		"one agent inside a key":         {changes: `[{"path":["hidden","codex"],"was":["a"],"now":["a","b"]}]`, want: `{"wrap":false,"hidden":{"claude":["fable"],"codex":["a","b"]},"nothing":null,"launch":{"claude":{"model":"opus","effort":"high"}}}`},
		"a new place makes its parents":  {changes: `[{"path":["new","x","y"],"now":1}]`, want: `{"wrap":false,"hidden":{"claude":["fable"],"codex":["a"]},"nothing":null,"new":{"x":{"y":1}},"launch":{"claude":{"model":"opus","effort":"high"}}}`},
		"a removal":                      {changes: `[{"path":["hidden","codex"],"was":["a"]}]`, want: `{"wrap":false,"hidden":{"claude":["fable"]},"nothing":null,"launch":{"claude":{"model":"opus","effort":"high"}}}`},
		"removing nothing leaves it out": {changes: `[{"path":["gone","x"]}]`, want: prefs},
		"a stored null counts as absent": {changes: `[{"path":["nothing","x"],"now":1}]`, want: `{"wrap":false,"hidden":{"claude":["fable"],"codex":["a"]},"nothing":{"x":1},"launch":{"claude":{"model":"opus","effort":"high"}}}`},
		"another value is there": {changes: `[{"path":["launch","claude","effort"],"was":"high","now":"low"},{"path":["launch","claude","model"],"was":"sonnet","now":"haiku"}]`,
			conflict: [][]string{{"launch", "claude", "model"}}},
		"a value where none was seen":  {changes: `[{"path":["wrap"],"now":true}]`, conflict: [][]string{{"wrap"}}},
		"nothing where one was seen":   {changes: `[{"path":["gone"],"was":1,"now":2}]`, conflict: [][]string{{"gone"}}},
		"below a value, not an object": {changes: `[{"path":["wrap","x"],"now":true}]`, conflict: [][]string{{"wrap", "x"}}},
		"removing below a value":       {changes: `[{"path":["wrap","x"]}]`, conflict: [][]string{{"wrap", "x"}}},
		"no change":                    {changes: `[]`, bad: true},
		"no place":                     {changes: `[{"path":[],"now":{}}]`, bad: true},
		"an empty key":                 {changes: `[{"path":[""],"now":1}]`, bad: true},
		"too deep":                     {changes: `[{"path":["a","b","c","d","e","f","g","h","i"],"now":1}]`, bad: true},
		"the same place twice":         {changes: `[{"path":["wrap"],"was":false,"now":true},{"path":["wrap"],"was":false,"now":false}]`, bad: true},
		"a place inside another":       {changes: `[{"path":["hidden"],"was":{},"now":{}},{"path":["hidden","codex"],"was":["a"],"now":[]}]`, bad: true},
	} {
		t.Run(name, func(t *testing.T) {
			before := parsed(t, prefs)
			got, err := Apply(before, changes(t, c.changes))
			var conflict *ConflictError
			switch {
			case c.bad:
				if !errors.Is(err, ErrBadEdit) || got != nil {
					t.Fatalf("got %v, %v; want a bad edit", got, err)
				}
			case c.conflict != nil:
				if !errors.As(err, &conflict) || got != nil || !reflect.DeepEqual(conflict.Paths, c.conflict) {
					t.Fatalf("got %v, %v; want a conflict at %v", got, err, c.conflict)
				}
			default:
				if err != nil || !reflect.DeepEqual(got, parsed(t, c.want)) {
					t.Fatalf("got %v, %v; want %s", got, err, c.want)
				}
			}
			if !reflect.DeepEqual(before, parsed(t, prefs)) {
				t.Fatalf("the preferences given were changed: %v", before)
			}
		})
	}
}

// Writing back what Read answers for a file it could not read would erase the member's settings.
func TestReadForWrite(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if got, broken, err := ReadForWrite(); err != nil || broken != nil || got == nil || len(got) != 0 {
		t.Fatalf("no file: %v, %q, %v", got, broken, err)
	}
	if err := os.MkdirAll(filepath.Dir(Path()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(Path(), []byte(`{"wrap":tr`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, broken, err := ReadForWrite(); err != nil || got == nil || len(got) != 0 || string(broken) != `{"wrap":tr` {
		t.Fatalf("a broken file: %v, %q, %v", got, broken, err)
	}
	// A directory in its place cannot be read at all: an error, not an empty object.
	if err := os.Remove(Path()); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(Path(), 0o700); err != nil {
		t.Fatal(err)
	}
	if got, _, err := ReadForWrite(); err == nil {
		t.Fatalf("an unreadable file read as %v", got)
	}
}

// The kernel resolves "link/.." from the directory the link leads to. A write that cleaned the path
// first would replace a file of the same name somewhere else and leave the real one as it was.
func TestAWriteReachesTheFileThatIsRead(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Dir(Path())
	real := filepath.Join(home, "store", "real.json")
	for _, d := range []string{dir, filepath.Join(home, "store", "deep")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(real, []byte(`{"wrap":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(home, "store", "deep"), filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("link/../real.json", Path()); err != nil {
		t.Fatal(err)
	}
	if got, _, err := ReadForWrite(); err != nil || got["wrap"] != true {
		t.Fatalf("read %v, %v", got, err)
	}
	if err := WriteAtomic([]byte(`{"wrap":false}`)); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(real); string(b) != `{"wrap":false}` {
		t.Fatalf("the file read still holds %s", b)
	}
}

func TestEncode(t *testing.T) {
	if b, err := Encode(map[string]any{"a": "<&>"}); err != nil || string(b) != `{"a":"<&>"}` {
		t.Fatalf("got %s, %v", b, err)
	}
	var deep any
	for range 10_001 {
		deep = []any{deep}
	}
	if _, err := Encode(map[string]any{"a": deep}); err == nil {
		t.Fatal("stored something that cannot be read back")
	}
}

// A name that cannot be looked at is not the end of the chain: what lies behind it is unknown.
func TestLinkChainStopsOnlyAtWhatIsNotThere(t *testing.T) {
	dir := t.TempDir()
	for name, c := range map[string]struct {
		to string
		ok bool
	}{
		"dangling":   {"missing", true},
		"unreadable": {strings.Repeat("n", 300), false}, // ENAMETOOLONG, also for root
	} {
		at := filepath.Join(dir, name)
		if err := os.Symlink(c.to, at); err != nil {
			t.Fatal(err)
		}
		if chain, err := linkChain(at); (err == nil) != c.ok {
			t.Errorf("%s: %v, %v", name, chain, err)
		}
	}
}
