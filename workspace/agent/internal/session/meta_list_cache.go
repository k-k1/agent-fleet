package session

import (
	"errors"
	"io/fs"
	"os"
	"reflect"
	"sync"
	"time"
)

// The session listings run about once a second between the list poll, the notifiers and the sweeps,
// and archived sessions stay in the directory for good. Opening and parsing every record each time
// cost half a second of CPU per listing with 7,200 of them (#7430), so a listing keeps what it
// parsed and reads a file again only when its stat differs.
//
// Only the listings use it. ReadMeta and ReadMetaState always read the file: they decide on one
// session, and one read is cheap.

// metaSettled is how long a file must have been left alone before its content is remembered.
// Timestamps move in ticks of a few milliseconds and an inode number can be reused at once, so two
// writes in a row can leave the same stat behind; the later one would then never be seen.
const metaSettled = 2 * time.Second

// metaNow is a seam: a test cannot set a file's change time back.
var metaNow = time.Now

type cachedMeta struct {
	sig  metaSig
	meta Meta // never handed out itself, only copies
	refs bool // it holds a pointer, slice or map, so a copy has to be a deep one
}

var metaCache struct {
	mu  sync.Mutex
	dir string
	m   map[string]*cachedMeta // by session name
}

// cachedMetas is a snapshot of what is remembered for dir.
func cachedMetas(dir string) map[string]*cachedMeta {
	metaCache.mu.Lock()
	defer metaCache.mu.Unlock()
	if metaCache.dir != dir {
		return nil
	}
	return metaCache.m
}

// keepMetas makes next what is remembered for dir. A map is never changed once it is stored, so a
// snapshot can be read without the lock.
func keepMetas(dir string, next map[string]*cachedMeta) {
	metaCache.mu.Lock()
	defer metaCache.mu.Unlock()
	metaCache.dir, metaCache.m = dir, next
}

// listMeta is ReadMetaState for a listing: the remembered record while its file is the one that was
// read. entry is what may be remembered, nil for nothing.
func listMeta(name string, have map[string]*cachedMeta, now time.Time) (m *Meta, st MetaState, entry *cachedMeta) {
	path := MetaPath(name)
	fi, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, MetaAbsent, nil
	}
	var before metaSig
	known := false
	if err == nil {
		before, known = metaSigOf(fi)
	}
	if c := have[name]; c != nil && known && c.sig == before {
		// No rememberCWD: the read that filled the entry did it, and nothing forgets one.
		return c.copy(), MetaOK, c
	}
	read, st := ReadMetaState(name)
	if st != MetaOK || !known || !before.settled(now) {
		return &read, st, nil
	}
	// The file may have been replaced between the stat and the read.
	fi, err = os.Stat(path)
	if err != nil {
		return &read, st, nil
	}
	if after, ok := metaSigOf(fi); !ok || after != before {
		return &read, st, nil
	}
	entry = &cachedMeta{sig: before, meta: read, refs: hasRefs(reflect.ValueOf(&read).Elem())}
	return entry.copy(), st, entry
}

// listMetaDir reads every record of the directory, in the order of its listing. m is the callee's
// own, and nil unless st is MetaOK.
func listMetaDir(size func(n int), each func(name string, m *Meta, st MetaState)) error {
	dir := MetaDir()
	ents, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	have, now := cachedMetas(dir), metaNow()
	size(max(len(have), 16))
	next, changed := make(map[string]*cachedMeta, len(ents)), false
	for _, e := range ents {
		name, ok := metaFileName(e)
		if !ok {
			continue
		}
		m, st, entry := listMeta(name, have, now)
		if entry != nil {
			next[name] = entry
			changed = changed || entry != have[name]
		}
		if st != MetaOK {
			m = nil
		}
		each(name, m, st)
	}
	if changed || len(next) != len(have) {
		keepMetas(dir, next)
	}
	return nil
}

func (c *cachedMeta) copy() *Meta {
	m := c.meta
	if c.refs {
		deepCopy(reflect.ValueOf(&m).Elem())
	}
	return &m
}

// refFields are the exported fields of a struct type that can refer to other memory, by index.
var refFields sync.Map // reflect.Type -> []int

func refFieldsOf(t reflect.Type) []int {
	if v, ok := refFields.Load(t); ok {
		return v.([]int)
	}
	idx := []int{}
	for i := range t.NumField() {
		if f := t.Field(i); f.IsExported() && canRefer(f.Type) {
			idx = append(idx, i)
		}
	}
	refFields.Store(t, idx)
	return idx
}

// canRefer reports whether a value of type t can hold something deepCopy has to copy.
func canRefer(t reflect.Type) bool {
	switch t.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Map, reflect.Interface:
		return true
	case reflect.Array:
		return canRefer(t.Elem())
	case reflect.Struct:
		return len(refFieldsOf(t)) > 0
	}
	return false
}

// hasRefs reports a non-nil pointer, slice, map or interface in an exported field of v.
func hasRefs(v reflect.Value) bool {
	switch v.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Map, reflect.Interface:
		return !v.IsNil()
	case reflect.Array:
		for i := range v.Len() {
			if hasRefs(v.Index(i)) {
				return true
			}
		}
	case reflect.Struct:
		for _, i := range refFieldsOf(v.Type()) {
			if hasRefs(v.Field(i)) {
				return true
			}
		}
	}
	return false
}

// deepCopy replaces everything v refers to with a copy, in place. Unexported fields stay shared: a
// record comes out of json.Unmarshal, which sets none, and time.Time is immutable.
func deepCopy(v reflect.Value) {
	switch v.Kind() {
	case reflect.Pointer:
		if !v.IsNil() {
			n := reflect.New(v.Type().Elem())
			n.Elem().Set(v.Elem())
			deepCopy(n.Elem())
			v.Set(n)
		}
	case reflect.Slice:
		if !v.IsNil() {
			n := reflect.MakeSlice(v.Type(), v.Len(), v.Len())
			reflect.Copy(n, v)
			for i := range n.Len() {
				deepCopy(n.Index(i))
			}
			v.Set(n)
		}
	case reflect.Map:
		if !v.IsNil() {
			n := reflect.MakeMapWithSize(v.Type(), v.Len())
			for it := v.MapRange(); it.Next(); {
				e := reflect.New(v.Type().Elem()).Elem()
				e.Set(it.Value())
				deepCopy(e)
				n.SetMapIndex(it.Key(), e)
			}
			v.Set(n)
		}
	case reflect.Interface:
		if !v.IsNil() {
			e := reflect.New(v.Elem().Type()).Elem()
			e.Set(v.Elem())
			deepCopy(e)
			v.Set(e)
		}
	case reflect.Array:
		for i := range v.Len() {
			deepCopy(v.Index(i))
		}
	case reflect.Struct:
		for _, i := range refFieldsOf(v.Type()) {
			deepCopy(v.Field(i))
		}
	}
}
