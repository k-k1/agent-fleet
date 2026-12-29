package session

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"
)

// settledDir is an empty records' directory in which every file counts as left alone for long.
func settledDir(t testing.TB) string {
	dir := t.TempDir()
	t.Setenv("AF_SESSIONS_DIR", dir)
	prev := metaNow
	metaNow = func() time.Time { return time.Now().Add(time.Hour) }
	t.Cleanup(func() { metaNow = prev })
	return dir
}

func listed(t *testing.T) map[string]Meta {
	t.Helper()
	out := map[string]Meta{}
	for _, m := range ListMetas() {
		out[m.Name] = m
	}
	return out
}

func TestListMetasRemembersAndFollowsChanges(t *testing.T) {
	dir := settledDir(t)
	WriteMeta(Meta{Name: "a", Title: "one"})
	WriteMeta(Meta{Name: "b", Title: "bee"})
	listed(t)
	if have := cachedMetas(dir); len(have) != 2 {
		t.Fatalf("%d records remembered, want 2", len(have))
	}
	// What a listing answers from is the memory: a planted entry shows.
	have := cachedMetas(dir)
	planted := *have["b"]
	planted.meta.Title = "planted"
	keepMetas(dir, map[string]*cachedMeta{"a": have["a"], "b": &planted})
	if got := listed(t)["b"].Title; got != "planted" {
		t.Fatalf("b = %q: the listing read the file again", got)
	}

	WriteMeta(Meta{Name: "b", Title: "eeb"}) // the same size
	if got := listed(t)["b"].Title; got != "eeb" {
		t.Errorf("after a rewrite b = %q, want eeb", got)
	}
	// Written in place, with the old size and modification time: only the change time differs.
	p := MetaPath("a")
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(Meta{Name: "a", Title: "two"})
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, fi.ModTime(), fi.ModTime()); err != nil {
		t.Fatal(err)
	}
	if got := listed(t)["a"].Title; got != "two" {
		t.Errorf("after a write in place a = %q, want two", got)
	}

	if err := os.WriteFile(p, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	metas, unreadable, err := ListMetasChecked()
	if err != nil || len(metas) != 1 || len(unreadable) != 1 || unreadable[0] != "a" {
		t.Errorf("a broken record: %d metas, unreadable %v, %v", len(metas), unreadable, err)
	}
	RemoveMeta("b")
	if got := listed(t); len(got) != 0 {
		t.Errorf("after the removal: %v", got)
	}
	if have := cachedMetas(dir); len(have) != 0 {
		t.Errorf("still remembered: %d", len(have))
	}
}

// Two writes within one tick of the filesystem's clock can leave the same stat behind.
func TestListMetasDoesNotRememberAFreshFile(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("AF_SESSIONS_DIR", dir)
	WriteMeta(Meta{Name: "a"})
	if got := listed(t); len(got) != 1 {
		t.Fatalf("listed %v", got)
	}
	if n := len(cachedMetas(dir)); n != 0 {
		t.Errorf("%d records remembered right after their write", n)
	}
	metaNow = func() time.Time { return time.Now().Add(-time.Hour) } // the clock was set back
	defer func() { metaNow = time.Now }()
	listed(t)
	if n := len(cachedMetas(dir)); n != 0 {
		t.Errorf("%d records from the future remembered", n)
	}
}

// fill sets every exported field below v to something, so that a field added later is covered too.
func fill(v reflect.Value, depth int) {
	if v.Type() == reflect.TypeFor[time.Time]() {
		v.Set(reflect.ValueOf(time.Unix(1, 0).UTC()))
		return
	}
	switch v.Kind() {
	case reflect.Pointer:
		if depth > 0 {
			v.Set(reflect.New(v.Type().Elem()))
			fill(v.Elem(), depth-1)
		}
	case reflect.Slice:
		if depth > 0 {
			v.Set(reflect.MakeSlice(v.Type(), 1, 1))
			fill(v.Index(0), depth-1)
		}
	case reflect.Map:
		if depth > 0 {
			k, e := reflect.New(v.Type().Key()).Elem(), reflect.New(v.Type().Elem()).Elem()
			fill(k, depth-1)
			fill(e, depth-1)
			v.Set(reflect.MakeMap(v.Type()))
			v.SetMapIndex(k, e)
		}
	case reflect.Struct:
		for i := range v.NumField() {
			if v.Type().Field(i).IsExported() {
				fill(v.Field(i), depth)
			}
		}
	case reflect.String:
		v.SetString("x")
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int64, reflect.Int32:
		v.SetInt(7)
	case reflect.Float64:
		v.SetFloat(7)
	default:
		// shared does not look into such a field either: teach both before Meta gets one.
		panic("fill: no case for " + v.Type().String())
	}
}

