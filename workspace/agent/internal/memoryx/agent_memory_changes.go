package memoryx

// AF-owned agent memory (ADR 0108 decision 8) — the member's after-the-fact view: the list of
// published changes (who, when, what), the diff of one, and the way back from one. Writes are
// published without approval, so this is where a bad memory is found and undone.
//
// A revert never rewrites history. It writes the memory's state from before the change as a
// new change, with a new revision, the member as author and an AF-Revert-Of trailer, through
// the same lock, scan and one-commit step as an agent's write.
//
// The history is not trusted to have been scanned: an import can adopt another environment's
// lineage, and the rules grow. Every value this file returns — trailers, names, project
// info, diffs — is scanned on the way out, and a row or diff that fails is withheld.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

const (
	agentMemChangesDefault = 100
	agentMemChangesMax     = 300
)

// agentMemMember is the author of a change made from the Console. pin, revert and member-save
// write as it only behind the CP's member-origin mark (memberorigin, ADR 0113); the claude and
// muse imports still write as it unsigned (#2014), so there it names the route, not a person.
var agentMemMember = agentMemCaller{Session: "console", Kind: "member"}

var (
	agentMemRepoPathRe = regexp.MustCompile(`^af/(user|projects/[a-z0-9._-]{1,80})/([a-z0-9_][a-z0-9._-]{0,63})\.md$`)
	agentMemCommitRe   = regexp.MustCompile(`^[0-9a-f]{7,64}$`)
	agentMemOps        = map[string]bool{"create": true, "update": true, "forget": true, "revert": true, "import": true, "pin": true, "lint": true, "lint-rename": true, agentMemOpReplace: true, agentMemOpRetire: true, agentMemOpSupersede: true, agentMemOpRetarget: true, agentMemOpRestore: true}
)

// agentMemChangeView is one published change as the Console lists it.
type agentMemChangeView struct {
	Commit        string           `json:"commit"`
	At            string           `json:"at"`
	Op            string           `json:"op"` // create | update | forget | revert | import | pin
	Scope         string           `json:"scope"`
	Project       *agentMemProject `json:"project,omitempty"`
	Name          string           `json:"name"`
	AuthorKind    string           `json:"authorKind"`
	AuthorSession string           `json:"authorSession"`
	RevertOf      string           `json:"revertOf,omitempty"`
	// Also names the other memories one change wrote (a replacement's superseded memories). The
	// change is one unit: Latest and Revertible hold for it only while every side is as it left it.
	Also []string `json:"also,omitempty"`
	// ReviewRun is the background review's run that published the change (ADR 0117), the id
	// "revert this run" takes. Only a well-formed id of a change authored by the review is shown.
	ReviewRun string `json:"reviewRun,omitempty"`
	// Latest is the newest change of this memory in the list, the only one a revert or forget
	// may start from. Live says the memory exists now. Revertible says the history holds a
	// text on at least one side of the change (a forget of a file never committed has none).
	Latest     bool `json:"latest"`
	Live       bool `json:"live"`
	Revertible bool `json:"revertible"`
	// PurgedBefore: the memory's earlier revisions were purged from the history (#1982), so
	// this change cannot be undone; forgetting the memory still can.
	PurgedBefore bool `json:"purgedBefore,omitempty"`
}

// agentMemChangesWire is the change list. Withheld counts rows left out because a value in
// them failed the scan or the expected form. Next is the cursor of the following page (the last
// commit this page scanned, withheld or not): pass it as `before` to read the older changes. Empty
// means the history ends here.
type agentMemChangesWire struct {
	Changes  []agentMemChangeView `json:"changes"`
	Withheld int                  `json:"withheld,omitempty"`
	Next     string               `json:"next,omitempty"`
}

func agentMemCleanText(s string) bool { return len(agentMemScanText("", s)) == 0 }

// agentMemParseRepoPath splits af/<scope dir>/<name>.md.
func agentMemParseRepoPath(p string) (rel, scope, projectID, name string, ok bool) {
	m := agentMemRepoPathRe.FindStringSubmatch(p)
	if m == nil || !agentMemValidName(m[2]) {
		return "", "", "", "", false
	}
	rel = strings.TrimPrefix(p, agentMemRepoPrefix+"/")
	if m[1] == "user" {
		return rel, agentMemScopeUser, "", m[2], true
	}
	return rel, agentMemScopeProject, strings.TrimPrefix(m[1], "projects/"), m[2], true
}

