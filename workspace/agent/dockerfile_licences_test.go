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

// licenceRow is one known release download in workspace/Dockerfile: the tools its step must ship
// (tool directory under /usr/local/share/doc, with the primary licence file(s) the
// ship-licences.sh call must name, so the build fails when the archive lacks one), and how many
// curl / wget commands the step may run for it (the archive and, for glab and rtk, its checksums).
type licenceRow struct {
	tools     map[string][]string
	downloads int
}

// licenceShips maps a substring of the download URL to what the step must ship. One step can hold
// more than one row (the Session Manager plugin and the AWS CLI share a RUN), and then each row is
// checked by itself. The step may run exactly the downloads its rows and exemptions account for: a
// further curl in a RUN that also downloads a known tool fails the check.
var licenceShips = map[string]licenceRow{
	"raw.githubusercontent.com/earendil-works/pi/": {map[string][]string{"pi": {"LICENSE"}}, 1},
	"github.com/grafana/mcp-grafana/releases":      {map[string][]string{"mcp-grafana": {"LICENSE"}}, 1},
	"awscli.amazonaws.com":                         {map[string][]string{"aws-cli": {"THIRD_PARTY_LICENSES"}}, 1},
	"s3.amazonaws.com/session-manager-downloads":   {map[string][]string{"session-manager-plugin": {"LICENSE"}}, 1},
	"github.com/cli/cli/releases":                  {map[string][]string{"gh": {"LICENSE"}}, 1},
	"gitlab.com/api/v4/projects/gitlab-org%2Fcli":  {map[string][]string{"glab": {"LICENSE"}}, 2},
	"github.com/rtk-ai/rtk/releases":               {map[string][]string{"rtk": {"LICENSE"}}, 2},
	"go.dev/dl":                                    {map[string][]string{"go": {"LICENSE"}}, 1},
	"static.rust-lang.org/dist":                    {map[string][]string{"rust": {"COPYRIGHT", "LICENSE-APACHE", "LICENSE-MIT"}}, 1},
}

// licenceExemptions are the release downloads in workspace/Dockerfile that ship no licence
// directory, keyed by a substring of the download URL (each accounts for one download command). Each is a vendor binary baked only with
// BAKE_AGENT_CLIS=1, which the distributed images never set. None has a licence file at the top of
// its archive (a bare binary, or a README and a build stamp; cursor's tarball holds only the
// bundled web-pack *.LICENSE.txt files, which stay beside it in the install directory). Their
// terms are the vendor's own and are not ours to copy; NOTICE says they are not distributed.
var licenceExemptions = map[string]string{
	"storage.googleapis.com/antigravity-public": "agy: the archive holds the bare binary; proprietary",
	"downloads.cursor.com":                      "cursor-agent: no licence file of the tool at the top of the archive; proprietary",
	"x.ai/cli/unified":                          "grok: a bare binary download; proprietary",
	"prod.download.cli.kiro.dev":                "kiro-cli: the zip holds the binary, install.sh, README and BUILD-INFO; no licence file",
	"lookaside.facebook.com":                    "muse: a bare binary download; proprietary",
}

