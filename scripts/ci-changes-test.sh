#!/usr/bin/env bash
# Positive and negative controls for scripts/ci-changes.sh. Run by ci.yml's `changes` job
# before it classifies the PR, so a broken classifier fails there instead of quietly
# skipping the build/test jobs.
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
FAILED=0

check() {
  local want="$1" input="$2" got
  got="$(printf '%b' "$input" | "$HERE/ci-changes.sh")"
  if [ "$got" != "code=$want" ]; then
    echo "FAIL: want code=$want, got $got for: $(printf '%b' "$input" | tr '\n' ' ')"
    FAILED=1
  fi
}

# Inert only.
check false 'docs/log/123-x.md\n'
check false 'docs/img/a.png\nguide/user/x.ja.md\n'
check false 'README.md\nREADME.ja.md\nCONTRIBUTING.md\nAGENTS.md\nLICENSE\n'
check false 'scripts/docs-check.py\nscripts/test_docs_check.py\n'
check false 'scripts/mcp_catalogue.py\nscripts/mcp-catalogue/tools.tsv\n'
check false 'guide/ref/agents-other.md\n'
check false 'guide/operate/kubernetes/gke.md\nguide/operate/kubernetes/upgrade-notes.md\n'
check false 'guide/README.md\nguide/README.ja.md\nguide/_redirects.tsv\nguide/admin/a.md\nguide/assets/a.webp\n'
check false 'deploy/release/notes/index.tsv\ndeploy/release/notes/0.62.0.ja.md\n'
check false 'deploy/release/dist-repo/CHANGELOG.md\ndeploy/release/dist-repo/CHANGELOG.ja.md\n'

# Code, alone or mixed in with inert files.
check true 'control-plane/main.go\n'
check true 'docs/a.md\nconsole/src/App.tsx\n'
check true 'guide/ref/agents.md\n'
check true 'docs/a.md\nguide/ref/agents.ja.md\n'
check true 'docs/decisions/0029-usage-accounting.md\n'
check true 'docs/a.md\ndocs/decisions/0029-usage-accounting.ja.md\n'
check true 'workspace/workspace-notes.md\n'
check true 'workspace/agent/knowledge/af-usage.md\n'
check true 'deploy/kubernetes/README.md\n'
check true 'guide/operate/kubernetes/upgrade.md\n'
check true 'docs/a.md\nguide/operate/kubernetes/upgrade.ja.md\n'
check true '.github/workflows/ci.yml\n'
check true 'scripts/ci-changes.sh\n'
check true 'go.work\n'
check true 'NOTICE\n'
check true 'guide/ref/workspace-image.md\n'
check true 'guide/new-shelf/a.md\n'
check true 'guide/new-page.md\n'
check true 'deploy/release/dist-repo/install.sh\n'
check true 'deploy/release/dist-repo/README.md\n'
check true 'deploy/release/notes-body.sh\n'

# Malformed input still classifies: no final newline, CRLF line endings.
check true 'docs/a.md\nconsole/src/App.tsx'
check true 'guide/ref/agents.md\r\n'
check false 'docs/a.md\r\nREADME.md\r\n'

# Nothing to classify.
check true ''
check true '\n'

# A file a Go or Console test names by a literal path has to count as code: skipping the job
# that reads it leaves main red after a green PR. Paths built from variables are not seen here.
read_by_tests() {
  git -C "$HERE/.." grep -hoE '("\.\.", )+"(docs|guide)"(, "[^"]+")+|(\.\./)+(docs|guide)/[^"'"'"'` )]+' \
    -- '*_test.go' '*.test.ts' '*.test.tsx' \
    | sed -E 's/", "/\//g; s/"//g; s/^(\.\.\/)+//' | sort -u
}
READ="$(read_by_tests)"
seen=0
while IFS= read -r f; do
  [ -f "$HERE/../$f" ] || continue
  seen=$((seen + 1))
  check true "$f\n"
done <<< "$READ"
# At least the agents guide, the image guide and the upgrade guide, or the search broke.
if [ "$seen" -lt 4 ]; then
  echo "FAIL: found only $seen doc files read by tests"
  FAILED=1
fi

if [ "$FAILED" -ne 0 ]; then
  exit 1
fi
echo "ci-changes: all checks passed"