// agentMemTrailers reads the trailer lines of a commit message.
func agentMemTrailers(body string) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(body, "\n") {
		if k, v, ok := strings.Cut(line, ": "); ok && strings.HasPrefix(k, "AF-") {
			out[k] = strings.TrimSpace(v)
		}
	}
	return out
}

// agentMemProjectInfo reads what a project id stands for, for display. A project whose
// project.json is missing, unreadable, behind a symlink or fails the scan is shown by its id.
func agentMemProjectInfo(id string) *agentMemProject {
	p := &agentMemProject{ID: id, Display: id}
	dir, err := agentMemCheckDir("projects/"+id, false)
	if err != nil {
		return p
	}
	b, ok, err := agentMemReadFile(filepath.Join(dir, "project.json"))
	if err != nil || !ok {
		return p
	}
	var v agentMemProject
	if json.Unmarshal(b, &v) != nil || v.Display == "" || !agentMemCleanText(v.Root+"\n"+v.VCS+"\n"+v.Display) {
		return p
	}
	p.Display, p.Root, p.VCS = v.Display, v.Root, v.VCS
	if agentMemRemoteOK(v.Remote) {
		p.Remote = v.Remote
	}
	return p
}

// agentMemAuthorOK holds an author to the forms AF writes, so a trailer from an adopted
// lineage cannot smuggle free text into the list.
func agentMemAuthorOK(kind, sess string) bool {
	kindOK := kind == agentMemUnknown || kind == agentMemMember.Kind || agentMemKindRe.MatchString(kind)
	sessOK := sess == agentMemUnknown || sess == agentMemMember.Session || session.ValidName(sess)
	return kindOK && sessOK
}

// agentMemBlob is one file at a revision. exists=false means the tree does not have it; an
// error means git could not say, which is never read as "absent".
func agentMemBlob(rev, rel string) (data []byte, exists bool, err error) {
	path := agentMemRepoPrefix + "/" + rel
	out, err := memoryGitRun("ls-tree", rev, "--", path)
	if err != nil {
		return nil, false, fmt.Errorf("read agent memory history: %w", err)
	}
	if out == "" {
		return nil, false, nil
	}
	b, err := memoryGit("show", rev+":"+path).Output()
	if err != nil {
		return nil, false, fmt.Errorf("read agent memory history: %w", err)
	}
	return b, true, nil
}

// agentMemParent is a commit's first parent, or "" for a root commit. A git failure is an
// error: read as "no parent", it would turn an update into a create and its revert into a delete.
func agentMemParent(commit string) (string, error) {
	out, err := memoryGitRun("rev-list", "--parents", "-n", "1", commit)
	if err != nil {
		return "", fmt.Errorf("read agent memory history: %w", err)
	}
	f := strings.Fields(out)
	if len(f) == 0 || f[0] != commit {
		return "", fmt.Errorf("read agent memory history: unexpected rev-list output")
	}
	if len(f) == 1 {
		return "", nil
	}
	return f[1], nil
}

// agentMemSides returns the memory's text before and after a commit.
func agentMemSides(commit, rel string) (before []byte, beforeOK bool, after []byte, afterOK bool, err error) {
	if after, afterOK, err = agentMemBlob(commit, rel); err != nil {
		return
	}
	parent, err := agentMemParent(commit)
	if err != nil || parent == "" {
		return
	}
	before, beforeOK, err = agentMemBlob(parent, rel)
	return
}

// agentMemChangeLog is the git log of the published agent-memory commits reachable from rev, newest
// first, as raw records for agentMemChangeFrom. n <= 0 reads them all.
func agentMemChangeLog(rev string, n int) ([][]string, error) {
	args := []string{"log", rev}
	if n > 0 {
		args = append(args, "-n", strconv.Itoa(n))
	}
	args = append(args, "-F", "--grep=AF-Trigger: "+memoryTriggerAgentMemory,
		"--format=%H"+memoryFldSep+"%aI"+memoryFldSep+"%B"+memoryRecSep)
	log, err := memoryGitRun(args...)
	if err != nil {
		return nil, err
	}
	var recs [][]string
	for _, rec := range strings.Split(log, memoryRecSep) {
		f := strings.SplitN(strings.TrimSpace(rec), memoryFldSep, 3)
		if len(f) == 3 {
			recs = append(recs, f)
		}
	}
	return recs, nil
}

