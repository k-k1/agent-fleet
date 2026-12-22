package memoref

import (
	"strings"
	"testing"
)

func known(p string) bool { return p == "github" || p == "jira" || p == "bitbucket" }

func TestNormalize(t *testing.T) {
	const u = "https://github.com/acme/app/issues/12"
	for _, c := range []struct {
		name string
		in   Ref
		want Ref
		ok   bool
	}{
		{"none", Ref{}, Ref{}, true},
		{"github", Ref{"github", "acme/app#12", u}, Ref{"github", "acme/app#12", u}, true},
		{"github case", Ref{"github", "Acme/App#12", u}, Ref{"github", "acme/app#12", u}, true},
		{"folded", Ref{" JIRA ", " proj-12 ", "http://j.example/b"}, Ref{"jira", "PROJ-12", "http://j.example/b"}, true},
		{"bitbucket", Ref{"bitbucket", "a/b#3", u}, Ref{"bitbucket", "a/b#3", u}, true},
		{"unknown provider", Ref{"gitlab", "a/b#3", u}, Ref{}, false},
		{"missing url", Ref{"github", "a/b#3", ""}, Ref{}, false},
		{"missing key", Ref{"github", "", u}, Ref{}, false},
		{"missing provider", Ref{"", "a/b#3", u}, Ref{}, false},
		{"bare number", Ref{"github", "#3", u}, Ref{}, false},
		{"zero", Ref{"github", "a/b#0", u}, Ref{}, false},
		{"jira shape for github", Ref{"github", "PROJ-1", u}, Ref{}, false},
		{"github shape for jira", Ref{"jira", "a/b#1", u}, Ref{}, false},
		{"key too long", Ref{"github", strings.Repeat("a", KeyMax) + "/b#1", u}, Ref{}, false},
		{"javascript url", Ref{"github", "a/b#3", "javascript:alert(1)"}, Ref{}, false},
		{"no host", Ref{"github", "a/b#3", "https:///x"}, Ref{}, false},
		{"space in url", Ref{"github", "a/b#3", "https://x.example/a b"}, Ref{}, false},
		{"url too long", Ref{"github", "a/b#3", "https://x.example/" + strings.Repeat("a", URLMax)}, Ref{}, false},
	} {
		got, err := Normalize(c.in, known)
		if (err == nil) != c.ok || got != c.want {
			t.Errorf("%s: %+v, %v", c.name, got, err)
		}
	}
	if Ident("github", "Acme/App#1") != Ident("github", "acme/app#1") || Ident("github", "a/b#1") == Ident("bitbucket", "a/b#1") || Ident("github", "") != "" {
		t.Error("Ident")
	}
}

func TestForgeReference(t *testing.T) {
	r, err := Normalize(Ref{"GitLab", "GIT.example:0443/Group/Sub/Repo!12",
		"https://git.example/a/%62/Group/Sub/Repo/-/merge_requests/12?view=all#note"}, IsForge)
	if err != nil || r != (Ref{"gitlab", "git.example/Group/Sub/Repo!12", "https://git.example/a/%62/Group/Sub/Repo/-/merge_requests/12"}) {
		t.Fatalf("normalize: %+v, %v", r, err)
	}
	if scope := Scope(r.Provider, r.Key, r.URL); scope != "https://git.example/a/b" {
		t.Fatalf("scope = %q", scope)
	}
	for _, tc := range []struct {
		provider, key, page string
		ok                  bool
	}{
		{"gitea", "[2001:db8::1]:8443/team/app#3", "https://[2001:0db8::1]:8443/scm/team/app/pulls/3", true},
		{"gitea", "git.example/team/app#3", "https://git.example/team/app/issues/3", true},
		{"gitea", "git.example/team/app!3", "https://git.example/team/app/pulls/3", false},
		{"gitea", "git.example/team/app#3", "https://git.example/team/app/pulls/4", false},
		{"gitea", "git.example/team/app#3", "https://git.example/team/other/pulls/3", false},
		{"gitea", "git.example/team/app#3", "https://other.example/team/app/pulls/3", false},
		{"gitea", "git.example/team/app#3", "https://user@git.example/team/app/pulls/3", false},
		{"gitea", "git.example/team/app#3", "http://git.example/team/app/pulls/3", false},
		{"gitea", "git.example/team/app#3", "https://git.example/a%2fb/team/app/pulls/3", false},
		{"gitea", "git.example/team/app#3", "https://git.example/a/../team/app/pulls/3", false},
		{"gitea", "git.example/team/app#3", "https://git.example/" + strings.Repeat("a", maxForgePage) + "/team/app/pulls/3", false},
		{"gitea", "git.example/team/app#3", "https://git.example/" + strings.Repeat("あ", 120) + "/team/app/pulls/3", false},
		{"gitlab", "git.example/team/app!3", "https://git.example/team/app/-/issues/3", false},
	} {
		if _, err := Normalize(Ref{tc.provider, tc.key, tc.page}, IsForge); (err == nil) != tc.ok {
			t.Errorf("normalize %s %s: %v, want accepted = %v", tc.key, tc.page, err, tc.ok)
		}
	}
}

func TestForgePage(t *testing.T) {
	for _, tc := range []struct{ provider, key, page, want string }{
		{"gitlab", "git.example/g/sub/p!7", "https://git.example/base/g/sub/p/-/merge_requests/7", "https://git.example/base/g/sub/p/-/merge_requests/7"},
		{"gitea", "git.example:3000/o/r#7", "https://git.example:3000/o/r/pulls/7", "https://git.example:3000/o/r/pulls/7"},
		{"gitea", "[2001:db8::1]:8443/o/r#7", "https://[2001:db8::1]:8443/o/r/pulls/7", "https://[2001:db8::1]:8443/o/r/pulls/7"},
		{"gitea", "git.example/o/r#7", "https://git.example/o/r/pulls/7?tab=1#note", "https://git.example/o/r/pulls/7"},
		{"gitlab", "git.example/" + strings.Repeat("g", KeyMax) + "/p!7", "https://git.example/" + strings.Repeat("g", KeyMax) + "/p/-/merge_requests/7",
			"https://git.example/" + strings.Repeat("g", KeyMax) + "/p/-/merge_requests/7"}, // a stored reference's key limit is not a PR's
		{"gitea", "git.example/o/r#7", "https://git.example/o/r/pulls/8", ""},
		{"gitea", "git.example/o/r#7", "https://other.example/o/r/pulls/7", ""},
		{"gitea", "git.example/o/r#7", "javascript:alert(1)", ""},
		{"gitea", "git.example/o/r#7", "", ""},
	} {
		if got := ForgePage(tc.provider, tc.key, tc.page); got != tc.want {
			t.Errorf("ForgePage(%s, %s, %s) = %q, want %q", tc.provider, tc.key, tc.page, got, tc.want)
		}
	}
}
