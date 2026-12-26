package gitx

import "strings"

// CopyFacts says what a working copy holds that no remote was seen to have.
type CopyFacts struct {
	Head   string // the checked-out commit, "" on an unborn branch
	Branch string
	Dirty  bool // staged, unstaged or untracked files
	// OnRemote is HeadOnRemote. HasRemote false means there is nowhere to push, which is not the
	// same as a commit nobody pushed.
	OnRemote  bool
	HasRemote bool
}

// CopyFactsOf reads dir's CopyFacts. Unlike HeadOnRemote and the repository list it answers an
// error when any of its git reads fails: a caller that reports unsaved work must be able to say
// "could not be read" instead of "clean" or "not pushed".
func CopyFactsOf(dir string) (CopyFacts, error) {
	st, err := GitStatus(dir)
	if err != nil {
		return CopyFacts{}, err
	}
	f := CopyFacts{Branch: st.Branch, Dirty: st.Dirty}
	remotes, err := Run(dir, "remote")
	if err != nil {
		return CopyFacts{}, err
	}
	f.HasRemote = strings.TrimSpace(remotes) != ""
	if st.Unborn {
		return f, nil
	}
	if f.Head, err = Run(dir, "rev-parse", "HEAD"); err != nil {
		return CopyFacts{}, err
	}
	if f.OnRemote, err = headOnRemoteEnv(dir, nil); err != nil {
		return CopyFacts{}, err
	}
	return f, nil
}