// agentMemListChanges is the newest page of agentMemListChangesPage.
func agentMemListChanges(limit int) (agentMemChangesWire, error) {
	return agentMemListChangesPage(limit, "")
}

// agentMemListChangesPage returns one page of the published changes, newest first. `before` is the
// cursor an earlier answer gave as Next: the page then starts at the commit before it. The cursor
// is a commit, not an offset, so a change published between two pages lands ahead of the cursor
// and neither repeats a row nor skips one.
func agentMemListChangesPage(limit int, before string) (agentMemChangesWire, error) {
	if limit <= 0 {
		limit = agentMemChangesDefault
	}
	limit = min(limit, agentMemChangesMax)
	agentMemMu.RLock()
	defer agentMemMu.RUnlock()
	out := agentMemChangesWire{Changes: []agentMemChangeView{}}
	if !memoryHasCommits() {
		return out, nil
	}
	seen := map[string]bool{}
	start := memoryBranch
	if before != "" {
		if !agentMemCommitRe.MatchString(before) {
			return out, memoryErrf(http.StatusBadRequest, errCodeMemoryBadRequest, "before is not a commit")
		}
		_, verr := memoryGitRun("rev-parse", "--verify", "--quiet", before+"^{commit}")
		if verr == nil {
			_, verr = memoryGitRun("merge-base", "--is-ancestor", before, memoryBranch)
		}
		if verr != nil {
			return out, memoryErrf(http.StatusNotFound, errCodeMemoryNotFound, "no such change: the history was rewritten, read it again from the newest")
		}
		parent, err := agentMemParent(before)
		if err != nil {
			return out, err
		}
		if parent == "" {
			return out, nil
		}
		// "Newest change of a path" is decided over everything newer than this page too, so a row
		// whose memory changed after the cursor is not offered a revert the Agent would refuse.
		newer, err := agentMemChangeLog(parent+".."+memoryBranch, 0)
		if err != nil {
			return out, err
		}
		for _, f := range newer {
			_, rel, _, _ := agentMemChangeFrom(f[0], f[1], f[2])
			for _, r := range agentMemChangeRels(f[2], rel) {
				seen[r] = true
			}
		}
		start = parent
	}
	// One more than the page, to know whether an older page exists without offering an empty one.
	recs, err := agentMemChangeLog(start, limit+1)
	if err != nil {
		return out, err
	}
	if len(recs) > limit {
		out.Next = recs[limit-1][0]
		recs = recs[:limit]
	}
	projects := map[string]*agentMemProject{}
	for _, f := range recs {
		v, rel, pid, ok := agentMemChangeFrom(f[0], f[1], f[2])
		// The newest change of a path is decided before any row is withheld, the same way
		// agentMemLatestChange decides it for a revert: otherwise the row before a withheld
		// one would offer a revert the Agent always refuses.
		// A change that wrote several memories is the newest only if it is for each of them.
		rels := agentMemChangeRels(f[2], rel)
		first := rel != ""
		for _, r := range rels {
			if seen[r] {
				first = false
			}
			seen[r] = true
		}
		if !ok {
			out.Withheld++
			continue
		}
		if pid != "" {
			if projects[pid] == nil {
				projects[pid] = agentMemProjectInfo(pid)
			}
			v.Project = projects[pid]
		}
		if first {
			agentMemMarkLatest(&v, rel)
		}
		out.Changes = append(out.Changes, v)
	}
	return out, nil
}

// agentMemMarkLatest sets what only the newest change of a memory carries: that it is the newest,
// whether the memory exists now, and whether the history holds a text to go back to.
func agentMemMarkLatest(v *agentMemChangeView, rel string) {
	v.Latest = true
	_, live, _ := agentMemReadFile(filepath.Join(agentMemDir(), filepath.FromSlash(rel)))
	v.Live = live
	_, beforeOK, _, afterOK, err := agentMemSides(v.Commit, rel)
	v.Revertible = err == nil && (beforeOK || afterOK)
	if len(v.Also) > 0 {
		// The unit goes back as a whole: each replaced memory needs both of its texts.
		dir := filepath.ToSlash(filepath.Dir(rel))
		for _, n := range v.Also {
			_, b, _, a, serr := agentMemSides(v.Commit, dir+"/"+n+".md")
			v.Revertible = v.Revertible && serr == nil && b && a
		}
	}
}

