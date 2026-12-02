#!/usr/bin/env bash
# deploy/release/check-gate-run.sh against a stub `gh`.
#
#   deploy/local/release-gate-check-stub-test.sh
#
# Pinned: a green latest run passes; no run, a failed / cancelled latest run, and a failing
# lookup all refuse (a lookup that failed is "not verified", never "fine"); an older green
# run does not rescue a newer red one, and a green run on ANOTHER sha does not count; the
# skip input passes without calling gh and says so loudly; the stub insists on the
# release-gate.yml runs endpoint, the exact head_sha and the completed filter, so a wrong
# query cannot pass.
set -euo pipefail
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
CHECK="${CHECK:-$HERE/../release/check-gate-run.sh}"

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT
STUB="$WORK/bin"; mkdir -p "$STUB"

fail() {
  echo "NG: $1"
  for f in out summary calls; do [ -s "$WORK/$f" ] && { echo "--- $f ---"; cat "$WORK/$f"; }; done
  exit 1
}

SHA=0123456789abcdef0123456789abcdef01234567
OTHER=fedcba9876543210fedcba9876543210fedcba98

# `gh api <path>` prints $STUB_JSON (the runs response), or fails when STUB_FAIL is set.
cat > "$STUB/gh" <<'FAKE'
#!/usr/bin/env bash
echo "gh $*" >> "$STUB_CALLS"
[ "${1:-}" = api ] || { echo "unexpected gh call: $*" >&2; exit 1; }
# The whole argument vector is pinned: endpoint, exact sha, the completed filter and the page size.
want="repos/o/r/actions/workflows/release-gate.yml/runs?head_sha=$WANT_SHA&status=completed&per_page=100"
[ "$#" = 2 ] && [ "${2:-}" = "$want" ] || { echo "unexpected query: $*" >&2; exit 1; }
[ -z "${STUB_FAIL:-}" ] || { printf '%s\n' "${STUB_ERR:-HTTP 403: Resource not accessible by integration}" >&2; exit 1; }
printf '%s\n' "${STUB_JSON-{\"workflow_runs\":[]\}}"
FAKE
chmod +x "$STUB/gh"
export PATH="$STUB:$PATH" STUB_CALLS="$WORK/calls" WANT_SHA="$SHA"

# run <name> <want exit> [VAR=value ...]; the check's env is the three the workflow sets.
run() {
  local name="$1" want="$2"; shift 2
  : > "$WORK/summary"; : > "$WORK/calls"
  env GITHUB_REPOSITORY=o/r SHA="$SHA" REF_NAME=main GITHUB_STEP_SUMMARY="$WORK/summary" "$@" \
    bash "$CHECK" > "$WORK/out" 2>&1 && rc=0 || rc=$?
  [ "$rc" = "$want" ] || fail "$name: exit $rc, want $want"
}
r() { # r <id> <created_at> <conclusion> [sha]
  printf '{"id":%s,"created_at":"%s","conclusion":"%s","head_sha":"%s","html_url":"https://github.com/o/r/actions/runs/%s"}' \
    "$1" "$2" "$3" "${4:-$SHA}" "$1"
}
runs() { local IFS=,; printf '{"workflow_runs":[%s]}' "$*"; }

# 1. green latest run
run "green" 0 STUB_JSON="$(runs "$(r 11 2026-12-01T10:00:00Z success)")"
grep -qF 'release-gate run 11 passed' "$WORK/out" || fail "green: message"
# shellcheck disable=SC2016  # the backticks are literal expected text
grep -qF 'passed `release-gate`' "$WORK/summary" || fail "green: summary"
[ "$(grep -c '^gh api' "$WORK/calls")" = 1 ] || fail "green: want exactly one lookup"

# 2. no run at all: refuse, and say how to run the gate on this ref
run "no run" 1 REF_NAME=release/0.40.1 STUB_JSON='{"workflow_runs":[]}'
grep -qF "::error::no completed release-gate run found for $SHA" "$WORK/out" || fail "no run: message"
grep -qF 'gh workflow run release-gate.yml --ref release/0.40.1' "$WORK/out" || fail "no run: must name the command and ref"

