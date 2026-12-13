package memoryx

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/claude"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/spacex"
)

func TestClaudeImportFromSpaces(t *testing.T) {
	home, _, _ := memoryTestEnv(t)
	e := claudeImportEnv{t: t}
	first := filepath.Join(home, "spaces", "first")
	second := filepath.Join(home, "spaces", "second")
	for _, path := range []string{first, second} {
		memoryWrite(t, filepath.Join(path, spacex.MarkerFile), "{}")
	}
	firstSlug, secondSlug := claude.ProjectKey(first), claude.ProjectKey(second)
	e.raw(firstSlug, "topic.md", "---\ndescription: first\n---\nfirst body\n")
	e.raw(secondSlug, "other.md", "---\ndescription: second\n---\nsecond body\n")
	e.raw(secondSlug, "topic.md", "---\ndescription: different\n---\ndifferent body\n")
	now := time.Now()
	for _, tc := range []struct{ slug, name, body string }{
		{firstSlug, "topic", "first body"},
		{secondSlug, "other", "second body"},
	} {
		s := claudeImportListed(tc.slug)
		if s == nil || s.Project == nil || s.Project.ID != agentMemSpacesProjectID || s.Project.Root != "" {
			t.Fatalf("source %q = %+v", tc.slug, s)
		}
		pv, err := agentMemImportPreviewFor(tc.slug)
		if err != nil || pv.Project == nil || pv.Project.ID != agentMemSpacesProjectID || pv.byName[tc.name] == nil {
			t.Fatalf("preview %q = %+v, %v", tc.slug, pv, err)
		}
		req := agentMemImportReq{Slug: tc.slug, Project: pv.Project.ID,
			Items: []agentMemImportReqItem{{Name: tc.name, SourceHash: pv.byName[tc.name].SourceHash}}}
		if out, err := agentMemImportApply(req, now); err != nil || claudeImportResult(out, tc.name).Result != "imported" {
			t.Fatalf("apply %q = %+v, %v", tc.slug, out, err)
		}
		caller := agentMemCaller{Project: agentMemSharedSpacesProject()}
		if got, err := agentMemRead(caller, agentMemScopeProject, tc.name); err != nil || got.Body != tc.body {
			t.Fatalf("read %q = %+v, %v", tc.name, got, err)
		}
	}
	pv, err := agentMemImportPreviewFor(secondSlug)
	if err != nil || pv.byName["topic"] == nil || pv.byName["topic"].Reason != "other_source" {
		t.Fatalf("same name in another space = %+v, %v", pv, err)
	}
}

func TestMuseImportFromSpaces(t *testing.T) {
	e := newMuseImportEnv(t)
	space := filepath.Join(e.home, "spaces", e.dir)
	memoryWrite(t, filepath.Join(space, spacex.MarkerFile), "{}")
	e.raw(space, "topic.md", "space body")
	e.raw(e.clone, "topic.md", "repository body")
	dir := pdir(space)
	memoryWrite(t, e.store("projects", dir, "personal.md"), "personal project body")
	for _, tc := range []struct{ scope, dir, name, project, body, source string }{
		{museScopeProject, museSpaceDirPrefix + e.dir, "topic", agentMemSpacesProjectID, "space body", "muse:project/spaces/" + e.dir + "/.agents/memory/topic.md"},
		{museScopePersonalProject, dir, "personal", agentMemSpacesProjectID, "personal project body", "muse:personal_project/" + dir + "/personal.md"},
		{museScopeProject, e.dir, "topic", e.pid, "repository body", "muse:project/.agents/memory/topic.md"},
	} {
		var listed *agentMemMuseSource
		for _, s := range agentMemMuseList().Sources {
			if s.Scope == tc.scope && s.Dir == tc.dir {
				listed = &s
			}
		}
		if listed == nil || listed.Count != 1 || listed.Project == nil || listed.Project.ID != tc.project {
			t.Fatalf("source %q = %+v", tc.dir, listed)
		}
		pv := e.previewOf(tc.scope, tc.dir, "")
		if pv.Project == nil || pv.Project.ID != tc.project {
			t.Fatalf("project for %q = %+v", tc.dir, pv.Project)
		}
		it := e.item(pv, tc.name)
		if it.Status != claudeImportNew || it.Shared {
			t.Fatalf("preview %q = %+v", tc.dir, it)
		}
		req := agentMemMuseReq{Scope: tc.scope, Dir: tc.dir, Project: pv.Project.ID,
			Items: []agentMemImportReqItem{{Name: it.Name, SourceHash: it.SourceHash}}}
		if out, err := agentMemMuseApply(req, time.Now()); err != nil || claudeImportResult(out, it.Name).Result != "imported" {
			t.Fatalf("apply %q = %+v, %v", tc.dir, out, err)
		}
		caller := agentMemCaller{Project: pv.Project}
		if got, err := agentMemRead(caller, agentMemScopeProject, tc.name); err != nil || got.Body != tc.body || got.Source != tc.source {
			t.Fatalf("read %q = %+v, %v", tc.dir, got, err)
		}
	}
	other := filepath.Join(e.home, "spaces", "other")
	memoryWrite(t, filepath.Join(other, spacex.MarkerFile), "{}")
	e.raw(other, "topic.md", "another space's body")
	if it := e.item(e.previewOf(museScopeProject, "spaces/other", ""), "topic"); it.Status != museImportDiverged || it.Reason != "other_source" {
		t.Fatalf("same name in another space = %+v", it)
	}
}

