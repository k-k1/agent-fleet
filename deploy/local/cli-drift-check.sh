#!/usr/bin/env bash
# CLI version drift detection (P0).
#
# Why this exists: the ARG pins in workspace/Dockerfile only take effect at bake
# time. A Workspace with AF_AGENT_SELF_UPDATE_ALLOWED=1 and AF_AGENT_SELF_UPDATE=1
# has entrypoint.sh run `npm i -g <cli>@latest` on every boot, so **the live fleet
# runs versions ahead of the pins**. Meanwhile CI (e2e.yml) passes no version build-args
# and always verifies a pinned-version image = CI tests something other than
# production.
#
# This has hurt for real: the state detection that depends on claude's TUI footer
# strings (workspace/agent/internal/tmuxx) broke 3 times as of 2026-07-17, and all
# 3 were found by humans while CI stayed green (details in
# internal/tmuxx/testdata/footers/SOURCE.txt).
#
# This script cannot tell *what* broke. It only tells you **when to go look** —
# which by itself is a big step up from today (nobody notices new releases).
# Actual breakage detection is the job of the contract tests that run the real
# CLIs (P1).
#
# A row that cannot be read is reported per row, never as a whole-run failure: the
# watcher dispatches seven independent contracts off this output, and one unreadable
# source used to abort all seven (2026-09-09: claude 2.1.267 was detected, rtk's
# GitHub Releases call failed, and nothing was dispatched or recorded). Callers that
# need to know read `failed=` and skip only those rows.
#
# Usage:
#   deploy/local/cli-drift-check.sh            # check all agent CLIs
#   deploy/local/cli-drift-check.sh claude     # just one
#   deploy/local/cli-drift-check.sh --tables   # no network: does a hand-kept table disagree
#                                              # with the manifest? (exit 1 = yes, listed)
# Exit codes: 0 = pins match latest / 1 = drift / 2 = no row could be read at all
set -uo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
DOCKERFILE="$ROOT/workspace/Dockerfile"

if [ "${1:-}" = --tables ]; then
  exec "$(dirname "${BASH_SOURCE[0]}")/cli-tables-check.sh"
fi

# The rows come from the CLI manifest (cli-manifest.sh): name, ARG, release source, locator.
# The muse row exists for a proprietary CLI because its stable channel endpoint publishes the
# version anonymously (ADR 0095); rtk and the image tools (gh, gitleaks…) are not agent CLIs, but their drift is just as invisible
# without a row (they have no contract: see the manifest). Their sources: godev (go.dev/dl JSON),
# gittags (tags only), pypi, gcloud (the rapid channel's components file).
# shellcheck source=cli-manifest.sh
. "$(dirname "${BASH_SOURCE[0]}")/cli-manifest.sh"
manifest_load || exit 2
TARGETS=()
for _n in "${M_NAMES[@]}"; do
  TARGETS+=("$_n|${M_arg[$_n]}|${M_source[$_n]}|${M_locator[$_n]}")
done

CURL_RETRY=(--retry 3 --retry-delay 1 --retry-all-errors)
# Anonymous api.github.com calls share a 60/hour limit per runner address; the watch-only rows
# (gh, bkt, jira, gitleaks…) multiplied the GitHub calls, so send the job's token when there is one.
GH_AUTH=()
[ -z "${GH_TOKEN:-}" ] || GH_AUTH=(-H "Authorization: Bearer $GH_TOKEN")

# A new opencode major changes the server API, the plugin API and the TUI flags at once, so the
# opencode row reports one as drift but marks it for a manual cut-over (cli-pin-bump.sh never
# follows it).
major_of() { local m="${1%%.*}"; case "$m" in ''|*[!0-9]*) echo 0 ;; *) echo "$m" ;; esac; }

# Take the whole match set, then the first line. `sed … | head -1` would leave sed to
# die of SIGPIPE, and `pipefail` turns that into a 141 the caller reads as a crash.
arg_pin() {
  local out
  out="$(sed -n "s/^ARG $1=//p" "$DOCKERFILE")"
  [ -n "$out" ] || return 1
  printf '%s' "${out%%$'\n'*}"
}

want="${1:-}"
drift=0
rows=0
failed=()
# Table for the GitHub Actions Job Summary (if present); /dev/null otherwise.
SUMMARY="${GITHUB_STEP_SUMMARY:-/dev/null}"
{
  echo "## CLI version drift"
  echo
  echo "| CLI | Pin (Dockerfile ARG) | npm latest | |"
  echo "|---|---|---|---|"
} >> "$SUMMARY"

