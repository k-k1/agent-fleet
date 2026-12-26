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
# docs/ and guide/ are inert although some Go and Console tests read them: those tests are
# the ones docs.yml's `docs-against-code` job runs on every PR (`make docs-code-tests`). A Go
# test that reads either tree is named TestRepoDocs*, a Console one is in DOCS_CONSOLE_TESTS
# in the Makefile; scripts/ci-changes-test.sh looks for literal paths in any other test.
#
# Before adding a path here, grep the tests and scripts the gated jobs run for it — including
# the `filepath.Join("..", "..", "docs", …)` form, which a grep for "docs/" misses. NOTICE,
# for one, is code: deploy/local/dist-stub-test.sh reads it.
#
# The release notes and the changelogs generated from them are inert: docs.yml stages and
# checks the notes, and TestDeployDataRootNamesAreReserved leaves both out of its scan of deploy/.
set -euo pipefail

inert() {
  case "$1" in
    docs/* | guide/*) return 0 ;;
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
