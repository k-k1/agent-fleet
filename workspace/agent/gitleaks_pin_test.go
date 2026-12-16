package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The Workspace image installs the gitleaks that CI's secret scans run, so a session scans
// with the same rules CI will apply. Two pins that drift mean a push that is clean locally
// turns red in CI, or the reverse. CI's pin lives in the install-gitleaks composite action,
// which ci.yml's secret-scan job (and secret-sweep.yml) use.
var (
	dockerGitleaksARG = regexp.MustCompile(`(?m)^ARG GITLEAKS_VERSION=(\S+)\s*$`)
	// The step that installs the scanner, up to the next list item (a named step or a bare
	// `- uses:`): the pin is searched only there, so a VERSION in a later step or job is never
	// read as the scanner's.
	ciGitleaksStep = regexp.MustCompile(`(?s)- name: install gitleaks[^\n]*\n(.*?)(?:\n\s*- |\n\S|\z)`)
	// A step line that uses the action, exactly (not a comment, not a longer path).
	gitleaksActionStep = regexp.MustCompile(`(?m)^\s*(?:- )?uses: \./\.github/actions/install-gitleaks\s*$`)
	ciGitleaksVersion  = regexp.MustCompile(`(?m)^\s+VERSION:\s*(\S+)\s*$`)
)

const (
	gitleaksActionUse  = "./.github/actions/install-gitleaks"
	gitleaksActionFile = ".github/actions/install-gitleaks/action.yml"
)

// workflowJob returns the body of job name in a workflow, up to the next job header (a
// two-space key, with or without a trailing comment) or the end; ok is false when it is absent.
func workflowJob(wf, name string) (body string, ok bool) {
	start := regexp.MustCompile(`(?m)^  ` + regexp.QuoteMeta(name) + `:[ \t]*(?:#[^\n]*)?\n`).FindStringIndex(wf)
	if start == nil {
		return "", false
	}
	rest := wf[start[1]:]
	if next := regexp.MustCompile(`(?m)^  [A-Za-z0-9_-]+:[ \t]*(?:#[^\n]*)?$`).FindStringIndex(rest); next != nil {
		rest = rest[:next[0]]
	}
	return rest, true
}

// usesGitleaksAction reports whether job name of wf has a step that uses the action.
func usesGitleaksAction(wf, name string) bool {
	body, ok := workflowJob(wf, name)
	return ok && gitleaksActionStep.MatchString(body)
}

func gitleaksPins(dockerfile, ci string) (docker, workflow string) {
	if m := dockerGitleaksARG.FindStringSubmatch(dockerfile); m != nil {
		docker = m[1]
	}
	if step := ciGitleaksStep.FindStringSubmatch(ci); step != nil {
		if m := ciGitleaksVersion.FindStringSubmatch(step[1]); m != nil {
			workflow = m[1]
		}
	}
	return docker, workflow
}

