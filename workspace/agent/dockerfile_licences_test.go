package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// licenceExemptions are the release downloads in workspace/Dockerfile that ship no licence
// directory, keyed by a substring of the download URL. Each is a vendor binary baked only with
// BAKE_AGENT_CLIS=1, which the distributed images never set, and whose archive carries no licence
// file (a bare binary, or a README and a build stamp). Their terms are the vendor's own and are
// not ours to copy; NOTICE says they are not distributed. A new download needs a ship-licences.sh
// call or an entry here with its reason.
var licenceExemptions = map[string]string{
	"storage.googleapis.com/antigravity-public": "agy: the archive holds the bare binary; proprietary, baked only with BAKE_AGENT_CLIS=1",
	"downloads.cursor.com":                      "cursor-agent: no licence file at the top of the archive (only the bundled web-pack *.LICENSE.txt, which stay beside it); proprietary, baked only with BAKE_AGENT_CLIS=1",
	"x.ai/cli/unified":                          "grok: a bare binary download; proprietary, baked only with BAKE_AGENT_CLIS=1",
	"prod.download.cli.kiro.dev":                "kiro-cli: the zip holds the binary, install.sh, README and BUILD-INFO, no licence file; baked only with BAKE_AGENT_CLIS=1",
	"lookaside.facebook.com":                    "muse: a bare binary download; proprietary, baked only with BAKE_AGENT_CLIS=1",
}

var (
	shipCallRe  = regexp.MustCompile(`/opt/af-licences/ship\.sh\s+([A-Za-z0-9_-]+)\s+(\S+)`)
	curlCallRe  = regexp.MustCompile(`\bcurl\s+-`)
	urlInStepRe = regexp.MustCompile(`https?://`)
)