// agentMemChangeRels is every memory path a commit message names: the AF-Memory one first, then
// those of AF-Memory-Also. An entry that is not a memory path is skipped (the row is withheld by
// agentMemChangeFrom; here the paths only decide which later rows are the newest).
func agentMemChangeRels(body, rel string) []string {
	if rel == "" {
		return nil
	}
	rels := []string{rel}
	for _, p := range strings.Split(agentMemTrailers(body)[agentMemAlsoTrailer], ",") {
		if r, _, _, _, ok := agentMemParseRepoPath(strings.TrimSpace(p)); ok && r != rel {
			rels = append(rels, r)
		}
	}
	return rels
}

// agentMemChangeFrom builds a row from one commit, or ok=false when anything in it is not in the
// form AF writes or fails the scan. The trigger is checked again here: --grep matches a line
// anywhere in the message.
func agentMemChangeFrom(commit, at, body string) (v agentMemChangeView, rel, pid string, ok bool) {
	tr := agentMemTrailers(body)
	if tr["AF-Trigger"] != memoryTriggerAgentMemory || !agentMemCommitRe.MatchString(commit) {
		return v, "", "", false
	}
	rel, scope, pid, name, ok := agentMemParseRepoPath(tr["AF-Memory"])
	if !ok {
		return v, "", "", false
	}
	// From here on the path counts for "newest change", whether or not the row is shown.
	if !agentMemOps[tr["AF-Op"]] || !agentMemAuthorOK(tr["AF-Author-Kind"], tr["AF-Author-Session"]) {
		return v, rel, "", false
	}
	if r := tr["AF-Revert-Of"]; r != "" && !agentMemCommitRe.MatchString(r) {
		return v, rel, "", false
	}
	if _, err := time.Parse(time.RFC3339, at); err != nil {
		return v, rel, "", false
	}
	if !agentMemCleanText(name + "\n" + pid + "\n" + tr["AF-Author-Kind"] + "\n" + tr["AF-Author-Session"]) {
		return v, rel, "", false
	}
	alsoRels, alsoOK := agentMemAlsoRels(tr, rel)
	if !alsoOK {
		return v, rel, "", false
	}
	v = agentMemChangeView{
		Commit: commit, At: at, Op: tr["AF-Op"], Scope: scope, Name: name,
		AuthorKind: tr["AF-Author-Kind"], AuthorSession: tr["AF-Author-Session"], RevertOf: tr["AF-Revert-Of"],
		PurgedBefore: tr[agentMemPurgedTrailer] != "",
	}
	for _, a := range alsoRels {
		_, _, _, an, _ := agentMemParseRepoPath(agentMemRepoPrefix + "/" + a)
		if !agentMemCleanText(an) {
			return agentMemChangeView{}, rel, "", false
		}
		v.Also = append(v.Also, an)
	}
	if run := tr[reviewRunTrailer]; reviewIDRe.MatchString(run) && tr["AF-Author-Kind"] == ReviewAuthorKind {
		v.ReviewRun = run
	}
	return v, rel, pid, true
}

// agentMemDiffWire is one change's diff, or the masked findings that withheld it.
type agentMemDiffWire struct {
	Diff     string                `json:"diff"`
	Withheld bool                  `json:"withheld,omitempty"`
	Findings []memorySecretFinding `json:"findings,omitempty"`
}

