package main

import (
	"context"
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ssm"

	"github.com/k-k1/agent-fleet/control-plane/internal/enginecatalog"
)

// The comfy family vocabulary lives twice — here and in the Agent, which is the side that
// actually dispatches on it — because Go cannot share a constant across two modules. This is
// the check that keeps the copies honest: add a sixth family to the Agent and forget the CP,
// and the Console never offers it while ComfyUI happily supports it; drop one from the Agent
// and the CP keeps accepting rows that can no longer generate.
//
// Reading the Agent's SOURCE rather than importing it is the same trade
// TestSharedContractMachineryIsIdentical makes. ⚠️ A parse that finds NOTHING is Fatal, not an
// empty set that compares equal to an empty set: a rename of the constant type would otherwise
// turn this test green at the exact moment it stopped measuring anything.
func TestComfyFamiliesMatchTheAgent(t *testing.T) {
	const src = "../workspace/agent/internal/imagegen/comfy_workflows.go"
	b, err := os.ReadFile(src)
	if err != nil {
		t.Fatalf("reading %s: %v — this test is the only thing pinning the two copies together", src, err)
	}
	// The dot is load-bearing: `qwen-image-2.1` is a family spelling, and a class without it does
	// not fail — it matches `qwen-image-2` and reports a drift that does not exist, which is the
	// worst kind of red. The sibling regexp below (famRe, over errComfyMissingFile) already
	// allowed it.
	re := regexp.MustCompile(`comfyFamily\s*=\s*"([a-z0-9.-]+)"`)
	found := re.FindAllStringSubmatch(string(b), -1)
	if len(found) == 0 {
		t.Fatalf("no `comfyFamily = \"...\"` constants in %s — the declaration was renamed and this"+
			" check silently stopped measuring the vocabulary", src)
	}
	theirs := make([]string, 0, len(found))
	for _, m := range found {
		theirs = append(theirs, m[1])
	}
	assertSameVocabulary(t, "checkpoint families", engineComfyFamilies, theirs)

	// The FILE vocabulary rides the same wire to the same panel and drifts the same way. Parsed
	// from the Agent's own list rather than from resolveComfyFiles' switch: the switch maps each
	// flag onto a different struct field, so it cannot BE the list, and comfy_workflows_test.go
	// is what pins the list to the switch.
	flagRe := regexp.MustCompile(`(?s)comfyFileFlags\s*=\s*\[\]string\{(.*?)\}`)
	fm := flagRe.FindStringSubmatch(string(b))
	if fm == nil {
		t.Fatalf("no `comfyFileFlags = []string{...}` in %s — renamed, and this check stopped measuring it", src)
	}
	lit := regexp.MustCompile(`"([^"]*)"`).FindAllStringSubmatch(fm[1], -1)
	if len(lit) == 0 {
		t.Fatalf("comfyFileFlags in %s parsed as empty", src)
	}
	theirFlags := make([]string, 0, len(lit))
	for _, m := range lit {
		theirFlags = append(theirFlags, m[1])
	}
	assertSameVocabulary(t, "file flags", enginecatalog.ComfyFileFlags, theirFlags)
}