func TestNativeImportSpaceDiscovery(t *testing.T) {
	home, _, _ := memoryTestEnv(t)
	ce := claudeImportEnv{t: t}
	me := museImportEnv{t: t, home: home}
	real := filepath.Join(home, "relocated")
	memoryMkdirAll(t, real)
	link := func(target, path string) {
		t.Helper()
		if err := os.Symlink(target, path); err != nil {
			t.Fatal(err)
		}
	}
	link(real, spacex.Root())
	valid := filepath.Join(real, "valid")
	marker := filepath.Join(valid, spacex.MarkerFile)
	memoryWrite(t, marker, "{}")
	link(valid, filepath.Join(real, "linked-folder"))
	linkedMarker := filepath.Join(real, "linked-marker", spacex.MarkerFile)
	memoryMkdirAll(t, filepath.Dir(linkedMarker))
	link(marker, linkedMarker)
	fifo := filepath.Join(real, "fifo", spacex.MarkerFile)
	memoryMkdirAll(t, filepath.Dir(fifo))
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}

	for _, folder := range []string{"valid", "valid-unmarked", "linked-folder", "linked-marker", "fifo", "Invalid"} {
		logical := filepath.Join(spacex.Root(), folder)
		me.raw(logical, "project.md", "project memory")
		for _, path := range []string{logical, filepath.Join(real, folder)} {
			slug := claude.ProjectKey(path)
			ce.raw(slug, "note.md", "---\ndescription: note\n---\ntext\n")
			dir := pdir(path)
			memoryWrite(t, me.store("projects", dir, "note.md"), "text")
			cs := claudeImportListed(slug)
			mp := me.previewOf(museScopePersonalProject, dir, "")
			want := folder == "valid"
			if cs == nil || (cs.Project != nil) != want || (mp.Project != nil) != want {
				t.Fatalf("mapping %q = Claude %+v, Muse %+v", path, cs, mp.Project)
			}
		}
		pv, err := agentMemMusePreviewFor(museScopeProject, museSpaceDirPrefix+folder, "")
		if folder == "valid" {
			if err != nil || pv.Project == nil || pv.Project.ID != agentMemSpacesProjectID {
				t.Fatalf("direct preview = %+v, %v", pv, err)
			}
		} else if agentMemCode(err) != errCodeMemoryNotFound {
			t.Fatalf("direct preview for %q = %+v, %v", folder, pv, err)
		}
	}
	for _, s := range agentMemMuseList().Sources {
		if strings.HasPrefix(s.Dir, museSpaceDirPrefix) && s.Dir != "spaces/valid" {
			t.Errorf("unsafe direct source = %+v", s)
		}
	}

	slug := claude.ProjectKey(valid)
	cp, err := agentMemImportPreviewFor(slug)
	if err != nil {
		t.Fatal(err)
	}
	mp := me.previewOf(museScopeProject, "spaces/valid", "")
	pp := me.previewOf(museScopePersonalProject, pdir(valid), "")
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	if out, err := agentMemImportApply(agentMemImportReq{Slug: slug, Project: agentMemSpacesProjectID,
		Items: []agentMemImportReqItem{{Name: "note", SourceHash: cp.byName["note"].SourceHash}}}, time.Now()); agentMemCode(err) != errCodeMemoryConflict {
		t.Fatalf("Claude applied after marker removal: %+v, %v", out, err)
	}
	for _, tc := range []struct {
		preview    *agentMemMusePreview
		name, code string
	}{
		{mp, "project", errCodeMemoryNotFound},
		{pp, "note", errCodeMemoryConflict},
	} {
		out, err := agentMemMuseApply(agentMemMuseReq{Scope: tc.preview.Scope, Dir: tc.preview.Dir, Project: agentMemSpacesProjectID,
			Items: []agentMemImportReqItem{{Name: tc.name, SourceHash: tc.preview.byName[tc.name].SourceHash}}}, time.Now())
		if agentMemCode(err) != tc.code {
			t.Fatalf("Muse applied after marker removal: %+v, %v", out, err)
		}
	}
}