// agentMemChangeDiff is the diff of one change, limited to the memory it changed and scanned
// before it is returned (the generic memory diff returns history as it is).
func agentMemChangeDiff(commitArg string) (agentMemDiffWire, error) {
	agentMemMu.RLock()
	defer agentMemMu.RUnlock()
	commit, rel, err := agentMemResolveChange(commitArg)
	if err != nil {
		return agentMemDiffWire{}, err
	}
	base, err := agentMemParent(commit)
	if err != nil {
		return agentMemDiffWire{}, err
	}
	if base == "" {
		if base, err = memoryGitRun("hash-object", "-t", "tree", "/dev/null"); err != nil {
			return agentMemDiffWire{}, err
		}
	}
	rels, err := agentMemCommitRels(commit, rel)
	if err != nil {
		return agentMemDiffWire{}, err
	}
	args := []string{"diff", "--no-color", base, commit, "--"}
	for _, r := range rels {
		args = append(args, agentMemRepoPrefix+"/"+r)
	}
	diff, err := memoryGitRun(args...)
	if err != nil {
		return agentMemDiffWire{}, err
	}
	// The raw diff, and both sides decoded the way a reader would see them: a JSON escape in
	// the file hides a value from a scan of the raw text alone.
	findings := agentMemScanText("diff", diff)
	for _, r := range rels {
		before, beforeOK, after, afterOK, err := agentMemSides(commit, r)
		if err != nil {
			return agentMemDiffWire{}, err
		}
		for _, side := range []struct {
			b  []byte
			ok bool
		}{{before, beforeOK}, {after, afterOK}} {
			if !side.ok {
				continue
			}
			if e, ok := agentMemParse(side.b); ok {
				findings = append(findings, agentMemScanText("diff", agentMemPublished(e))...)
			}
		}
	}
	if len(findings) > 0 {
		return agentMemDiffWire{Withheld: true, Findings: findings}, nil
	}
	return agentMemDiffWire{Diff: diff}, nil
}

// agentMemCommitRels is every memory path a commit wrote: its AF-Memory one and its AF-Memory-Also ones.
func agentMemCommitRels(commit, rel string) ([]string, error) {
	body, err := memoryGitRun("log", "-1", "--format=%B", commit)
	if err != nil {
		return nil, err
	}
	// Strict, as the list is: a trailer the row would be withheld for is not reverted from either.
	also, ok := agentMemAlsoRels(agentMemTrailers(body), rel)
	if !ok {
		return nil, memoryErrf(http.StatusConflict, errCodeMemoryConflict, "this change names memories outside its own directory; it cannot be reverted")
	}
	return append([]string{rel}, also...), nil
}

// agentMemResolveChange checks that commitArg names an agent-memory change on main and returns
// it with the memory path it changed.
func agentMemResolveChange(commitArg string) (commit, rel string, err error) {
	if !agentMemCommitRe.MatchString(commitArg) {
		return "", "", memoryErrf(http.StatusBadRequest, errCodeMemoryBadRev, "commit must be a commit id")
	}
	if !memoryHasCommits() {
		return "", "", memoryErrf(http.StatusNotFound, errCodeMemoryBadRev, "no such change")
	}
	commit, err = memoryGitRun("rev-parse", "--verify", "--quiet", commitArg+"^{commit}")
	if err != nil || commit == "" {
		return "", "", memoryErrf(http.StatusNotFound, errCodeMemoryBadRev, "no such change")
	}
	if _, err := memoryGitRun("merge-base", "--is-ancestor", commit, memoryBranch); err != nil {
		return "", "", memoryErrf(http.StatusNotFound, errCodeMemoryBadRev, "no such change in the memory history")
	}
	body, err := memoryGitRun("log", "-1", "--format=%B", commit)
	if err != nil {
		return "", "", err
	}
	tr := agentMemTrailers(body)
	rel, _, pid, name, ok := agentMemParseRepoPath(tr["AF-Memory"])
	if tr["AF-Trigger"] != memoryTriggerAgentMemory || !ok {
		return "", "", memoryErrf(http.StatusBadRequest, errCodeMemoryBadRev, "that commit is not an agent memory change")
	}
	// The path is about to reach a response and a new commit message: refuse, without the
	// value, a change whose name or project id the list would have withheld.
	if !agentMemCleanText(name + "\n" + pid) {
		return "", "", memoryErrf(http.StatusUnprocessableEntity, errCodeMemorySecretDetected,
			"this change is withheld: its memory name or project id looks like a secret")
	}
	return commit, rel, nil
}

// agentMemLatestChange is the newest agent-memory commit on main for one memory path.
func agentMemLatestChange(rel string) (string, error) {
	cs, err := agentMemChangesOf(rel, 1)
	if err != nil || len(cs) == 0 {
		return "", err
	}
	return cs[0].Hash, nil
}

// agentMemChangeRef is one agent-memory commit and its AF-Op trailer.
type agentMemChangeRef struct{ Hash, Op string }