// shared lists the places where a and b refer to the same memory.
func shared(a, b reflect.Value, at string) (out []string) {
	switch a.Kind() {
	case reflect.Pointer:
		if a.IsNil() || b.IsNil() {
			return nil
		}
		if a.Pointer() == b.Pointer() {
			return []string{at}
		}
		return shared(a.Elem(), b.Elem(), at)
	case reflect.Slice:
		if a.Len() == 0 || b.Len() == 0 {
			return nil
		}
		if a.Pointer() == b.Pointer() {
			return []string{at}
		}
		return shared(a.Index(0), b.Index(0), at+"[]")
	case reflect.Map:
		if !a.IsNil() && a.Pointer() == b.Pointer() {
			return []string{at}
		}
	case reflect.Struct:
		for i := range a.NumField() {
			if f := a.Type().Field(i); f.IsExported() {
				out = append(out, shared(a.Field(i), b.Field(i), at+"."+f.Name)...)
			}
		}
	}
	return out
}

func TestListMetasHandsOutItsOwnCopies(t *testing.T) {
	settledDir(t)
	var full Meta
	fill(reflect.ValueOf(&full).Elem(), 4)
	full.Name = "full"
	WriteMeta(full)
	want, ok := ReadMeta("full")
	if !ok {
		t.Fatal("the record cannot be read")
	}
	first, second := listed(t)["full"], listed(t)["full"]
	if !reflect.DeepEqual(first, want) || !reflect.DeepEqual(second, want) {
		t.Fatalf("a listing differs from the file:\n%+v\n%+v", second, want)
	}
	if first.Links == nil || first.Route == nil {
		t.Fatal("the filled record has no reference to look at")
	}
	third := listed(t)["full"]
	for _, pair := range [][2]Meta{{first, second}, {second, third}} {
		if s := shared(reflect.ValueOf(pair[0]), reflect.ValueOf(pair[1]), "Meta"); len(s) > 0 {
			t.Errorf("two listings share %v: a caller changing one changes the other", s)
		}
	}
}

func TestListMetasConcurrently(t *testing.T) {
	settledDir(t)
	for i := range 20 {
		WriteMeta(Meta{Name: fmt.Sprint("s", i), ForkSids: []string{"x"}})
	}
	var wg sync.WaitGroup
	for g := range 6 {
		wg.Go(func() {
			for i := range 30 {
				if g == 0 {
					WriteMeta(Meta{Name: "s3", ForkSids: []string{"x"}, Title: fmt.Sprint(i)})
				}
				ms := ListMetas()
				if len(ms) != 20 {
					t.Errorf("listed %d sessions, want 20", len(ms))
				}
				for i := range ms {
					ms[i].ForkSids[0] = "mine"
				}
			}
		})
	}
	wg.Wait()
	for _, m := range ListMetas() {
		if m.ForkSids[0] != "x" {
			t.Errorf("%s: a caller's change reached the memory", m.Name)
		}
	}
	if got := listed(t)["s3"].Title; got != "29" {
		t.Errorf("s3 = %q, want its last title", got)
	}
}

// BenchmarkListMetas lists the records of AF_BENCH_SESSIONS_DIR, or 5,000 small ones.
func BenchmarkListMetas(b *testing.B) {
	dir := os.Getenv("AF_BENCH_SESSIONS_DIR")
	if dir == "" {
		dir = settledDir(b)
		for i := range 5000 {
			j, _ := json.Marshal(Meta{Name: fmt.Sprint("s", i), Dir: "/d", Links: []WorkItemLink{{}}})
			if err := os.WriteFile(filepath.Join(dir, fmt.Sprint("s", i, ".json")), j, 0o600); err != nil {
				b.Fatal(err)
			}
		}
	}
	b.Setenv("AF_SESSIONS_DIR", dir)
	ListMetas()
	for b.Loop() {
		ListMetas()
	}
}
