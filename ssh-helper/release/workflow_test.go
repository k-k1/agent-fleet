package main

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

const workflowPath = "../../.github/workflows/ssh-helper-release.yml"

// workflowSteps returns the workflow's steps as "job/step title" -> text, comments removed.
// The workflow is read as text: this module is standard library only, and the checks below
// need the shape of the file, not its meaning.
func workflowSteps(t *testing.T) (map[string]string, string) {
	t.Helper()
	raw, err := os.ReadFile(workflowPath)
	if err != nil {
		t.Fatal(err)
	}
	var kept []string
	for _, l := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), "#") {
			continue
		}
		kept = append(kept, l)
	}
	jobRe := regexp.MustCompile(`^  ([a-z][a-z-]*):\s*$`)
	steps := map[string]string{}
	inJobs, job, key := false, "", ""
	for _, l := range kept {
		switch {
		case l == "jobs:":
			inJobs = true
		case !inJobs:
		case jobRe.MatchString(l):
			job, key = jobRe.FindStringSubmatch(l)[1], ""
		case strings.HasPrefix(l, "      - "):
			key = job + "/" + strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(l), "- "))
			steps[key] += l + "\n"
		case key != "":
			steps[key] += l + "\n"
		}
	}
	return steps, strings.Join(kept, "\n")
}

// The release job needs the signing seed and a token for another repository. They must never
// meet: the step that signs never has the token, and the one that publishes never has the seed.
// The token appears once, in the publish step of the publish job, and the dry-run and build jobs
// get neither.
func TestWorkflowKeepsTheTwoSecretsApart(t *testing.T) {
	steps, all := workflowSteps(t)
	if n := strings.Count(all, "secrets.DIST_PUBLISH_TOKEN"); n != 1 {
		t.Fatalf("secrets.DIST_PUBLISH_TOKEN is referenced %d times, want exactly once", n)
	}
	if n := strings.Count(all, "secrets.SSH_HELPER_RELEASE_KEY"); n != 1 {
		t.Fatalf("secrets.SSH_HELPER_RELEASE_KEY is referenced %d times, want exactly once", n)
	}
	for key, text := range steps {
		hasToken := strings.Contains(text, "secrets.DIST_PUBLISH_TOKEN")
		hasSeed := strings.Contains(text, "secrets.SSH_HELPER_RELEASE_KEY")
		if hasToken && hasSeed {
			t.Errorf("%s sees the token and the signing seed", key)
		}
		if hasToken && (!strings.HasPrefix(key, "publish/") || !strings.Contains(text, "publish.sh")) {
			t.Errorf("%s references the token, which only the publish step of the publish job may", key)
		}
		if hasSeed && !strings.HasPrefix(key, "publish/") {
			t.Errorf("%s references the signing seed", key)
		}
	}
	// Neither may be put where every later step can read it.
	for _, bad := range []string{"GITHUB_ENV", "GITHUB_OUTPUT"} {
		for key, text := range steps {
			if strings.Contains(text, bad) && (strings.Contains(text, "DIST_PUBLISH_TOKEN") || strings.Contains(text, "RELEASE_KEY")) {
				t.Errorf("%s writes a secret to %s", key, bad)
			}
		}
	}
	// The job-level env is every step's: the secrets are step-level only.
	if regexp.MustCompile(`(?m)^    env:\n(      .*\n)*?      \w+: \$\{\{ secrets\.`).MatchString(all) {
		t.Error("a job-level env carries a secret")
	}
}

// Nothing in the workflow writes to this repository any more: the releases go to the
// distribution repository with its own token.
func TestWorkflowDoesNotWriteToThisRepository(t *testing.T) {
	_, all := workflowSteps(t)
	if strings.Contains(all, "contents: write") {
		t.Error("a job asks for contents: write on this repository")
	}
	if strings.Contains(all, "github.repository") || strings.Contains(all, "github.token") {
		t.Error("the workflow addresses this repository's own releases or token")
	}
}

// The three values name one repository, and the update URL baked into the helper is the
// channel's manifest in it.
func TestWorkflowURLsFollowTheDistRepo(t *testing.T) {
	_, all := workflowSteps(t)
	get := func(name string) string {
		m := regexp.MustCompile(`(?m)^  ` + name + `: (\S+)$`).FindStringSubmatch(all)
		if m == nil {
			t.Fatalf("the workflow has no top-level %s", name)
		}
		return m[1]
	}
	repo, releases, update := get("DIST_REPO"), get("RELEASES_URL"), get("UPDATE_URL")
	if !regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`).MatchString(repo) {
		t.Fatalf("DIST_REPO %q is not owner/name", repo)
	}
	if want := "https://github.com/" + repo + "/releases/download"; releases != want {
		t.Errorf("RELEASES_URL is %q, want %q", releases, want)
	}
	if want := releases + "/ssh-helper-channel/manifest.json"; update != want {
		t.Errorf("UPDATE_URL is %q, want %q", update, want)
	}
}