// agentMemChangesOf lists the agent-memory commits on main for one memory path, newest first, at
// most limit of them (0 = all), decided by the same trailer parsing the list uses: git's --grep
// only narrows the candidates, since it also matches a quoted line in a message body and misses a
// line with trailing blanks.
func agentMemChangesOf(rel string, limit int) ([]agentMemChangeRef, error) {
	path := agentMemRepoPrefix + "/" + rel
	// The second --grep finds a change that wrote this memory beside another (AF-Memory-Also); the
	// trailer check below decides which candidates really name the path.
	log, err := memoryGitRun("log", memoryBranch, "-F", "--grep=AF-Memory: "+path, "--grep="+agentMemAlsoTrailer+": ",
		"--format=%H"+memoryFldSep+"%B"+memoryRecSep)
	if err != nil {
		return nil, err
	}
	var out []agentMemChangeRef
	for _, rec := range strings.Split(log, memoryRecSep) {
		f := strings.SplitN(strings.TrimSpace(rec), memoryFldSep, 2)
		if len(f) < 2 {
			continue
		}
		tr := agentMemTrailers(f[1])
		if tr["AF-Trigger"] == memoryTriggerAgentMemory && (tr["AF-Memory"] == path || agentMemAlsoNames(tr, path)) {
			out = append(out, agentMemChangeRef{Hash: f[0], Op: tr["AF-Op"]})
			if limit > 0 && len(out) >= limit {
				break
			}
		}
	}
	return out, nil
}

// agentMemAlsoNames says whether a change's AF-Memory-Also trailer names the repository path.
func agentMemAlsoNames(tr map[string]string, path string) bool {
	for _, p := range strings.Split(tr[agentMemAlsoTrailer], ",") {
		if strings.TrimSpace(p) == path {
			return true
		}
	}
	return false
}

// agentMemImportState is what the history says about the AF copy of rel ("projects/<id>/<name>.md",
// whose bytes are current) relative to the import that created it.
type agentMemImportState int

const (
	// agentMemImportUnknown: the history cannot say (no change recorded, a git error, a missing
	// blob). It is never evidence that AF moved on, nor that it did not.
	agentMemImportUnknown agentMemImportState = iota
	// agentMemImportIntact: the history back to the newest import holds the import's signature
	// (agentMemImportSig), so no AF save, pin or revert has touched the text since. Lifecycle-only
	// writes may follow the import, and the file's bytes may differ from it.
	agentMemImportIntact
	// agentMemImportChanged: a change after the import moved the signature (or the newest change
	// is not an import and nothing links it to one), or the file differs from it (a hand edit).
	agentMemImportChanged
)

// agentMemImportSig is what the import carries and AF's own writers can change: the text, the
// type, the kinds, the provenance and the pin. The lifecycle fields (imports never take them from
// outside) and the bookkeeping a lifecycle write moves (revision, updated, author) are left out,
// so that a lint or consolidation write does not read as the member having edited the copy.
// ok is false for a file that does not parse.
func agentMemImportSig(b []byte) (string, bool) {
	e, ok := agentMemParse(b)
	if !ok {
		return "", false
	}
	ks := append([]string(nil), e.Kinds...)
	sort.Strings(ks)
	v, _ := json.Marshal([]any{e.Name, e.Description, e.Type, ks, e.Source, e.SourceHash, e.Pinned,
		strings.TrimRight(e.Body, "\n")})
	return string(v), true
}

// agentMemImportMaxWalk bounds the history read for one memory: each step costs git processes and
// the import previews and the export call this per file. Running out is Unknown, which every
// consumer treats as "do not overwrite".
const agentMemImportMaxWalk = 50