var (
	// A ship call in command position: the start of the step, after `;` / `&&` / `then`, not an
	// argument of echo or a word in a comment.
	shipCallRe = regexp.MustCompile(`(?:^RUN\s+|[;&|(]\s*|\bthen\s+|\bdo\s+)/opt/af-licences/ship\.sh\s+([^;&|)]+)`)
	// A download in command position: curl or wget as the command, however its arguments are
	// ordered and wherever the URL lives. An ADD of a URL is the third form Docker has.
	downloadCmdRe = regexp.MustCompile(`(?:^RUN\s+|[;&|(]\s*|\bthen\s+|\bdo\s+)(?:curl|wget)\s`)
	addURLRe      = regexp.MustCompile(`^ADD\s.*://`)
	execFormRe    = regexp.MustCompile(`^RUN\s+\[.*\b(?:curl|wget|ship\.sh)\b`)
	textsDirRe    = regexp.MustCompile(`/opt/af-licences/licenses/([A-Za-z0-9_-]+)/`)
	forFilesRe    = regexp.MustCompile(`for f in ([^;]+); do`)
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

// shellView returns a step as the shell reads its command positions: a command substitution starts
// a command, and a separator inside quotes (an echo of "(...") is not a separator.
func shellView(step string) string {
	var out strings.Builder
	var quote byte
	escaped := false
	for i := 0; i < len(step); i++ {
		c := step[i]
		switch {
		case escaped:
			escaped = false
		case c == '\\' && quote != '\'':
			escaped = true
		case quote == 0 && (c == '"' || c == '\''), quote != 0 && c == quote:
			if quote == 0 {
				quote = c
			} else {
				quote = 0
			}
		case c == '`' || (c == '$' && i+1 < len(step) && step[i+1] == '('):
			// A command substitution starts a command even inside double quotes.
			out.WriteString("; ")
			if c == '$' {
				i++
			}
			continue
		case quote != 0 && strings.IndexByte(";&|(", c) >= 0:
			c = ' '
		}
		out.WriteByte(c)
	}
	return out.String()
}

// shipCall is one ship-licences.sh call: the tool, its unpacked directory, the files it requires.
type shipCall struct {
	tool     string
	required []string
}

func shipCalls(step string) []shipCall {
	var calls []shipCall
	for _, m := range shipCallRe.FindAllStringSubmatch(shellView(step), -1) {
		f := strings.Fields(m[1])
		if len(f) < 2 {
			calls = append(calls, shipCall{tool: strings.Join(f, " ")})
			continue
		}
		calls = append(calls, shipCall{tool: f[0], required: f[2:]})
	}
	return calls
}

// licenceProblems lists what is wrong with how the Dockerfile ships the licence files of the
// release archives it downloads. licenceDir is workspace/licenses (the texts of tools whose archive
// carries none). The forms of download it understands are curl or wget as a command, and ADD of a
// URL; a step in one of those forms must be a row of licenceShips or licenceExemptions.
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

	downloads, usedShips, usedExemptions, usedTexts := 0, map[string]bool{}, map[string]bool{}, map[string]string{}
	for i, in := range ins {
		calls := shipCalls(in)
		for _, c := range calls {
			if copyShip < 0 || i < copyShip {
				add("instruction #%d calls ship.sh for %s before the script is copied in", i, c.tool)
			}
			if cleanup >= 0 && i >= cleanup {
				add("instruction #%d calls ship.sh for %s after it was removed", i, c.tool)
			}
			if len(c.required) == 0 {
				add("the ship.sh call for %q names no required licence file", c.tool)
			}
		}
		for _, m := range textsDirRe.FindAllStringSubmatch(in, -1) {
			usedTexts[m[1]] = in
			if copyTexts < 0 || i < copyTexts {
				add("instruction #%d reads licenses/%s before they are copied in", i, m[1])
			}
		}
		if execFormRe.MatchString(in) {
			add("a RUN in exec (JSON) form downloads or ships licences, which the check cannot read; write it in shell form: %.80s", in)
		}
		view := shellView(in)
		nDownloads := len(downloadCmdRe.FindAllStringIndex(view, -1))
		if addURLRe.MatchString(in) {
			nDownloads++
		}
		isDownload := nDownloads > 0
		if !isDownload {
			if len(calls) > 0 && !strings.HasPrefix(in, "RUN ") {
				add("ship.sh is called outside a RUN: %.80s", in)
			}
			continue
		}
		downloads++
		matched, accounted := false, 0
		for key, row := range licenceShips {
			if !strings.Contains(in, key) {
				continue
			}
			matched = true
			accounted += row.downloads
			for tool, required := range row.tools {
				usedShips[key] = true
				found := false
				for _, c := range calls {
					if c.tool != tool {
						continue
					}
					found = true
					have := map[string]bool{}
					for _, r := range c.required {
						have[r] = true
					}
					for _, r := range required {
						if !have[r] {
							add("the ship.sh call for %s must require %s", tool, r)
						}
					}
				}
				if !found {
					add("the download from %s ships no licence files for %s (call /opt/af-licences/ship.sh %s <unpacked dir> %s)", key, tool, tool, strings.Join(required, " "))
				}
			}
		}
		for key := range licenceExemptions {
			if !strings.Contains(in, key) {
				continue
			}
			matched = true
			accounted++
			usedExemptions[key] = true
			if len(calls) > 0 {
				add("%s is in licenceExemptions but its download step ships licences: drop the exemption", key)
			}
		}
		if matched && nDownloads != accounted {
			add("a step runs %d download commands but its known downloads account for %d: register the other (licenceShips / licenceExemptions) or move it to a step of its own: %.120s", nDownloads, accounted, in)
		}
		if !matched {
			add("a download step is in neither licenceShips nor licenceExemptions (ship its licence files with /opt/af-licences/ship.sh and add a row, or add a reasoned exemption): %.120s", in)
		}
	}
	if downloads == 0 {
		add("found no download step: the parser sees nothing")
	}
	for key := range licenceShips {
		if !usedShips[key] {
			add("licenceShips lists %s, which no download step matches any more; drop the row", key)
		}
	}
	for key, reason := range licenceExemptions {
		if reason == "" {
			add("exemption %s has no reason", key)
		}
		if !usedExemptions[key] {
			add("licenceExemptions lists %s, which no download step matches any more; drop the entry", key)
		}
	}

	// Texts for a tool whose archive carries none: complete, named file by file in the step that
	// copies them, and used by a download step.
	dirs, _ := filepath.Glob(filepath.Join(licenceDir, "*"))
	sort.Strings(dirs)
	for _, d := range dirs {
		tool := filepath.Base(d)
		if st, err := os.Stat(d); err != nil || !st.IsDir() {
			add("licenses/%s is not a directory", tool)
			continue
		}
		step, used := usedTexts[tool]
		if !used {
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
		if !used {
			continue
		}
		// The step names each file; a file removed from the directory, or one the step does not
		// name, must not go unnoticed (a wildcard would copy whatever is there).
		listed := map[string]bool{}
		for _, m := range forFilesRe.FindAllStringSubmatch(step, -1) {
			for _, f := range strings.Fields(m[1]) {
				listed[f] = true
			}
		}
		entries, _ := os.ReadDir(d)
		onDisk := map[string]bool{}
		for _, e := range entries {
			onDisk[e.Name()] = true
			if !listed[e.Name()] {
				add("licenses/%s/%s is not named in the step that copies licenses/%s", tool, e.Name(), tool)
			}
		}
		for f := range listed {
			if !onDisk[f] {
				add("the step copies licenses/%s/%s, which does not exist", tool, f)
			}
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
// them, and the day an archive stops carrying its primary licence file (ship-licences.sh exits
// non-zero then).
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
	const (
		ghCall   = `/opt/af-licences/ship.sh gh "/tmp/gh_${GH_VERSION}_linux_${gharch}" LICENSE; \`
		smpCall  = `/opt/af-licences/ship.sh session-manager-plugin /usr/local/sessionmanagerplugin LICENSE; \`
		awsCall  = `/opt/af-licences/ship.sh aws-cli /tmp/aws THIRD_PARTY_LICENSES; \`
		goCall   = `/opt/af-licences/ship.sh go /usr/local/go LICENSE; \`
		rustCall = `ship.sh rust /tmp/rust-dist COPYRIGHT LICENSE-APACHE LICENSE-MIT;`
	)
	cases := []struct{ name, from, to string }{
		{"a download without a ship call", ghCall, `true; \`},
		{"a ship call turned into an echo", ghCall, `echo /opt/af-licences/ship.sh gh /tmp/x LICENSE; \`},
		{"one of two downloads in a step loses its ship call", smpCall, `true; \`},
		{"the other of the two loses its ship call", awsCall, `true; \`},
		{"a ship call without a required file", goCall, `/opt/af-licences/ship.sh go /usr/local/go; \`},
		{"a ship call that no longer requires the primary file", goCall, `/opt/af-licences/ship.sh go /usr/local/go PATENTS; \`},
		{"a rust call that requires less", rustCall, `ship.sh rust /tmp/rust-dist COPYRIGHT;`},
		{"a new curl download", "ARG TEA_VERSION\n", "RUN curl -fsSL https://example.invalid/tool.tgz -o /tmp/t.tgz\nARG TEA_VERSION\n"},
		{"a new curl with the URL first", "ARG TEA_VERSION\n", "RUN curl https://example.invalid/tool.tgz -fsSL -o /tmp/t.tgz\nARG TEA_VERSION\n"},
		{"a new curl with the URL in a variable", "ARG TEA_VERSION\n", "RUN u=https://example.invalid/t.tgz; curl -fsSL \"$u\" -o /tmp/t.tgz\nARG TEA_VERSION\n"},
		{"a new wget", "ARG TEA_VERSION\n", "RUN wget https://example.invalid/tool.tgz\nARG TEA_VERSION\n"},
		{"a new ADD of a URL", "ARG TEA_VERSION\n", "ADD https://example.invalid/tool.tgz /tmp/\nARG TEA_VERSION\n"},
		{"an unregistered download beside a known one", "/usr/local/libexec/gh --version", "curl -fsSL https://example.invalid/new -o /usr/local/bin/new-tool; chmod +x /usr/local/bin/new-tool; /usr/local/libexec/gh --version"},
		{"a ship call turned into an echo with a bracket", ghCall, `echo "(" /opt/af-licences/ship.sh gh /tmp/x LICENSE; \\`},
		{"a curl in a command substitution", "ARG TEA_VERSION\n", "RUN x=\"$(curl -fsSL https://example.invalid/t)\"\nARG TEA_VERSION\n"},
		{"a new curl in exec form", "ARG TEA_VERSION\n", "RUN [\"curl\", \"-fsSL\", \"https://example.invalid/t\"]\nARG TEA_VERSION\n"},
		{"a new ADD of a URL in exec form", "ARG TEA_VERSION\n", "ADD [\"https://example.invalid/t.tgz\", \"/tmp/\"]\nARG TEA_VERSION\n"},
		{"the script copy removed", "COPY ship-licences.sh /opt/af-licences/ship.sh\n", ""},
		{"the texts copy removed", "COPY licenses/ /opt/af-licences/licenses/\n", ""},
		{"the cleanup removed", "RUN rm -rf /opt/af-licences\n", ""},
		{"a stale exemption", "https://x.ai/cli/unified/", "https://example.invalid/unified/"},
		{"a ship call without a download", "ARG TEA_VERSION\n", "RUN /opt/af-licences/ship.sh tea /src LICENSE\nARG TEA_VERSION\n"},
		{"a supplement file dropped from the step", "for f in LICENSE.txt Apache-2.0.txt SOURCE; do", "for f in LICENSE.txt SOURCE; do"},
		{"a supplement file that does not exist", "for f in LICENSE.txt Apache-2.0.txt SOURCE; do", "for f in LICENSE.txt Apache-2.0.txt SOURCE Missing.txt; do"},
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

	// A file in licenses/<tool> that the copying step does not name, and a directory no step uses.
	dir := t.TempDir()
	for _, f := range []string{"LICENSE.txt", "Apache-2.0.txt", "SOURCE", "Extra.txt"} {
		if err := os.MkdirAll(filepath.Join(dir, "aws-cli"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "aws-cli", f), []byte("https://example.invalid\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(dir, "orphan"), 0o755); err != nil {
		t.Fatal(err)
	}
	got := strings.Join(licenceProblems(df, dir), "\n")
	for _, want := range []string{"Extra.txt is not named", "licenses/orphan is not copied"} {
		if !strings.Contains(got, want) {
			t.Errorf("the problems lack %q:\n%s", want, got)
		}
	}
}
