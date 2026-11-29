package workitems

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type pokeCall struct {
	provider, repo string
	number         int
}

func detailWithPoke(t *testing.T, in string) (int, []pokeCall) {
	code, reads := detailWithRead(t, in)
	var calls []pokeCall
	for _, r := range reads {
		calls = append(calls, pokeCall{r.Provider, r.Repo, r.Number})
	}
	return code, calls
}

func detailWithRead(t *testing.T, in string) (int, []PRRead) {
	t.Helper()
	got := make(chan PRRead, 4)
	h := WorkItemsDetailHandler(func(r PRRead) { got <- r })
	w := httptest.NewRecorder()
	h(w, httptest.NewRequest("POST", "/work-items/detail", strings.NewReader(in)))
	// The poke runs on its own goroutine; give it a moment, then take what arrived.
	var calls []PRRead
	timeout := time.After(200 * time.Millisecond)
	for {
		select {
		case c := <-got:
			calls = append(calls, c)
		case <-timeout:
			return w.Code, calls
		}
	}
}

// #5501: a GitHub pull request read pokes the watches on it, once, with the repository and number
// of the key; an issue, a failed read and a provider without a poke-able source poke nothing.
func TestWorkItemsDetailPokesTheWatchesOfAPullRequest(t *testing.T) {
	seedGitHubToken(t)
	fakeGitHub(t, map[string]string{
		"/repos/o/r/pulls/3":  `{"title":"p","state":"open","base":{"repo":{"full_name":"o/r"}},"head":{}}`,
		"/repos/o/r/issues/4": `{"title":"i","state":"open"}`,
	})
	code, calls := detailWithPoke(t, `{"provider":"github","key":"o/r#3","kind":"pr"}`)
	if code != http.StatusOK || len(calls) != 1 || calls[0] != (pokeCall{"github", "o/r", 3}) {
		t.Fatalf("pull request read: status %d, pokes %v; want one poke of o/r#3", code, calls)
	}
	if code, calls := detailWithPoke(t, `{"provider":"github","key":"o/r#4"}`); code != http.StatusOK || len(calls) != 0 {
		t.Errorf("issue read: status %d, pokes %v; want none", code, calls)
	}
	if code, calls := detailWithPoke(t, `{"provider":"github","key":"o/r#5","kind":"pr"}`); code == http.StatusOK || len(calls) != 0 {
		t.Errorf("failed read: status %d, pokes %v; want an error and no poke", code, calls)
	}
}

// #5502: the hook gets what the read said, stamped with the time its call was sent, so the Agent's
// PR cache can merge it by send time and honour what was actually read.
func TestWorkItemsDetailHandsTheReadToTheHook(t *testing.T) {
	seedGitHubToken(t)
	fakeGitHub(t, map[string]string{
		"/repos/o/r/pulls/3": `{"title":"p","state":"closed","merged":true,"base":{"repo":{"full_name":"o/r"}},"head":{"sha":"abc"}}`,
	})
	before := time.Now()
	code, reads := detailWithRead(t, `{"provider":"github","key":"o/r#3","kind":"pr"}`)
	if code != http.StatusOK || len(reads) != 1 {
		t.Fatalf("status %d, reads %v", code, reads)
	}
	r := reads[0]
	if r.Provider != "github" || r.Repo != "o/r" || r.Number != 3 || r.Title != "p" || r.State != "done" || !r.Merged ||
		r.HeadSHA != "abc" || r.SentAt.Before(before) || r.SentAt.After(time.Now()) {
		t.Errorf("read = %+v", r)
	}
}