// agentMemImportStateOf walks the memory's history from the newest change. Every step must hold
// the current signature; a non-import change is skipped only when the previous change of this
// file holds it too (so it moved nothing the signature covers), and an import reached that way is
// Intact. The check is two-sided on purpose: stricter than comparing a change with its
// predecessor alone, so any doubt reads as Changed.
//
// Status and superseded_by are outside the signature even when the member set them: the apply
// path keeps the stored lifecycle whole on an import update (agentMemLife is copied from the live
// entry), so an import never un-shelves a memory, and a shelved one is neither shown to agents nor
// written back. Revisit when a lifecycle field is added that an import update could change.
func agentMemImportStateOf(rel string, current []byte) agentMemImportState {
	commits, err := agentMemChangesOf(rel, agentMemImportMaxWalk+1)
	if err != nil || len(commits) == 0 {
		return agentMemImportUnknown
	}
	curSig, parsed := agentMemImportSig(current)
	blob := func(c agentMemChangeRef) ([]byte, bool, error) { return agentMemBlob(c.Hash, rel) }
	b, ok, err := blob(commits[0])
	for i, c := range commits {
		if err != nil || !ok {
			return agentMemImportUnknown
		}
		if i >= agentMemImportMaxWalk {
			return agentMemImportUnknown
		}
		if i == 0 && bytes.Equal(b, current) {
			if c.Op == "import" {
				return agentMemImportIntact
			}
		} else if sig, sok := agentMemImportSig(b); !parsed || !sok || sig != curSig {
			return agentMemImportChanged
		} else if c.Op == "import" {
			return agentMemImportIntact
		}
		// A non-import change: look at the previous change of this file.
		if i+1 == len(commits) {
			return agentMemImportChanged
		}
		var nb []byte
		nb, ok, err = blob(commits[i+1])
		if err == nil && !ok {
			return agentMemImportChanged // this change created the file
		}
		b = nb
		if err == nil {
			if ps, pok := agentMemImportSig(b); !parsed || !pok || ps != curSig {
				return agentMemImportChanged
			}
		}
	}
	return agentMemImportChanged
}

// agentMemRevertReq undoes one published change, or (Forget) removes the memory as that change
// left it. Ack lets a body that fails the secret scan through; it covers this request only.
type agentMemRevertReq struct {
	Commit string `json:"commit"`
	Forget bool   `json:"forget"`
	Ack    bool   `json:"ack"`
	// ExpectRevision, when set, pins the request to the revision the caller saw: the memory must
	// still be at it, or the request is refused. The list and the change list are read apart, so
	// "the newest change" alone does not prove it is the row the member looked at. 0 = unchecked.
	ExpectRevision int `json:"expectRevision,omitempty"`
}

func agentMemRevOf(b []byte, ok bool) int {
	if !ok {
		return 0
	}
	if e, ok := agentMemParse(b); ok {
		return e.Revision
	}
	return 0
}

