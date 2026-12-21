package main

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

const workflowPath = "../../.github/workflows/ssh-helper-release.yml"

// A step of the workflow and the job it is in.
type wfStep struct {
	job, name, text string
}

// The workflow as the parts these tests care about: the top-level env block, every job's own
// lines before its steps (environment, permissions, env) and its steps, comments removed.
// It is read as text because this module is standard library only; the layout it relies on is
// the one the file has, and a test that cannot find its part fails instead of passing.
type wfDoc struct {
	all      string
	topEnv   string
	jobHead  map[string]string
	steps    []wfStep
	jobOrder []string
}

func readWorkflow(t *testing.T) *wfDoc {
	t.Helper()
	raw, err := os.ReadFile(workflowPath)
	if err != nil {
		t.Fatal(err)
	}
	d := &wfDoc{jobHead: map[string]string{}}
	var kept []string
	for _, l := range strings.Split(string(raw), "\n") {
		if !strings.HasPrefix(strings.TrimSpace(l), "#") {
			kept = append(kept, l)
		}
	}
	d.all = strings.Join(kept, "\n")
	jobRe := regexp.MustCompile(`^  ([a-z][a-z-]*):\s*$`)
	section, job, step := "", "", -1
	for _, l := range kept {
		switch {
		case l == "env:":
			section = "env"
		case l == "jobs:":
			section = "jobs"
		case regexp.MustCompile(`^[a-z]`).MatchString(l):
			section = "other"
		case section == "env":
			d.topEnv += l + "\n"
		case section == "jobs" && jobRe.MatchString(l):
			job, step = jobRe.FindStringSubmatch(l)[1], -1
			d.jobOrder = append(d.jobOrder, job)
		case section == "jobs" && strings.HasPrefix(l, "      - "):
			name := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(l), "- "))
			d.steps = append(d.steps, wfStep{job: job, name: name, text: l + "\n"})
			step = len(d.steps) - 1
		case section == "jobs" && step >= 0:
			d.steps[step].text += l + "\n"
		case section == "jobs" && job != "":
			d.jobHead[job] += l + "\n"
		}
	}
	if d.topEnv == "" || len(d.jobOrder) < 3 || len(d.steps) < 10 {
		t.Fatalf("the workflow's layout was not recognised (env %d bytes, %d jobs, %d steps)", len(d.topEnv), len(d.jobOrder), len(d.steps))
	}
	return d
}

// stepWith is the one step of the job whose text matches re, failing unless there is exactly one.
func (d *wfDoc) stepWith(t *testing.T, job, re string) wfStep {
	t.Helper()
	var found []wfStep
	for _, s := range d.steps {
		if s.job == job && regexp.MustCompile(re).MatchString(s.text) {
			found = append(found, s)
		}
	}
	if len(found) != 1 {
		t.Fatalf("%d steps of job %s match %q, want exactly one", len(found), job, re)
	}
	return found[0]
}