# 3. a failed latest run refuses; so does a cancelled one
run "failure" 1 STUB_JSON="$(runs "$(r 12 2026-12-01T10:00:00Z failure)")"
grep -qF 'concluded failure' "$WORK/out" || fail "failure: message"
run "cancelled" 1 STUB_JSON="$(runs "$(r 13 2026-12-01T10:00:00Z cancelled)")"
grep -qF 'concluded cancelled' "$WORK/out" || fail "cancelled: message"

# 4. latest wins, whatever order the API lists them in
run "old green, new red" 1 STUB_JSON="$(runs "$(r 20 2026-12-01T09:00:00Z success)" "$(r 21 2026-12-01T10:00:00Z failure)")"
run "new red listed first" 1 STUB_JSON="$(runs "$(r 21 2026-12-01T10:00:00Z failure)" "$(r 20 2026-12-01T09:00:00Z success)")"
run "old red, new green" 0 STUB_JSON="$(runs "$(r 30 2026-12-01T09:00:00Z failure)" "$(r 31 2026-12-01T10:00:00Z success)")"
run "same time, higher id wins" 0 STUB_JSON="$(runs "$(r 41 2026-12-01T10:00:00Z success)" "$(r 40 2026-12-01T10:00:00Z failure)")"

# 5. a green run on another commit is not this commit's gate
run "other sha" 1 STUB_JSON="$(runs "$(r 50 2026-12-01T10:00:00Z success "$OTHER")")"

# 6. the lookup failing refuses (exit 2), with the cause and without leaking a second command
run "gh failing" 2 STUB_FAIL=1 STUB_ERR=$'HTTP 403\r\nforbidden 50%'
grep -qF 'so it is not verified: HTTP 403%0D%0Aforbidden 50%25' "$WORK/out" || fail "gh failing: cause must be escaped onto one line"
run "garbage body" 2 STUB_JSON='not json'
grep -qF 'not verified' "$WORK/out" || fail "garbage body: must say not verified"
run "empty body" 2 STUB_JSON=
grep -qF 'came back empty' "$WORK/out" || fail "empty body: message"
run "runs is not a list" 2 STUB_JSON='{"workflow_runs":{"a":1}}'
run "no workflow_runs key" 2 STUB_JSON='{"message":"Not Found"}'

# 6b. malformed runs never decide: a red run whose id smuggles a tab and the word success, and a red
# run without created_at (which would sort below an older green one), both refuse as unreadable
bad_id='{"id":"7\tsuccess","created_at":"2026-12-01T11:00:00Z","conclusion":"failure","head_sha":"'$SHA'","html_url":"u"}'
run "forged id" 2 STUB_JSON="$(runs "$(r 60 2026-12-01T09:00:00Z success)" "$bad_id")"
no_ts='{"id":61,"conclusion":"failure","head_sha":"'$SHA'","html_url":"u"}'
run "no created_at" 2 STUB_JSON="$(runs "$(r 62 2026-12-01T09:00:00Z success)" "$no_ts")"
null_c='{"id":63,"created_at":"2026-12-01T11:00:00Z","conclusion":null,"head_sha":"'$SHA'","html_url":"u"}'
run "null conclusion" 1 STUB_JSON="$(runs "$(r 64 2026-12-01T09:00:00Z success)" "$null_c")"
empty_ts='{"id":66,"created_at":"","conclusion":"failure","head_sha":"'$SHA'","html_url":"u"}'
run "empty created_at" 2 STUB_JSON="$(runs "$(r 67 2026-12-01T09:00:00Z success)" "$empty_ts")"
no_sha='{"id":68,"created_at":"2026-12-01T11:00:00Z","conclusion":"failure","html_url":"u"}'
run "no head_sha" 2 STUB_JSON="$(runs "$(r 69 2026-12-01T09:00:00Z success)" "$no_sha")"
# two JSON documents in one body: the first verdict must not win
run "two documents" 2 STUB_JSON="$(runs "$(r 70 2026-12-01T09:00:00Z success)") $(runs "$(r 71 2026-12-01T10:00:00Z failure)")"
run "whitespace body" 2 STUB_JSON='   '
# every run is validated, other shas included: an unreadable list is "not verified", never a pass
run "other sha malformed" 2 STUB_JSON="$(runs "$(r 65 2026-12-01T09:00:00Z success)" '{"id":"x","head_sha":"'$OTHER'"}')"

