package searchquery

import (
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/testguard"
)

func TestMain(m *testing.M) { os.Exit(testguard.Run(m, nil)) }

func TestParse(t *testing.T) {
	mixed := Parse("　日本語  RELEASE\t-draft　-legacy ")
	want := []Term{{Text: "日本語"}, {Text: "RELEASE"}, {Text: "draft", Excluded: true}, {Text: "legacy", Excluded: true}}
	if !reflect.DeepEqual(mixed, want) || !reflect.DeepEqual(Parse("日本語 RELEASE -draft -legacy"), want) {
		t.Fatalf("mixed query parsed as %+v", mixed)
	}
	if terms := Parse(" -　 "); len(terms) != 0 {
		t.Fatalf("bare minus parsed as %+v", terms)
	}
	if terms := Parse(`\-draft　PROJ-123`); !reflect.DeepEqual(terms, []Term{{Text: "-draft", Literal: true}, {Text: "PROJ-123"}}) {
		t.Fatalf("literal query parsed as %+v", terms)
	}
	for i := range mixed {
		mixed[i].Text = strings.ToLower(mixed[i].Text)
	}
	if !Matches(mixed, "release for 日本語") || Matches(mixed, "release for 日本語 legacy") || Matches(mixed, "日本語") {
		t.Fatal("expected every positive term and no excluded term")
	}
}
