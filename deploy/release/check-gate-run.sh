#!/usr/bin/env bash
# publish-dist's preflight: refuse to publish a commit that has no green release-gate run.
#
#   GH_TOKEN=... GITHUB_REPOSITORY=owner/repo SHA=<commit> REF_NAME=<ref> \
#     [SKIP_RELEASE_GATE_CHECK=true] deploy/release/check-gate-run.sh
#
# release-gate is the only place the release artifacts are built and run for real, and it has
# no push trigger on main, so nothing else guarantees it ran on the commit being published.
# The latest COMPLETED run for exactly this sha must have concluded `success`; a cancelled or
# failed latest run counts as not green even when an older one passed.
#
# Exit codes: 0 = green (or skipped on request), 1 = no green run (refuse), 2 = the lookup
# itself failed or an input is malformed. A failed lookup refuses too: when in doubt, answer
# "not verified" — the escape hatch is the explicit SKIP_RELEASE_GATE_CHECK=true.
#
#   GITHUB_STEP_SUMMARY   where the markdown section is appended (default: discarded)
set -uo pipefail

REPO="${GITHUB_REPOSITORY:?GITHUB_REPOSITORY is required}"
SHA="${SHA:?SHA is required}"
REF="${REF_NAME:-main}"
SKIP="${SKIP_RELEASE_GATE_CHECK:-false}"
SUMMARY="${GITHUB_STEP_SUMMARY:-/dev/null}"

# Workflow-command messages end at a newline; % \r \n must be escaped.
esc() { local s="$1"; s="${s//'%'/%25}"; s="${s//$'\r'/%0D}"; s="${s//$'\n'/%0A}"; printf '%s' "$s"; }

case "$SKIP" in
  true)
    echo "::warning::skip_release_gate_check is on: commit $SHA is published WITHOUT checking that release-gate passed on it."
    {
      echo "### release-gate check skipped"
      echo
      echo "\`skip_release_gate_check\` was set, so \`$SHA\` was **not** checked for a green \`release-gate\` run."
    } >> "$SUMMARY"
    exit 0 ;;
  false|"") ;;
  *) echo "::error::SKIP_RELEASE_GATE_CHECK must be true or false, got: $(esc "$SKIP")"; exit 2 ;;
esac

case "$SHA" in
  *[!0-9a-f]*|"") echo "::error::SHA is not a hex commit id: $(esc "$SHA")"; exit 2 ;;
esac

fix="run release-gate on $SHA first: gh workflow run release-gate.yml --ref $(printf '%q' "$REF")  (wait for it to pass, then dispatch publish-dist again; or set skip_release_gate_check to publish without it)"

if ! raw="$(gh api "repos/$REPO/actions/workflows/release-gate.yml/runs?head_sha=$SHA&status=completed&per_page=100" 2>&1)"; then
  echo "::error::could not look up release-gate runs for $SHA, so it is not verified: $(esc "$raw")"
  echo "::error::$(esc "$fix")"
  { echo "### release-gate check failed"; echo; echo "Could not list the \`release-gate\` runs for \`$SHA\`."; } >> "$SUMMARY"
  exit 2
fi

# An empty body is a lookup that did not answer, not "no runs".
if [ -z "$raw" ]; then
  echo "::error::the release-gate run list for $SHA came back empty, so it is not verified."
  exit 2
fi

# Latest by creation time; the id breaks a tie. A re-run keeps its run id and reports its
# newest attempt's conclusion, so it needs no special case. The fields that decide the order
# are checked first: a run without a numeric id or a created_at would otherwise sort below a
# real one and let an older green run win. @tsv escapes a tab inside a field, so a value can
# never forge a column. TZ=UTC: jq 1.6's todateiso8601 round trip goes through the local zone,
# so any other TZ would reject a valid timestamp. \A..\z, not ^..$: $ also matches before a trailing newline.
# The body must be exactly one JSON document: with several, jq would print several rows and the
# first one would win. A value that parses but cannot be real (id 0, -1 or 1.5, a short head_sha,
# 2026-02-30 or month 00, which the timestamp round trip rejects) is unreadable too. Every run is validated (not only those of this sha), so a run whose
# head_sha or timestamp is unusable cannot fall out of the filter or sort below an older green one.
if ! row="$(printf '%s' "$raw" | TZ=UTC jq -rs '
      (if length == 1 then .[0] else error("expected exactly one JSON document, got \(length)") end)
      | (.workflow_runs | if type == "array" then . else error("workflow_runs is not a list") end)
      | if all(.[]; (.id | type) == "number" and .id >= 1 and .id == (.id | floor)
                    and (.head_sha | type) == "string" and (.head_sha | test("\\A[0-9a-f]{40}\\z"))
                    and ((.created_at | type) == "string")
                    and (.created_at | test("^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$"))
                    and ((.created_at | fromdateiso8601 | todateiso8601) == .created_at))
        then . else error("a run has an invalid id (positive integer), head_sha (40 hex) or created_at (a real UTC timestamp)") end
      | map(select(.head_sha == $sha))
      | sort_by([.created_at, .id]) | last
      | if . == null then "" else [.id, (.conclusion // "null"), (.html_url // "")] | @tsv end' \
      --arg sha "$SHA" 2>&1)"; then
  echo "::error::could not read the release-gate run list for $SHA, so it is not verified: $(esc "$row")"
  exit 2
fi

if [ -z "$row" ]; then
  echo "::error::no completed release-gate run found for $SHA."
  echo "::error::$(esc "$fix")"
  { echo "### release-gate check failed"; echo; echo "No completed \`release-gate\` run for \`$SHA\`."; echo; echo "\`$fix\`"; } >> "$SUMMARY"
  exit 1
fi

IFS=$'\t' read -r id conclusion url <<< "$row"
if [ "$conclusion" != success ]; then
  echo "::error::the latest completed release-gate run for $SHA concluded $(esc "$conclusion"): $(esc "$url")"
  echo "::error::$(esc "$fix")"
  { echo "### release-gate check failed"; echo; echo "Latest \`release-gate\` run for \`$SHA\` concluded \`$conclusion\`: $url"; echo; echo "\`$fix\`"; } >> "$SUMMARY"
  exit 1
fi

echo "release-gate run $id passed on $SHA: $url"
{ echo "### release-gate check"; echo; echo "\`$SHA\` passed \`release-gate\`: $url"; } >> "$SUMMARY"
exit 0
