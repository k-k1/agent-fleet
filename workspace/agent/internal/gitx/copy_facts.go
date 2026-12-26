package gitx

import (
	"context"
	"errors"
	"strings"
)

// CopyFacts says what a working copy holds that no remote was seen to have.
type CopyFacts struct {
	Head   string // the checked-out commit, "" on an unborn branch
	Branch string
	Dirty  bool // staged, unstaged or untracked files
	// OnRemote says a remote-tracking ref holds Head (see HeadOnRemote). HasRemote false means there is nowhere to push, which is not the
	// same as a commit nobody pushed.
	OnRemote  bool
	HasRemote bool
}

// CopyFactsOf reads dir's CopyFacts. Unlike HeadOnRemote and the repository list it answers an
// error when any of its git reads fails: a caller that reports unsaved work must be able to say
// "could not be read" instead of "clean" or "not pushed". Head, branch and changes are of one git
// call, and the remote is asked about that commit by name, so a branch switch in between cannot
// pair one commit with the other's answer.
func CopyFactsOf(ctx context.Context, dir string) (CopyFacts, error) {
	run := func(args ...string) (string, error) {
		out, err := CmdContext(ctx, dir, args...).Output()
		return string(out), err
	}
	out, err := run("status", "--porcelain=v2", "--branch")
	if err != nil {
		return CopyFacts{}, err
	}
	st := parseGitStatus(out)
	f := CopyFacts{Branch: st.Branch, Dirty: st.Dirty}
	remotes, err := run("remote")
	if err != nil {
		return CopyFacts{}, err
	}
	f.HasRemote = strings.TrimSpace(remotes) != ""
	if st.Unborn {
		return f, nil
	}
	for _, line := range strings.Split(out, "\n") {
		if oid, ok := strings.CutPrefix(line, "# branch.oid "); ok {
			f.Head = strings.TrimSpace(oid)
		}
	}
	if f.Head == "" {
		return CopyFacts{}, errors.New("git status named no commit")
	}
	seen, err := run("for-each-ref", "--count=1", "--contains="+f.Head, "--format=%(refname)", "refs/remotes/")
	if err != nil {
		return CopyFacts{}, err
	}
	f.OnRemote = strings.TrimSpace(seen) != ""
	return f, nil
}
