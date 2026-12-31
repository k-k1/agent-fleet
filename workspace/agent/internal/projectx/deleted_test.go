package projectx

import (
	"context"
	"errors"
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
		if err := errors.Join(NoteDeleted(ctx, name, []string{"b"}), SettleDeleted(ctx, name, true)); err != nil {
			t.Fatal(err)
		}
	}
	// One that is not deleted after all pushes none out.
	if err := NoteDeleted(ctx, "stays", []string{"b"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := ProjectsOfDeleted("stays"); len(got) != 1 {
		t.Errorf("not noted before the deletion: %v", got)
	}
	if err := SettleDeleted(ctx, "stays", false); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string][]string{"s0": {"b"}, "new": {"b"}, "s1": nil, "s2": {"a"}, "stays": nil} {
		if got, err := ProjectsOfDeleted(name); err != nil || !slices.Equal(got, want) {
			t.Errorf("%s: %v %v", name, got, err)
		}
	}
}

// Deletions under way push none out, whatever the order they end in.
func TestUnsettledDeletionsAreNotCounted(t *testing.T) {
	home(t)
	ctx := context.Background()
	if err := change(ctx, func(f *file) error {
		for i := range deletedKept - 1 {
			f.Deleted = append(f.Deleted, DeletedSession{Session: fmt.Sprint("s", i), Projects: []string{"a"}})
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(NoteDeleted(ctx, "a", []string{"b"}), NoteDeleted(ctx, "b", []string{"b"}),
		SettleDeleted(ctx, "b", true), SettleDeleted(ctx, "a", false)); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]int{"s0": 1, "a": 0, "b": 1} {
		if got, err := ProjectsOfDeleted(name); err != nil || len(got) != want {
			t.Errorf("%s: %v %v", name, got, err)
		}
	}
}
