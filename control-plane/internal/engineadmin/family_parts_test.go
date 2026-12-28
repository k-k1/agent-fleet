package engineadmin_test

// The table of a split family's parts (ADR 0072 decision 2). Taking one in is pinned in package main.

import (
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/engineadmin"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginecatalog"
)

// 🔴 The table is the thing a wrong entry ruins minutes later, so it is checked against the
// vocabulary it is written in: every part names a flag its family's template actually reads
// (enginecatalog.ComfyRequiredFlags), and names a Hugging Face repository rather than a bare file.
func TestFamilyPartsNameFilesTheirFamilyReads(t *testing.T) {
	for family, parts := range engineadmin.FamilyParts {
		want := map[string]bool{}
		for _, flag := range enginecatalog.ComfyRequiredFlags[family] {
			want[flag] = true
		}
		if len(want) == 0 {
			t.Errorf("%s declares parts but the provider requires no files for it", family)
			continue
		}
		for _, p := range parts {
			if !want[p.Flag] {
				t.Errorf("%s declares a %s part, which its template does not read (%v)",
					family, p.Flag, enginecatalog.ComfyRequiredFlags[family])
			}
			if !strings.Contains(p.Repo, "/") || p.File == "" || !strings.HasPrefix(p.S3Key, "image/") {
				t.Errorf("%s's %s part is not a repository, file and image key: %+v", family, p.Flag, p)
			}
		}
		// The diffusion model is the row's own file and is never a "part" — offering it would
		// mean downloading the thing that created the row a second time.
		for _, p := range parts {
			if p.Flag == "--diffusion-model" || p.Flag == "" {
				t.Errorf("%s offers its own checkpoint as a part", family)
			}
		}
	}
}

// 🔴 Two families, ONE file. Anima and Krea 2 both read the Qwen-Image VAE and it is the same
// bytes — but the reuse check compares the artifact identity, which carries the repository, so
// declaring them from different repositories would download it twice into two keys. This is the
// test that keeps the table honest about that.
func TestFamilyPartsShareOneSourceForOneKey(t *testing.T) {
	byKey := map[string]engineadmin.FamilyPart{}
	for family, parts := range engineadmin.FamilyParts {
		for _, p := range parts {
			if seen, ok := byKey[p.S3Key]; ok && (seen.Repo != p.Repo || seen.File != p.File) {
				t.Errorf("%s declares %s from %s/%s while another family declares it from %s/%s:"+
					" the identities differ, so it would be downloaded twice",
					family, p.S3Key, p.Repo, p.File, seen.Repo, seen.File)
			}
			byKey[p.S3Key] = p
		}
	}
}