# 6c. well-typed but impossible values: a response containing one is unreadable (exit 2)
bad() { # bad <name> <id> <created_at> <head_sha>
  run "$1" 2 STUB_JSON="$(runs "$(r 80 2026-12-01T09:00:00Z success)" "$(r "$2" "$3" failure "$4")")"
}
bad "id zero" 0 2026-12-01T11:00:00Z "$SHA"
bad "id negative" -5 2026-12-01T11:00:00Z "$SHA"
bad "id fractional" 81.5 2026-12-01T11:00:00Z "$SHA"
bad "month zero" 82 2026-00-01T11:00:00Z "$SHA"
bad "day 30 of february" 83 2026-02-30T11:00:00Z "$SHA"
bad "hour 25" 84 2026-12-01T25:00:00Z "$SHA"
run "empty head_sha" 2 STUB_JSON="$(runs "$(r 80 2026-12-01T09:00:00Z success)" '{"id":85,"created_at":"2026-12-01T11:00:00Z","conclusion":"failure","head_sha":"","html_url":"u"}')"
bad "short head_sha" 86 2026-12-01T11:00:00Z abc123
bad "uppercase head_sha" 87 2026-12-01T11:00:00Z "${SHA^^}"
run "head_sha with trailing newline" 2 STUB_JSON="$(runs "$(r 80 2026-12-01T09:00:00Z success)" "$(r 89 2026-12-01T11:00:00Z failure "$SHA\\n")")"
run "valid summer timestamp under a non-UTC TZ" 0 TZ=America/Los_Angeles STUB_JSON="$(runs "$(r 90 2026-06-01T09:00:00Z success)")"
run "valid newer red still refuses" 1 STUB_JSON="$(runs "$(r 80 2026-12-01T09:00:00Z success)" "$(r 88 2026-12-02T00:00:00Z failure)")"

# 7. skip: passes without asking gh, warns, and writes the summary
run "skip" 0 SKIP_RELEASE_GATE_CHECK=true STUB_FAIL=1
[ ! -s "$WORK/calls" ] || fail "skip: must not call gh"
grep -qF '::warning::skip_release_gate_check is on' "$WORK/out" || fail "skip: must warn"
grep -qF 'was **not** checked' "$WORK/summary" || fail "skip: summary must say so"
run "skip=false still checks" 1 SKIP_RELEASE_GATE_CHECK=false STUB_JSON='{"workflow_runs":[]}'
run "skip unset still checks" 1 SKIP_RELEASE_GATE_CHECK= STUB_JSON='{"workflow_runs":[]}'
run "skip typo" 2 SKIP_RELEASE_GATE_CHECK=yes
[ ! -s "$WORK/calls" ] || fail "skip typo: must not call gh"

# 7b. the remediation command stays one shell command for a ref with a metacharacter
run "ref quoting" 1 REF_NAME='release/a&b' STUB_JSON='{"workflow_runs":[]}'
grep -qF -- '--ref release/a\&b' "$WORK/out" || fail "ref quoting: ref must be shell-quoted in the command"

# 8. a malformed sha never reaches the query
run "bad sha" 2 SHA='abc&per_page=1' WANT_SHA=x
[ ! -s "$WORK/calls" ] || fail "bad sha: must not call gh"

echo "OK: release-gate check"