// The release job needs the signing seed and a token for another repository, and they must
// never meet. Each is mapped, by exactly one line, in the env of exactly one step of the
// publish job: the signing step for the seed, the publishing step for the token. Neither is
// in the workflow's or a job's env (every later step would have it), and no other step, job
// or file of the workflow mentions a secret except the two.
func TestWorkflowKeepsTheTwoSecretsApart(t *testing.T) {
	d := readWorkflow(t)

	sign := d.stepWith(t, "publish", `package\.sh sign`)
	pub := d.stepWith(t, "publish", `publish\.sh`)
	if sign.name == pub.name {
		t.Fatal("the signing and the publishing step are one step")
	}

	// The exact mapping, once, as a line of the step's own env.
	mapping := func(s wfStep, name, secret string) {
		t.Helper()
		line := regexp.MustCompile(`(?m)^          ` + name + `: \$\{\{ secrets\.` + secret + ` \}\}$`)
		if n := len(line.FindAllString(s.text, -1)); n != 1 {
			t.Errorf("step %q maps %s to secrets.%s %d times in its own env, want once:\n%s", s.name, name, secret, n, s.text)
		}
		if !regexp.MustCompile(`(?m)^        env:\n(          .*\n)*?          ` + name + `:`).MatchString(s.text) {
			t.Errorf("step %q: %s is not under the step's own env", s.name, name)
		}
	}
	mapping(sign, "SSH_HELPER_RELEASE_KEY", "SSH_HELPER_RELEASE_KEY")
	mapping(pub, "GH_TOKEN", "SSH_HELPER_DIST_TOKEN")

	// The product's repository secret is not read at all: a missing environment secret has to
	// fail the job, not fall back to a token that the whole repository can read.
	if strings.Contains(d.all, "DIST_PUBLISH_TOKEN") {
		t.Error("the workflow names DIST_PUBLISH_TOKEN, the product's repository secret")
	}
	// Every other use of `secrets.` in the file is one of those two lines.
	for _, m := range regexp.MustCompile(`secrets\.[A-Za-z_]+`).FindAllString(d.all, -1) {
		if m != "secrets.SSH_HELPER_RELEASE_KEY" && m != "secrets.SSH_HELPER_DIST_TOKEN" {
			t.Errorf("the workflow references %s", m)
		}
	}
	for _, name := range []string{"secrets.SSH_HELPER_RELEASE_KEY", "secrets.SSH_HELPER_DIST_TOKEN"} {
		if n := strings.Count(d.all, name); n != 1 {
			t.Errorf("%s is referenced %d times, want once", name, n)
		}
	}
	for _, s := range d.steps {
		if strings.Contains(s.text, "secrets.SSH_HELPER_RELEASE_KEY") && strings.Contains(s.text, "secrets.SSH_HELPER_DIST_TOKEN") {
			t.Errorf("%q sees both secrets", s.name)
		}
		// Neither goes anywhere later steps read.
		if strings.Contains(s.text, "GITHUB_ENV") || strings.Contains(s.text, "GITHUB_OUTPUT") {
			for _, w := range []string{"SSH_HELPER_DIST_TOKEN", "SSH_HELPER_RELEASE_KEY", "GH_TOKEN"} {
				if strings.Contains(s.text, w) {
					t.Errorf("%q writes near %s to GITHUB_ENV or GITHUB_OUTPUT", s.name, w)
				}
			}
		}
	}

	// Not in the workflow's env or any job's env, which every step would see: no secrets at
	// all, and none of the names the two steps use.
	check := func(where, env string) {
		t.Helper()
		for _, w := range []string{"secrets.", "SSH_HELPER_RELEASE_KEY", "GH_TOKEN", "SSH_HELPER_DIST_TOKEN"} {
			if strings.Contains(env, w) {
				t.Errorf("%s env mentions %s:\n%s", where, w, env)
			}
		}
	}
	check("the workflow's", d.topEnv)
	for _, job := range d.jobOrder {
		head := d.jobHead[job]
		if i := strings.Index(head, "\n    env:\n"); i >= 0 {
			block := head[i+len("\n    env:\n"):]
			if j := regexp.MustCompile(`(?m)^    \S`).FindStringIndex(block); j != nil {
				block = block[:j[0]]
			}
			check("job "+job+"'s", block)
		}
	}
	// Only the publish job is in the protected environment; the build and the dry run get no
	// access to it, so no reviewer is asked and no environment secret reaches them.
	for _, job := range d.jobOrder {
		has := strings.Contains(d.jobHead[job], "\n    environment: ssh-helper-release\n")
		if has != (job == "publish") {
			t.Errorf("job %s: environment ssh-helper-release is %v", job, has)
		}
	}
}

// Nothing in the workflow writes to this repository any more: the releases go to the
// distribution repository with its own token.
func TestWorkflowDoesNotWriteToThisRepository(t *testing.T) {
	d := readWorkflow(t)
	if strings.Contains(d.all, "contents: write") {
		t.Error("a job asks for contents: write on this repository")
	}
	if strings.Contains(d.all, "github.repository") || strings.Contains(d.all, "github.token") {
		t.Error("the workflow addresses this repository's own releases or token")
	}
	if !strings.Contains(d.jobHead["publish"], "    permissions:\n      contents: read\n") {
		t.Errorf("the publish job does not state contents: read:\n%s", d.jobHead["publish"])
	}
}

// The three values name one repository, and the update URL baked into the helper is the
// channel's manifest in it.
func TestWorkflowURLsFollowTheDistRepo(t *testing.T) {
	d := readWorkflow(t)
	get := func(name string) string {
		m := regexp.MustCompile(`(?m)^  ` + name + `: (\S+)$`).FindStringSubmatch(d.topEnv)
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

// build.sh writes the licence notices of the helper's Go modules next to the binaries (#6679) and
// cannot do it without go-licenses, so both jobs that run it install the version the images pin
// (workspace/Dockerfile) in an earlier step. A job that lost the step would fail at the build; one
// that installed an unpinned version would collect with a tool nobody reviewed.
func TestWorkflowInstallsThePinnedGoLicensesBeforeBuilding(t *testing.T) {
	d := readWorkflow(t)
	for _, job := range []string{"dry-run", "build"} {
		install, build := -1, -1
		for i, s := range d.steps {
			if s.job != job {
				continue
			}
			if strings.Contains(s.text, "github.com/google/go-licenses/v2@v$v") && install < 0 {
				install = i
				if !strings.Contains(s.text, "ARG GO_LICENSES_VERSION=") || !strings.Contains(s.text, "workspace/Dockerfile") {
					t.Errorf("job %s: the go-licenses version is not read from workspace/Dockerfile:\n%s", job, s.text)
				}
				if !strings.Contains(s.text, `>> "$GITHUB_PATH"`) {
					t.Errorf("job %s: go-licenses is not put on the PATH of later steps", job)
				}
			}
			if strings.Contains(s.text, "release/build.sh") && build < 0 {
				build = i
			}
		}
		if install < 0 || build < 0 {
			t.Fatalf("job %s: install step at %d, build step at %d", job, install, build)
		}
		if install > build {
			t.Errorf("job %s installs go-licenses after the step that runs build.sh", job)
		}
	}
	// The pin the workflow reads exists.
	b, err := os.ReadFile("../../workspace/Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`(?m)^ARG GO_LICENSES_VERSION=\d+\.\d+\.\d+$`).Match(b) {
		t.Error("workspace/Dockerfile has no ARG GO_LICENSES_VERSION=<x.y.z>")
	}
}