# A row that could not be read: warn, publish an empty `latest_<name>`, and carry on.
# The empty value is deliberate — a consumer that compares it against its last-tested
# version must see "unknown", never a plausible-looking version it would act on.
row_failed() { # row_failed <name> <pin-or-?> <reason>
  printf '%-10s %-14s %-14s %s\n' "$1" "$2" "?" "ERROR: $3"
  echo "cli-drift-check: warning: $1: $3" >&2
  echo "| $1 | \`$2\` | ? | ⚠ $3 |" >> "$SUMMARY"
  [ -z "${GITHUB_OUTPUT:-}" ] || printf 'latest_%s=\n' "$1" >> "$GITHUB_OUTPUT"
  failed+=("$1")
}

printf '%-10s %-14s %-14s %s\n' "CLI" "PIN" "LATEST" ""
for t in "${TARGETS[@]}"; do
  IFS='|' read -r name arg source locator <<< "$t"
  [ -n "$want" ] && [ "$want" != "$name" ] && continue
  rows=$((rows + 1))

  if ! pin="$(arg_pin "$arg")"; then
    row_failed "$name" "?" "ARG $arg not found in $DOCKERFILE"
    continue
  fi
  # Keep fetch failures separate so an empty response is never read as "no drift".
  # 一発勝負にしない: 実測で kiro の CDN が直前の別ホストへの接続直後に
  # `curl: (35) Send failure: Connection reset by peer` を返すことがあり、
  # 単発 curl だと「取得失敗」= exit 2 で赤くなる（リトライで必ず通る）。
  case "$source" in
    npm)
      latest="$(npm view "$locator" version 2>/dev/null)" ;;
    github)
      latest="$(curl -fsSL --max-time 20 "${CURL_RETRY[@]}" "${GH_AUTH[@]}" \
        "https://api.github.com/repos/${locator}/releases/latest" 2>/dev/null |
        jq -r '.tag_name // empty | sub("^v";"")' 2>/dev/null)" || latest="" ;;
    agy)
      latest="$(curl -fsSL --max-time 20 "${CURL_RETRY[@]}" "$locator" 2>/dev/null |
        jq -r '.version // empty' 2>/dev/null)" ;;
    cursor)
      # Fetch first, truncate after. The install script is long, so `curl | sed | head -1`
      # kills sed with SIGPIPE and `pipefail` reports 141 for a row that read fine.
      body="$(curl -fsSL --max-time 20 "${CURL_RETRY[@]}" "$locator" 2>/dev/null)"
      latest="$(sed -n 's|.*versions/\([0-9.]*-[a-f0-9]*\)/.*|\1|p' <<< "$body")"
      latest="${latest%%$'\n'*}" ;;
    grok)
      latest="$(curl -fsSL --max-time 20 "${CURL_RETRY[@]}" "$locator" 2>/dev/null)" || latest=""
      manifest_plain_version "$latest" || latest="" ;;
    kiro)
      latest="$(curl -fsSL --max-time 20 "${CURL_RETRY[@]}" "$locator" 2>/dev/null |
        jq -r '.version // .Version // empty' 2>/dev/null)" ;;
    muse)
      # The channel document's `version` IS the pin's shape (`1.3.0-R3401.1`), build id and
      # all, so no massaging is needed — and none is wanted: dropping the build id here would
      # compare `1.3.0` against a pin of `1.3.0-R3401.1` and report drift forever.
      latest="$(curl -fsSL --max-time 20 "${CURL_RETRY[@]}" "$locator" 2>/dev/null |
        jq -r '.version // empty' 2>/dev/null)" ;;
    godev)
      # go.dev/dl lists releases newest first, stable ones flagged; the pin has no `go` prefix.
      latest="$(curl -fsSL --max-time 20 "${CURL_RETRY[@]}" "$locator" 2>/dev/null |
        jq -r '[.[] | select(.stable)][0].version // empty | sub("^go";"")' 2>/dev/null)" || latest="" ;;
    gittags)
      # aws/aws-cli publishes tags, not releases, and glab (GitLab) and tea (Gitea) live off
      # GitHub. The locator is `<repo-url> <glob>`; read the tags with ls-remote (no API limit),
      # drop peeled refs, a leading `v` and pre-releases, take the highest.
      # Fetch first, sort after: no pipe into `head`/`tail` (SIGPIPE under pipefail).
      # A listing cut short by a failed run is not a listing: it would publish the highest
      # tag of a subset, so a non-zero exit leaves `latest` empty (an unreadable row).
      latest=""
      if body="$(git ls-remote --tags --refs "${locator%% *}" "${locator#* }" 2>/dev/null)"; then
        latest="$(sed -n 's|.*refs/tags/v\{0,1\}\(.*\)$|\1|p' <<< "$body" | grep -E '^[0-9]+\.[0-9]+\.[0-9]+$' | sort -V)" || latest=""
        latest="${latest##*$'\n'}"
      fi ;;
    pypi)
      latest="$(curl -fsSL --max-time 20 "${CURL_RETRY[@]}" "https://pypi.org/pypi/${locator}/json" 2>/dev/null |
        jq -r '.info.version // empty' 2>/dev/null)" || latest="" ;;
    gcloud)
      latest="$(curl -fsSL --max-time 20 "${CURL_RETRY[@]}" "$locator" 2>/dev/null |
        jq -r '.version // empty' 2>/dev/null)" || latest="" ;;
    *)
      latest="" ;;
  esac
  if [ -z "$latest" ]; then
    row_failed "$name" "$pin" "latest fetch failed ($source)"
    continue
  fi
  if [ -n "${GITHUB_OUTPUT:-}" ]; then
    printf 'pin_%s=%s\nlatest_%s=%s\n' "$name" "$pin" "$name" "$latest" >> "$GITHUB_OUTPUT"
  fi

  if [ "$pin" = "$latest" ]; then
    printf '%-10s %-14s %-14s %s\n' "$name" "$pin" "$latest" "ok"
    echo "| $name | \`$pin\` | \`$latest\` | ✅ in sync |" >> "$SUMMARY"
  elif [ "$name" = opencode ] && [ "$(major_of "$pin")" != "$(major_of "$latest")" ]; then
    # The registry's `latest` moved to another major. It is drift, but cli-pin-bump.sh must not
    # follow it: say so in the row.
    printf '%-10s %-14s %-14s %s\n' "$name" "$pin" "$latest" "MAJOR"
    echo "| $name | \`$pin\` | \`$latest\` | 🔶 other major (manual cut-over) |" >> "$SUMMARY"
    drift=1
  else
    printf '%-10s %-14s %-14s %s\n' "$name" "$pin" "$latest" "DRIFT"
    echo "| $name | \`$pin\` | \`$latest\` | 🔸 drift |" >> "$SUMMARY"
    drift=1
  fi
