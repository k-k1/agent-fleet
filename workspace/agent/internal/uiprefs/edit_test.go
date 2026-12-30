package uiprefs

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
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
	if got, err := ReadForWrite(); err != nil || len(got) != 0 {
		t.Fatalf("no file: %v, %v", got, err)
	}
	if err := os.MkdirAll(filepath.Dir(Path()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(Path(), []byte(`{"wrap":tr`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := ReadForWrite(); err != nil || len(got) != 0 {
		t.Fatalf("a broken file: %v, %v", got, err)
	}
	if b, err := os.ReadFile(Path() + ".broken"); err != nil || string(b) != `{"wrap":tr` {
		t.Fatalf("the broken file was not kept: %q, %v", b, err)
	}
	// A directory in its place cannot be read at all: an error, not an empty object.
	if err := os.Remove(Path()); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(Path(), 0o700); err != nil {
		t.Fatal(err)
	}
	if got, err := ReadForWrite(); err == nil {
		t.Fatalf("an unreadable file read as %v", got)
	}
}