// agentMemRevert applies a revert or a forget from the Console. It starts only from the newest
// change of the memory, and only while the memory is still exactly as that change left it:
// reverting anything older would silently drop what came after.
func agentMemRevert(req agentMemRevertReq, now time.Time) (agentMemWriteResult, error) {
	agentMemMu.Lock()
	defer agentMemMu.Unlock()
	memorySnapshotMu.Lock()
	defer memorySnapshotMu.Unlock()

	commit, rel, err := agentMemResolveChange(req.Commit)
	if err != nil {
		return agentMemWriteResult{}, err
	}
	_, scope, _, name, _ := agentMemParseRepoPath(agentMemRepoPrefix + "/" + rel)
	if rels, err := agentMemCommitRels(commit, rel); err != nil {
		return agentMemWriteResult{}, err
	} else if len(rels) > 1 {
		return agentMemRevertGroup(req, commit, rels, now)
	}
	if !req.Forget {
		body, err := memoryGitRun("log", "-1", "--format=%B", commit)
		if err != nil {
			return agentMemWriteResult{}, err
		}
		if agentMemTrailers(body)[agentMemPurgedTrailer] != "" {
			// Without this the missing earlier side would read as "this change created the
			// memory", and undoing it would delete the memory instead of restoring anything.
			return agentMemWriteResult{}, memoryErrf(http.StatusConflict, errCodeMemoryConflict,
				"the earlier revisions of this memory were purged from the history; there is nothing to go back to (forgetting it still works)")
		}
	}
	// Compared by commit, not only by content: after create → forget → create → forget, the
	// first forget and the live store agree that the memory is absent, yet reverting it would
	// bring back the older text.
	latest, err := agentMemLatestChange(rel)
	if err != nil {
		return agentMemWriteResult{}, err
	}
	if latest != commit {
		return agentMemWriteResult{}, memoryErrf(http.StatusConflict, errCodeMemoryConflict,
			"the memory has changed since this change; only its newest change can be reverted")
	}
	scopeDir := filepath.ToSlash(filepath.Dir(rel))
	before, beforeOK, after, afterOK, err := agentMemSides(commit, rel)
	if err != nil {
		return agentMemWriteResult{}, err
	}
	dir, err := agentMemCheckDir(scopeDir, true)
	if err != nil {
		return agentMemWriteResult{}, err
	}
	live, liveOK, err := agentMemReadFile(filepath.Join(dir, name+".md"))
	if err != nil {
		return agentMemWriteResult{}, err
	}
	if liveOK != afterOK || !bytes.Equal(live, after) {
		return agentMemWriteResult{}, memoryErrf(http.StatusConflict, errCodeMemoryConflict,
			"the memory has changed since this change; only its newest change can be reverted")
	}
	if req.ExpectRevision > 0 && (!liveOK || agentMemRevOf(live, liveOK) != req.ExpectRevision) {
		return agentMemWriteResult{}, memoryErrf(http.StatusConflict, errCodeMemoryConflict,
			"the memory is no longer at revision %d; reload the list and try again", req.ExpectRevision)
	}
	tomb, err := agentMemTombRevision(scopeDir, name)
	if err != nil {
		return agentMemWriteResult{}, err
	}
	// Every revision this memory is known to have had is a floor: the store's own record (the
	// live file, the tombstone) can be lost with its directory, the history cannot.
	floor := max(agentMemRevOf(live, liveOK), tomb, agentMemRevOf(after, afterOK), agentMemRevOf(before, beforeOK))
	trailer := "AF-Revert-Of: " + commit

	if req.Forget || !beforeOK {
		// Forgetting the memory, or undoing its creation: either way it goes.
		if !liveOK {
			if !beforeOK {
				return agentMemWriteResult{}, memoryErrf(http.StatusConflict, errCodeMemoryConflict,
					"there is no earlier text to bring back: the history never held this memory's text")
			}
			return agentMemWriteResult{}, memoryErrf(http.StatusConflict, errCodeMemoryConflict, "the memory is already gone")
		}
		base, err := forgetIntent(scopeDir, name)
		if err != nil {
			return agentMemWriteResult{}, err
		}
		if err := agentMemWriteTomb(scopeDir, name, floor); err != nil {
			return agentMemWriteResult{}, err
		}
		op, extra := "forget", []string{}
		if !req.Forget {
			op, extra = "revert", []string{trailer}
		}
		rev, err := agentMemApplyLocked([]agentMemChange{{Rel: rel, Delete: true}}, op, rel, agentMemMember, now, extra...)
		if err != nil {
			return agentMemWriteResult{}, err
		}
		agentMemClearUsage(scopeDir, name)
		forgetDone(scopeDir, name, base)
		return agentMemWriteResult{Name: name, Scope: scope, Revision: agentMemRevOf(live, liveOK), Commit: rev, Deleted: true}, nil
	}

	e, ok := agentMemParse(before)
	if !ok {
		return agentMemWriteResult{}, memoryErrf(http.StatusConflict, errCodeMemoryConflict, "the earlier version cannot be read as a memory")
	}
	e.Name, e.Scope = name, scope
	// The pin comes back as `before` had it. Only the newest change can be reverted, so live is
	// that change's result, and a change that moved the pin is a pin change alone.
	e.Revision = floor + 1
	e.AuthorKind, e.AuthorSession = agentMemMember.Kind, agentMemMember.Session
	e.Updated = now.UTC().Format(time.RFC3339)
	data := agentMemRender(e)
	if !req.Ack {
		findings := append(agentMemScanText("memory", agentMemPublished(e)), agentMemScanText("memory", string(data))...)
		if len(findings) > 0 {
			return agentMemWriteResult{}, &agentMemSecretErr{Findings: findings}
		}
	}
	rev, err := agentMemApplyLocked([]agentMemChange{{Rel: rel, Data: data}}, "revert", rel, agentMemMember, now, trailer)
	if err != nil {
		return agentMemWriteResult{}, err
	}
	if !liveOK {
		agentMemRemoveTomb(scopeDir, name)
		agentMemClearUsage(scopeDir, name)
	}
	return agentMemWriteResult{Name: name, Scope: scope, Revision: e.Revision, Commit: rev, Created: !liveOK}, nil
}

// LooksSecret reports that text holds something the memory secret scan would refuse.
func LooksSecret(text string) bool { return !agentMemCleanText(text) }