// Which files each family NEEDS, which the CP now refuses to enable a row without (ADR 0072 P2
// 欠落 10) — and which lives in the Agent as one guard per template, not as a list.
//
// So this test builds the list out of those guards: every `f.X == ""` inside a comfyGraph*
// function is a file that family's template reads, and resolveComfyFiles' own switch is what
// says which flag fills `f.X`. Reading the guards rather than a list the Agent could keep in
// step by hand is the point — the guards ARE what refuses at generation, and a copy that
// tracked anything else would drift towards agreeing with itself.
//
// ⚠️ Every parse step is Fatal on an empty result. A rename here must fail loudly rather than
// turn this into an empty set comparing equal to an empty set.
func TestComfyRequiredFilesMatchTheAgent(t *testing.T) {
	const src = "../workspace/agent/internal/imagegen/comfy_workflows.go"
	b, err := os.ReadFile(src)
	if err != nil {
		t.Fatalf("reading %s: %v — this test is the only thing pinning the two copies together", src, err)
	}
	text := string(b)

	// `case "--clip_l":` → `f.ClipL = name`, i.e. which field a flag fills.
	flagOf := map[string]string{}
	for _, m := range regexp.MustCompile(`case\s+"([^"]*)":\s*\n\s*f\.(\w+)\s*=\s*name`).FindAllStringSubmatch(text, -1) {
		flagOf[m[2]] = m[1]
	}
	if len(flagOf) == 0 {
		t.Fatalf("resolveComfyFiles' switch in %s parsed as empty — the flag-to-field map is gone", src)
	}

	// One template at a time: the family it names in its refusals, and the fields it refuses on.
	bodies := regexp.MustCompile(`(?s)func comfyGraph\w+\(f comfyFiles[^)]*\)[^{]*\{(.*?)\n\}`).FindAllStringSubmatch(text, -1)
	if len(bodies) == 0 {
		t.Fatalf("no comfyGraph* templates found in %s", src)
	}
	famRe := regexp.MustCompile(`errComfyMissingFile\("([a-z0-9.-]+)"`)
	needRe := regexp.MustCompile(`f\.(\w+)\s*==\s*""`)
	theirs := map[string][]string{}
	for _, body := range bodies {
		fam := famRe.FindStringSubmatch(body[1])
		if fam == nil {
			continue // a template with no required file at all would be legitimate
		}
		for _, n := range needRe.FindAllStringSubmatch(body[1], -1) {
			flag, ok := flagOf[n[1]]
			if !ok {
				t.Fatalf("%s requires f.%s, which resolveComfyFiles fills from no flag at all", fam[1], n[1])
			}
			theirs[fam[1]] = append(theirs[fam[1]], flag)
		}
	}
	if len(theirs) != len(engineComfyFamilies) {
		t.Fatalf("read requirements for %d families out of %d (%v) — the templates were restructured"+
			" and this check stopped measuring them", len(theirs), len(engineComfyFamilies), theirs)
	}
	for fam, want := range theirs {
		mine, ok := engineComfyRequiredFlags[fam]
		if !ok {
			t.Errorf("the CP declares no required files for %q, so it would enable a row that"+
				" cannot generate", fam)
			continue
		}
		assertSameVocabulary(t, "required files for "+fam, mine, want)
	}
	for fam := range engineComfyRequiredFlags {
		if _, ok := theirs[fam]; !ok {
			t.Errorf("the CP requires files for %q, which is not a family the Agent dispatches on", fam)
		}
	}
}

func assertSameVocabulary(t *testing.T, what string, mine, theirs []string) {
	t.Helper()
	a := append([]string(nil), mine...)
	b := append([]string(nil), theirs...)
	sort.Strings(a)
	sort.Strings(b)
	if strings.Join(a, ",") != strings.Join(b, ",") {
		t.Fatalf("the %s have drifted apart:\n  control-plane: %q\n  agent:         %q\n"+
			" - the CP serves this list to the Console and validates rows against it; the Agent is"+
			" what actually reads it. Make the same change in both", what, a, b)
	}
}

type countingSSMWriter struct{ names []string }

func (w *countingSSMWriter) PutParameter(_ context.Context, in *ssm.PutParameterInput, _ ...func(*ssm.Options)) (*ssm.PutParameterOutput, error) {
	w.names = append(w.names, aws.ToString(in.Name))
	return &ssm.PutParameterOutput{}, nil
}

func TestEngineActiveSetIsPublishedOnlyWhereABoxReadsIt(t *testing.T) {
	w := &countingSSMWriter{}
	e := &engineRuntimeState{Def: engineDef{Key: "llm"}, SSM: w}
	if err := e.PublishActiveSet(t.Context()); err != nil || len(w.names) != 0 {
		t.Errorf("with no parameter: %v, wrote %q", err, w.names)
	}
	e.ActiveParam = "/x/llm/active"
	if err := e.PublishActiveSet(t.Context()); err != nil || len(w.names) != 1 || w.names[0] != "/x/llm/active" {
		t.Errorf("with a parameter: %v, wrote %q", err, w.names)
	}
}

func TestEngineComfyRoleDirKeepsAdaptersApart(t *testing.T) {
	if got := engineComfyRoleDir("", true); got != "loras/" {
		t.Errorf("an adapter's directory = %q", got)
	}
	if got := engineComfyRoleDir("", false); got != "checkpoints/" {
		t.Errorf("a checkpoint's directory = %q", got)
	}
}
