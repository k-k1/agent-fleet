package main

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

// A base clone that loses its repository while a recreate runs is reported as gone, through
// both ways in (the archive's restore and the recreate dialog), and ~/repos, a repository
// holding the same commit and branch name, is left as it was.
func TestRecreateReportsABaseCloneLostMidway(t *testing.T) {
	lose := func(t *testing.T, parent string) {
		t.Helper()
		if err := os.Rename(filepath.Join(parent, ".git"), filepath.Join(parent, ".git.gone")); err != nil {
			t.Error(err)
		}
	}
	losses := map[string]func(t *testing.T, parent string){
		// Before anything is read: there is then no candidate.
		"before the candidates": func(t *testing.T, parent string) {
			recreateParentChecked = func() { lose(t, parent) }
			t.Cleanup(func() { recreateParentChecked = nil })
		},
		// Once the copy is added: the step that lays the uncommitted work over it then fails.
		"during the add": func(t *testing.T, parent string) {
			hook := "#!/bin/sh\nmv '" + filepath.Join(parent, ".git") + "' '" + filepath.Join(parent, ".git.gone") + "'\n"
			if err := os.WriteFile(filepath.Join(parent, ".git", "hooks", "post-checkout"), []byte(hook), 0o755); err != nil {
				t.Fatal(err)
			}
		},
	}
	ways := []struct {
		name string
		// only, when set, is the one loss the way can be asked for after.
		only string
		post func(t *testing.T, e tombstoneEnv, out any)
	}{
		{"restore", "", func(t *testing.T, e tombstoneEnv, out any) {
			do(t, e.srv, "POST", "/cleanup/archives/"+worktreeArchives(t, e.srv)[0].ID+"/restore", nil, http.StatusConflict, out)
		}},
		{"recreate", "", func(t *testing.T, e tombstoneEnv, out any) {
			do(t, e.srv, "POST", "/repos/app@wt-x/recreate", map[string]any{"source": "deleted", "branch": "wt-x"}, http.StatusNotFound, out)
		}},
		// With the clone gone, the folder's name is all that is left to offer. The name asked for
		// is taken in ~/repos, which must not be what answers.
		{"recreate on a new branch", "before the candidates", func(t *testing.T, e tombstoneEnv, out any) {
			do(t, e.srv, "POST", "/repos/app@wt-x/recreate", map[string]any{"source": "new", "branch": "wt-x", "new_branch": "wt-x"}, http.StatusNotFound, out)
		}},
	}
	for loss, arrange := range losses {
		for _, way := range ways {
			if way.only != "" && way.only != loss {
				continue
			}
			t.Run(way.name+" "+loss, func(t *testing.T) {
				e := tombstoneSetup(t)
				// An inherited one would name the repository in place of the one found from a folder.
				for _, key := range []string{"GIT_DIR", "GIT_COMMON_DIR", "GIT_WORK_TREE"} {
					t.Setenv(key, "")
					if err := os.Unsetenv(key); err != nil {
						t.Fatal(err)
					}
				}
				do(t, e.srv, "DELETE", "/repos/app@wt-x?force=true", nil, http.StatusOK, nil)
				// ~/repos holds what a walk up from the clone would look for.
				outer := filepath.Dir(e.parent)
				gitAt(t, outer, "init", "-q", "-b", "main")
				gitAt(t, outer, "fetch", "-q", e.parent, "wt-x:refs/heads/wt-x")
				// With the clone's branch gone, the recreate makes one, and its cleanup deletes it.
				gitAt(t, e.parent, "branch", "-q", "-D", "wt-x")
				state := func() string {
					return gitAt(t, outer, "for-each-ref") + gitAt(t, outer, "worktree", "list", "--porcelain")
				}
				before := state()
				arrange(t, e.parent)

				var res struct{ Error struct{ Code string } }
				way.post(t, e, &res)
				if res.Error.Code != errCodeRecreateParentMissing {
					t.Fatalf("code = %q, want %q", res.Error.Code, errCodeRecreateParentMissing)
				}
				if after := state(); after != before {
					t.Fatalf("~/repos' repository changed:\n%s\nwas:\n%s", after, before)
				}
				if _, err := os.Stat(filepath.Join(e.parent, ".git")); !os.IsNotExist(err) {
					t.Fatalf("the clone kept its repository, so nothing was tested: %v", err)
				}
			})
		}
	}
}