done

failed_csv="$(IFS=,; printf '%s' "${failed[*]-}")"
if [ -n "${GITHUB_OUTPUT:-}" ]; then
  printf 'failed=%s\n' "$failed_csv" >> "$GITHUB_OUTPUT"
fi
if [ -n "$failed_csv" ]; then
  {
    echo
    echo "Release sources that could not be read: \`${failed_csv//,/\`, \`}\`."
  } >> "$SUMMARY"
  echo
  echo "Could not read: $failed_csv (those rows are reported as unknown, not as 'no drift')."
fi

# Red only when there is nothing to report at all. One unreadable row is a warning:
# it must not take the other rows' answers down with it.
if [ "$rows" -gt 0 ] && [ "${#failed[@]}" -eq "$rows" ]; then
  echo "No release source could be read." >&2
  exit 2
fi

if [ "$drift" = 1 ]; then
  cat >> "$SUMMARY" <<'EOF'

**Workspaces with self-update enabled are running the latest versions above** (what CI
verifies is the pinned versions). Check that no upstream breakage has slipped in:

1. Run `claude --version` on a real workspace to confirm the effective version (don't
   trust the pin).
2. Re-verify the state-detection footer contract — recapture real panes following
   `workspace/agent/internal/tmuxx/testdata/footers/SOURCE.txt` and diff against the corpus.
3. If all is well, the Dockerfile ARGs are bumped (= what CI verifies is brought back in
   line with the live fleet) by `cli-pin-bump.yml`, for each kind whose latest passed its
   contract.
EOF
  echo
  echo "Drift detected: the live fleet (self-update enabled) is running latest."
  echo "Re-verify the state-detection footer contract (internal/tmuxx/testdata/footers/SOURCE.txt)."
  exit 1
fi
exit 0
