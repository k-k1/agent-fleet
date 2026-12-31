package projectx

import (
	"context"
	"fmt"
	"slices"
	"testing"
)

func TestDeletedSessionsAreKeptUpToABound(t *testing.T) {
	home(t)
	ctx := context.Background()
	if err := change(ctx, func(f *file) error {
		for i := range deletedKept {
			f.Deleted = append(f.Deleted, DeletedSession{Session: fmt.Sprint("s", i), Projects: []string{"a"}})
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"s0", "new"} { // s0 is noted again, so s1 is the oldest
		if err := NoteDeleted(ctx, name, []string{"b"}); err != nil {
			t.Fatal(err)
		}
	}
	for name, want := range map[string][]string{"s0": {"b"}, "new": {"b"}, "s1": nil, "s2": {"a"}} {
		if got, err := ProjectsOfDeleted(name); err != nil || !slices.Equal(got, want) {
			t.Errorf("%s: %v %v", name, got, err)
		}
	}
}