// dockerInstructions returns the instructions of a Dockerfile as Docker reads them: continuation
// lines joined, and comment lines inside a continuation dropped.
func dockerInstructions(df string) []string {
	var out []string
	var cur strings.Builder
	open := false
	for _, line := range strings.Split(df, "\n") {
		trim := strings.TrimSpace(line)
		if strings.HasPrefix(trim, "#") || (trim == "" && !open) {
			continue
		}
		if strings.HasSuffix(trim, "\\") {
			cur.WriteString(strings.TrimSuffix(trim, "\\") + " ")
			open = true
			continue
		}
		cur.WriteString(trim)
		out = append(out, cur.String())
		cur.Reset()
		open = false
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

// licenceProblems lists what is wrong with how the Dockerfile ships the licence files of the
// release archives it downloads. licenceDir is workspace/licenses (the texts of tools whose archive
// carries none).
func licenceProblems(df, licenceDir string) []string {
	var problems []string
	add := func(format string, a ...any) { problems = append(problems, fmt.Sprintf(format, a...)) }

	ins := dockerInstructions(df)
	copyShip, copyTexts, cleanup := -1, -1, -1
	for i, in := range ins {
		switch {
		case strings.HasPrefix(in, "COPY ship-licences.sh /opt/af-licences/ship.sh"):
			copyShip = i
		case strings.HasPrefix(in, "COPY licenses/ /opt/af-licences/licenses/"):
			copyTexts = i
		case in == "RUN rm -rf /opt/af-licences":
			cleanup = i
		}
	}
	if copyShip < 0 {
		add("no `COPY ship-licences.sh /opt/af-licences/ship.sh`: the download steps have nothing to call")
	}
	if copyTexts < 0 {
		add("no `COPY licenses/ /opt/af-licences/licenses/`")
	}
	if cleanup < 0 {
		add("no `RUN rm -rf /opt/af-licences` after the last download: the build script would stay in the image")
	}

	downloads, usedExemptions, usedTexts := 0, map[string]bool{}, map[string]bool{}
	for i, in := range ins {
		if !strings.HasPrefix(in, "RUN ") {
			continue
		}
		ships := shipCallRe.FindAllStringSubmatch(in, -1)
		for _, m := range ships {
			if copyShip < 0 || i < copyShip {
				add("RUN #%d calls ship.sh for %s before the script is copied in", i, m[1])
			}
			if cleanup >= 0 && i >= cleanup {
				add("RUN #%d calls ship.sh for %s after it was removed", i, m[1])
			}
		}
		for _, m := range regexp.MustCompile(`/opt/af-licences/licenses/([A-Za-z0-9_-]+)/`).FindAllStringSubmatch(in, -1) {
			usedTexts[m[1]] = true
			if copyTexts < 0 || i < copyTexts {
				add("RUN #%d reads licenses/%s before they are copied in", i, m[1])
			}
		}
		// The URL may sit in a variable (base=...; curl ... "${base}/${asset}"), so a step is a
		// download when it calls curl and names a URL anywhere.
		if !curlCallRe.MatchString(in) || !urlInStepRe.MatchString(in) {
			if len(ships) > 0 {
				add("RUN #%d calls ship.sh but downloads nothing: %.80s", i, in)
			}
			continue
		}
		downloads++
		exempt := ""
		for key := range licenceExemptions {
			if strings.Contains(in, key) {
				exempt = key
			}
		}
		switch {
		case exempt != "" && len(ships) > 0:
			add("%s is in licenceExemptions but its download step ships licences: drop the exemption", exempt)
		case exempt != "":
			usedExemptions[exempt] = true
		case len(ships) == 0:
			add("a download step ships no licence files (call /opt/af-licences/ship.sh <tool> <unpacked dir>, or add a reasoned entry to licenceExemptions): %.120s", in)
		}
	}
	if downloads == 0 {
		add("found no download step: the parser sees nothing")
	}
	for key, reason := range licenceExemptions {
		if reason == "" {
			add("exemption %s has no reason", key)
		}
		if !usedExemptions[key] {
			add("licenceExemptions lists %s, which no download step matches any more; drop the entry", key)
		}
	}

	// Texts for a tool whose archive carries none: complete, and used by a download step.
	dirs, _ := filepath.Glob(filepath.Join(licenceDir, "*"))
	sort.Strings(dirs)
	for _, d := range dirs {
		tool := filepath.Base(d)
		if st, err := os.Stat(d); err != nil || !st.IsDir() {
			add("licenses/%s is not a directory", tool)
			continue
		}
		if !usedTexts[tool] {
			add("licenses/%s is not copied by any download step", tool)
		}
		if _, err := os.Stat(filepath.Join(d, "SOURCE")); err != nil {
			add("licenses/%s has no SOURCE file (where the text comes from and which licence it is)", tool)
		}
		if m, _ := filepath.Glob(filepath.Join(d, "LICENSE*")); len(m) == 0 {
			add("licenses/%s has no LICENSE* file", tool)
		}
		if b, err := os.ReadFile(filepath.Join(d, "SOURCE")); err == nil && !strings.Contains(string(b), "https://") {
			add("licenses/%s/SOURCE has no source link", tool)
		}
	}
	for tool := range usedTexts {
		if _, err := os.Stat(filepath.Join(licenceDir, tool)); err != nil {
			add("a download step reads licenses/%s, which does not exist", tool)
		}
	}
	return problems
}

// Every release archive the workspace image downloads ships the licence files it carries under
// /usr/local/share/doc/<tool>/ (#6680), so the build fails the day a download is added without
// them, and the day an archive stops carrying them (ship-licences.sh exits non-zero then).
func TestDownloadedToolsShipLicences(t *testing.T) {
	raw, err := os.ReadFile("../Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range licenceProblems(string(raw), "../licenses") {
		t.Error(p)
	}
}

// The check above must catch what it exists for: each alteration of the real Dockerfile has to
// raise a problem, or the parser has stopped seeing the steps and the test above passes by
// looking at nothing.
func TestDownloadedToolsLicenceCheckCatches(t *testing.T) {
	raw, err := os.ReadFile("../Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	df := string(raw)
	ghLine := `/opt/af-licences/ship.sh gh "/tmp/gh_${GH_VERSION}_linux_${gharch}"; \`
	cases := []struct{ name, from, to string }{
		{"a download without a ship call", ghLine, `true; \`},
		{"a new download without a ship call", "ARG TEA_VERSION\n", "RUN curl -fsSL https://example.invalid/tool.tgz -o /tmp/t.tgz\nARG TEA_VERSION\n"},
		{"the script copy removed", "COPY ship-licences.sh /opt/af-licences/ship.sh\n", ""},
		{"the texts copy removed", "COPY licenses/ /opt/af-licences/licenses/\n", ""},
		{"the cleanup removed", "RUN rm -rf /opt/af-licences\n", ""},
		{"a stale exemption", "https://x.ai/cli/unified/", "https://example.invalid/unified/"},
		{"a ship call without a download", "ARG TEA_VERSION\n", "RUN /opt/af-licences/ship.sh tea /src\nARG TEA_VERSION\n"},
	}
	for _, c := range cases {
		if strings.Count(df, c.from) < 1 {
			t.Errorf("%s: the text to alter is not in the Dockerfile", c.name)
			continue
		}
		if got := licenceProblems(strings.Replace(df, c.from, c.to, 1), "../licenses"); len(got) == 0 {
			t.Errorf("%s: not caught", c.name)
		}
	}
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "orphan"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := licenceProblems(df, dir); len(got) < 2 {
		t.Errorf("a licenses/ directory no step copies, with no SOURCE or LICENSE: want problems, got %v", got)
	}
}
