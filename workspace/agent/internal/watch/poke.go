package watch

import (
	"context"
	"sort"
	"strings"
	"time"
)

// pokeMinGap is the least time between two reads of one subject that pokes can cause. A webhook
// is only a hint that something changed: a replayed or forged delivery therefore costs at most
// one read per gap and per subject, whatever its rate.
const pokeMinGap = 10 * time.Second

// Subjects returns the distinct subjects of the live watches, sorted, with their source. The
// Agent registers exactly this set with the Control Plane (ADR 0133 §4), so the first watch of a
// subject adds it and the end of the last one removes it.
func (e *Engine) Subjects() []SubjectRef {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.load()
	seen := map[SubjectID]bool{}
	var out []SubjectRef
	for _, s := range e.state.Subs {
		if s.Done || s.Builtin != "" || seen[s.Subject] {
			continue
		}
		seen[s.Subject] = true
		out = append(out, SubjectRef{Source: s.Source, Subject: s.Subject})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Subject < out[j].Subject })
	return out
}

// SubjectRef names a watched subject and its source.
type SubjectRef struct {
	Source  string
	Subject SubjectID
}

// Poke brings the next read of subject forward, to now or, when it was read less than
// pokeMinGap ago, to the end of that gap. It reports whether a live watch holds the subject.
// A subject in backoff keeps its backoff: a failing provider is not helped by more requests.
// Poke carries no data; the read is made by the source with the member's own connection.
func (e *Engine) Poke(source string, subject SubjectID) bool {
	return e.PokeMatching(source, func(s SubjectID) bool { return s == subject })
}

// PokeMatching pokes every live subject of source for which match is true and reports whether
// there was one. It exists for a poke that names a group of subjects rather than one: a workflow
// watch's subject carries a floor that a webhook cannot know, so the delivery names the workflow
// and all of its watches are brought forward. match runs under the engine's lock.
func (e *Engine) PokeMatching(source string, match func(SubjectID) bool) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.load()
	held := map[SubjectID]bool{}
	for _, s := range e.state.Subs {
		if s.Source == source && !s.Done && s.Builtin == "" && !held[s.Subject] && match(s.Subject) {
			held[s.Subject] = true
		}
	}
	changed := false
	for subject := range held {
		ss, ok := e.state.Subjects[subject]
		if !ok {
			continue
		}
		at := e.now()
		ss.PokedAt = at // kept in backoff too: the retry must not use an answer from before it
		e.state.Subjects[subject] = ss
		changed = true
		if ss.Fails > 0 {
			continue
		}
		if next := ss.LastPoll.Add(pokeMinGap); next.After(at) {
			at = next
		}
		if at.Before(ss.NextPoll) {
			ss.NextPoll = at
			e.state.Subjects[subject] = ss
		}
	}
	if changed {
		e.save()
	}
	return len(held) > 0
}

type pokedSinceKey struct{}

// WithPokedSince marks a read as one a poke brought forward: the source must not answer from
// anything it learned before t.
func WithPokedSince(ctx context.Context, t time.Time) context.Context {
	return context.WithValue(ctx, pokedSinceKey{}, t)
}

// PokedSince is the time of the poke that caused this read, or the zero time for a scheduled one.
func PokedSince(ctx context.Context) time.Time {
	t, _ := ctx.Value(pokedSinceKey{}).(time.Time)
	return t
}

// GitHubPullRequest matches the github source's subject of repo#number. The repository is
// compared without case: a subject keeps the spelling its watch was made with, and GitHub treats
// "Owner/Repo" and "owner/repo" as one repository.
func GitHubPullRequest(repo string, number int) func(SubjectID) bool {
	return func(s SubjectID) bool {
		r, n, ok := parseGHSubject(s)
		return ok && n == number && strings.EqualFold(r, repo)
	}
}

// BitbucketPullRequest matches the bitbucket source's subject of repo#number. The repository is
// compared without case: a subject is lower-cased when made (ParseBitbucketRef), and Bitbucket
// treats workspace and slug that way.
func BitbucketPullRequest(repo string, number int) func(SubjectID) bool {
	return func(s SubjectID) bool {
		r, n, ok := parseBBSubject(s)
		return ok && n == number && strings.EqualFold(r, repo)
	}
}