func TestGitleaksPinMatchesCI(t *testing.T) {
	df, err := os.ReadFile("../Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	// The action is only CI's pin while the scans install the scanner through it: a job that
	// went back to an inline step would leave this test comparing against a file CI ignores.
	ci, err := os.ReadFile("../../.github/workflows/ci.yml")
	if err != nil {
		t.Fatal(err)
	}
	if !usesGitleaksAction(string(ci), "secret-scan") {
		t.Fatalf(".github/workflows/ci.yml: the secret-scan job no longer installs gitleaks with `uses: %s`; point this test at where the pin is now", gitleaksActionUse)
	}
	sweep, err := os.ReadFile("../../.github/workflows/secret-sweep.yml")
	if err != nil {
		t.Fatal(err)
	}
	for _, job := range []string{"sweep-main", "sweep-branch"} {
		if !usesGitleaksAction(string(sweep), job) {
			t.Fatalf(".github/workflows/secret-sweep.yml: job %s does not install gitleaks with `uses: %s`", job, gitleaksActionUse)
		}
	}
	action, err := os.ReadFile("../../" + gitleaksActionFile)
	if err != nil {
		t.Fatal(err)
	}
	docker, workflow := gitleaksPins(string(df), string(action))
	if docker == "" {
		t.Fatal("workspace/Dockerfile has no `ARG GITLEAKS_VERSION=`")
	}
	if workflow == "" {
		t.Fatalf("%s: no VERSION in the `install gitleaks` step", gitleaksActionFile)
	}
	if docker != workflow {
		t.Errorf("GITLEAKS_VERSION in workspace/Dockerfile (%s) != VERSION in %s (%s); bump both together (docs/build/10 §10.4)", docker, gitleaksActionFile, workflow)
	}
}

// The check has to be able to fail: a mismatch, and a workflow whose pin moved out from under
// the pattern, must not read as "equal".
func TestGitleaksPinsParse(t *testing.T) {
	const wf = "      - name: install gitleaks (version+checksum pinned)\n        env:\n          VERSION: 8.30.1\n          SHA256: abc\n        run: |\n          x\n"
	d, w := gitleaksPins("FROM x\nARG GITLEAKS_VERSION=8.30.1\nRUN y\n", wf)
	if d != "8.30.1" || w != "8.30.1" {
		t.Fatalf("parsed docker=%q workflow=%q, want 8.30.1 for both", d, w)
	}
	d, w = gitleaksPins("ARG GITLEAKS_VERSION=8.31.0\n", wf)
	if d == w {
		t.Errorf("a different Dockerfile pin parsed equal: %q == %q", d, w)
	}
	// The composite action's shape: a top-level runs.steps list, indented by four.
	const action = "runs:\n  using: composite\n  steps:\n    - name: install gitleaks (version+checksum pinned)\n      shell: bash\n      env:\n        VERSION: 8.30.1\n        SHA256: abc\n      run: |\n        x\n"
	if _, w = gitleaksPins("", action); w != "8.30.1" {
		t.Errorf("composite action pin parsed as %q, want 8.30.1", w)
	}
	// Nor from a later unnamed `- uses:` step.
	const bare = "    - name: install gitleaks (x)\n      run: |\n        x\n    - uses: ./other\n      env:\n        VERSION: 8.30.1\n"
	if _, w = gitleaksPins("", bare); w != "" {
		t.Errorf("read a later unnamed step's VERSION as the scanner's: %q", w)
	}
	// The action guard matches a real step line only.
	for in, want := range map[string]bool{
		"      - uses: ./.github/actions/install-gitleaks\n":     true,
		"      # uses: ./.github/actions/install-gitleaks\n":     false,
		"      - uses: ./.github/actions/install-gitleaks-old\n": false,
	} {
		if got := gitleaksActionStep.MatchString(in); got != want {
			t.Errorf("action guard on %q = %v, want %v", in, got, want)
		}
	}
	// The job guard sees only its own job: the next header ends it, trailing comment or not.
	const jobs = "jobs:\n  secret-scan:\n    steps:\n      - run: x\n  other: # comment\n    steps:\n      - uses: ./.github/actions/install-gitleaks\n"
	if usesGitleaksAction(jobs, "secret-scan") {
		t.Error("credited secret-scan with the next job's use of the action")
	}
	if !usesGitleaksAction(jobs, "other") || usesGitleaksAction(jobs, "missing") {
		t.Error("job guard: wanted other=true, missing=false")
	}
	// A VERSION that moved out of the step must not be picked up from a later step.
	const moved = "      - name: install gitleaks (x)\n        run: |\n          x\n      - name: other\n        env:\n          VERSION: 8.30.1\n"
	if _, w = gitleaksPins("ARG GITLEAKS_VERSION=8.30.1\n", moved); w != "" {
		t.Errorf("read a later step's VERSION as the scanner's: %q", w)
	}
	if d, w = gitleaksPins("ARG OTHER=1\n", "- name: something else\n  env:\n    VERSION: 1\n"); d != "" || w != "" {
		t.Errorf("unrelated text parsed as a pin: docker=%q workflow=%q", d, w)
	}
}

// buildStage returns the Dockerfile's build stage of that name: from its FROM line up to the next
// FROM.
func buildStage(t *testing.T, name string) string {
	t.Helper()
	df, err := os.ReadFile("../Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	_, rest, ok := strings.Cut(string(df), " AS "+name+"\n")
	if !ok {
		t.Fatalf("workspace/Dockerfile has no `AS %s` stage", name)
	}
	stage, _, _ := strings.Cut(rest, "\nFROM ")
	return stage
}

// buildStageRun returns the stage's build `RUN` as the shell receives it: the instruction
// after `RUN`, with its backslash line continuations joined.
func buildStageRun(t *testing.T, name string) string {
	t.Helper()
	var cmd []string
	in := false
	for _, line := range strings.Split(buildStage(t, name), "\n") {
		if !in {
			rest, ok := strings.CutPrefix(line, "RUN ")
			if !ok {
				continue
			}
			line, in = rest, true
		}
		if body, cont := strings.CutSuffix(line, "\\"); cont {
			cmd = append(cmd, strings.TrimSpace(body))
			continue
		}
		cmd = append(cmd, strings.TrimSpace(line))
		break
	}
	if len(cmd) == 0 {
		t.Fatalf("no RUN instruction in the %s stage", name)
	}
	return strings.Join(cmd, " ")
}

// The commit pin is what keeps a moved tag out of the image (the stage builds from source, so
// there is no release checksum to compare), so the build step is run for real: the whole RUN
// from the Dockerfile, under `sh -c` as Docker runs it, with `git` and `go` replaced by stubs
// that record what they were asked to do. On the pinned commit it must reach `go build`; on any
// other commit it must exit non-zero before the first `go` call. A clone that fails four times (leaving
// files behind, as a failed checkout does) and then succeeds must still build, and one that never
// succeeds must stop after 5 attempts.
func TestGitleaksBuildStepPins(t *testing.T) {
	run := buildStageRun(t, "gitleaksbuild")
	const pinned = "83d9cd684c87d95d656c1458ef04895a7f1cbd8e"
	cases := []struct {
		name       string
		head       string
		cloneFails int
		wantOK     bool
		wantBuild  bool
		wantClones int
	}{
		{"pinned commit builds", pinned, 0, true, true, 1},
		{"moved tag fails before any go call", strings.Repeat("0", 40), 0, false, false, 1},
		{"clone retried after failures that leave files behind", pinned, 4, true, true, 5},
		{"clone that never succeeds stops after 5 attempts", pinned, 99, false, false, 5},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			bin := t.TempDir()
			work := t.TempDir() // the stage's empty WORKDIR: the stubs' bookkeeping stays out of it
			state := t.TempDir()
			log := filepath.Join(state, "calls.log")
			count := filepath.Join(state, "clone.count")
			write := func(name, body string) {
				if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			write("git", `echo "git $*" >> "$LOG"
case "$1" in
clone)
  n=$(cat "$COUNT" 2>/dev/null || echo 0); n=$((n + 1)); echo "$n" > "$COUNT"
  [ -z "$(ls -A)" ] || exit 128
  if [ "$n" -le "$CLONE_FAILS" ]; then mkdir .git; : > leftover; exit 128; fi ;;
rev-parse) echo "$HEAD_SHA" ;;
esac
`)
			write("go", `echo "go $*" >> "$LOG"
[ "$1 $2" != "env GOARCH" ] || echo amd64
`)
			write("sleep", "exit 0\n")
			cmd := exec.Command("sh", "-c", run)
			cmd.Dir = work
			cmd.Env = append(os.Environ(),
				"PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
				"LOG="+log, "COUNT="+count, "HEAD_SHA="+c.head, fmt.Sprintf("CLONE_FAILS=%d", c.cloneFails),
				"GITLEAKS_VERSION=1.2.3", "GITLEAKS_COMMIT="+pinned, "TARGETARCH=")
			out, err := cmd.CombinedOutput()
			if (err == nil) != c.wantOK {
				t.Fatalf("exit err = %v, want ok=%v\n%s", err, c.wantOK, out)
			}
			calls, _ := os.ReadFile(log)
			if got := strings.Contains(string(calls), "go build"); got != c.wantBuild {
				t.Errorf("reached go build = %v, want %v; calls:\n%s", got, c.wantBuild, calls)
			}
			if got, _ := os.ReadFile(count); strings.TrimSpace(string(got)) != fmt.Sprint(c.wantClones) {
				t.Errorf("clone attempts = %q, want %d", got, c.wantClones)
			}
			if !c.wantOK && strings.Contains(string(calls), "go ") {
				t.Errorf("a failing step still ran go; calls:\n%s", calls)
			}
		})
	}
}

// The stage's pin and stamp are what make the rebuilt binary the release it claims to be:
// a 40-hex commit, the version stamp the upstream Makefile uses, and the binary copied to the
// path the Toolchains row and the hooks look at.
func TestGitleaksBuildStageShape(t *testing.T) {
	df, err := os.ReadFile("../Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`(?m)^ARG GITLEAKS_COMMIT=[0-9a-f]{40}\s*$`).Match(df) {
		t.Error("workspace/Dockerfile has no `ARG GITLEAKS_COMMIT=<40 hex>` pin")
	}
	stage := buildStage(t, "gitleaksbuild")
	for _, want := range []string{
		`--branch "v${GITLEAKS_VERSION}"`,
		`-X=github.com/zricethezav/gitleaks/v8/version.Version=${GITLEAKS_VERSION}`,
		"GOTOOLCHAIN=local",
		"golang.org/x/crypto@",
		"-tags=gore2regex",
	} {
		if !strings.Contains(stage, want) {
			t.Errorf("gitleaksbuild stage lacks %q", want)
		}
	}
	if !strings.Contains(string(df), "COPY --from=gitleaksbuild /out/gitleaks /usr/local/bin/gitleaks") {
		t.Error("the runtime stage does not copy the gitleaksbuild binary to /usr/local/bin/gitleaks")
	}
}

// bkt and tea are built from source like gitleaks, so the commit pin is their only check on what
// was fetched: the whole RUN from the Dockerfile must reach `go build` on the pinned commit and
// make no `go` call on any other.
func TestForgeCLIBuildStepsPinTheCommit(t *testing.T) {
	df, err := os.ReadFile("../Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	pinned := strings.Repeat("a", 40)
	for stage, prefix := range map[string]string{"bktbuild": "BKT", "teabuild": "TEA"} {
		if !regexp.MustCompile(`(?m)^ARG ` + prefix + `_COMMIT=[0-9a-f]{40}\s*$`).Match(df) {
			t.Errorf("workspace/Dockerfile has no `ARG %s_COMMIT=<40 hex>` pin", prefix)
		}
		tool := strings.ToLower(prefix)
		if !strings.Contains(string(df), "COPY --from="+stage+" /src/LICENSE /usr/local/share/doc/"+tool+"/copyright") {
			t.Errorf("the runtime stage does not ship %s's LICENSE with the binary", tool)
		}
		run := buildStageRun(t, stage)
		for head, want := range map[string]bool{pinned: true, strings.Repeat("0", 40): false} {
			bin, log := t.TempDir(), filepath.Join(t.TempDir(), "calls.log")
			for name, body := range map[string]string{
				"git": `[ "$1" != rev-parse ] || echo "$HEAD_SHA"` + "\n",
				"go":  `echo "go $*" >> "$LOG"` + "\n",
			} {
				if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			cmd := exec.Command("sh", "-c", run)
			cmd.Dir = t.TempDir()
			cmd.Env = append(os.Environ(),
				"PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
				"LOG="+log, "HEAD_SHA="+head, "TARGETARCH=amd64",
				prefix+"_VERSION=1.2.3", prefix+"_COMMIT="+pinned)
			out, err := cmd.CombinedOutput()
			if (err == nil) != want {
				t.Fatalf("%s at %s: exit err = %v, want ok=%v\n%s", stage, head, err, want, out)
			}
			calls, _ := os.ReadFile(log)
			if strings.Contains(string(calls), "go build") != want || (!want && len(calls) != 0) {
				t.Errorf("%s at %s: go calls = %q, want a build: %v", stage, head, calls, want)
			}
		}
	}
}
