#!/usr/bin/env bash
# Decides whether a pull request touches anything ci.yml's build/test jobs read.
#
#   git diff --name-only --no-renames A B | scripts/ci-changes.sh   # prints code=true|false
#
# ci.yml's `changes` job appends the line to $GITHUB_OUTPUT, and every job with
# `needs: changes` runs only when it says `code=true`. A
# docs-only PR otherwise waits on the full Go and Console suites, none of which can change
# its outcome (#1573). The scans (secret-scan, release-scan) and docs.yml run regardless.
#
# The list below names what is inert, not what each job reads: the jobs read across each
# other's trees (a Console test parses workspace/agent Go source), so per-job path filters
# would skip a job that a change does break. Anything not listed counts as code, and so
# does an empty diff — when in doubt, answer true.
#
# Before adding a path here, grep the tests and scripts those jobs run for it — including
# the `filepath.Join("..", "..", "docs", …)` form, which a grep for "docs/" misses. These
# files under docs/ and guide/ are read by a test and are therefore code:
#   guide/ref/agents.md, guide/ref/agents.ja.md  (console/src/agents/guideTable.test.ts)
#   guide/ref/workspace-image.md                 (workspace/agent/env_tool_versions_test.go)
#   a new entry directly under guide/            (control-plane/workspace_docs_test.go)
#   NOTICE                                       (deploy/local/dist-stub-test.sh)
#   docs/decisions/0029-usage-accounting{,.ja}.md (workspace/agent/usage_features_catalog_test.go)
#   guide/operate/kubernetes/upgrade.md, upgrade.ja.md (control-plane/internal/runtime/runtime_kubernetes_home_test.go)
# The positive and negative controls are scripts/ci-changes-test.sh, which also looks for
# literal paths in the Go and Console tests that this list would skip.
#
# The release notes and the changelogs generated from them are inert: docs.yml stages and
# checks the notes, and TestDeployDataRootNamesAreReserved leaves both out of its scan of deploy/.
set -euo pipefail

inert() {
  case "$1" in
    guide/ref/agents.md | guide/ref/agents.ja.md | guide/ref/workspace-image.md) return 1 ;;
    docs/decisions/0029-usage-accounting.md | docs/decisions/0029-usage-accounting.ja.md) return 1 ;;
    guide/operate/kubernetes/upgrade.md | guide/operate/kubernetes/upgrade.ja.md) return 1 ;;
    docs/*) return 0 ;;
    guide/user/* | guide/assets/* | guide/admin/* | guide/operate/* | guide/ref/*) return 0 ;;
    guide/README.md | guide/README.ja.md | guide/_redirects.tsv) return 0 ;;
    deploy/release/notes/*) return 0 ;;
    deploy/release/dist-repo/CHANGELOG.md | deploy/release/dist-repo/CHANGELOG.ja.md) return 0 ;;
    scripts/docs-check.py | scripts/test_docs_check.py) return 0 ;;
    scripts/mcp_catalogue.py | scripts/mcp-catalogue/*) return 0 ;;
    */*) return 1 ;;
    *.md | LICENSE) return 0 ;;
  esac
  return 1
}

seen=0
# `|| [ -n "$f" ]` keeps a last line with no newline, and the CR is stripped so a CRLF list
# still matches the exceptions above; either slip would otherwise answer false.
while IFS= read -r f || [ -n "$f" ]; do
  f="${f%$'\r'}"
  [ -n "$f" ] || continue
  seen=1
  if ! inert "$f"; then
    echo "code=true"
    exit 0
  fi
done

if [ "$seen" -eq 0 ]; then
  echo "code=true"
else
  echo "code=false"
fi
