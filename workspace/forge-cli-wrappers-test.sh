#!/usr/bin/env bash
# Behaviour of workspace/glab-auth-wrapper.sh and workspace/tea-auth-wrapper.sh against a stub
# `workspace-agent` (forge-cred) and stub CLIs that record what they were started with.
#
#   workspace/forge-cli-wrappers-test.sh
#
# Tokens below are fake. What matters: which environment the real binary receives, which
# repository the wrapper asked about, that the token never shows up in argv or in the wrapper's
# own output, and that the member's own setup and every helper failure leave the CLI untouched.
set -u

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
T="$(mktemp -d)"
trap 'rm -rf "$T"' EXIT
mkdir "$T/bin" "$T/home"

# forge-cred answers $T/agent.out verbatim (or fails when it is absent) and logs its argv.
cat >"$T/bin/workspace-agent" <<'STUB'
#!/bin/sh
set +x
for a in "$@"; do printf '%s|' "$a"; done >>"$STUB_DIR/agent.calls"
echo >>"$STUB_DIR/agent.calls"
[ "$1" = forge-cred ] || exit 2
[ -f "$STUB_DIR/agent.out" ] || exit 1
cat "$STUB_DIR/agent.out"
STUB
cat >"$T/bin/cli-real" <<'STUB'
#!/bin/sh
set +x
{
  for v in GITLAB_TOKEN GITLAB_HOST GLAB_CONFIG_DIR GITEA_TOKEN GITEA_INSTANCE_URL GITEA_INSTANCE_INSECURE SSL_CERT_FILE; do
    eval "echo \"$v=\${$v-<unset>}\""
  done
  for a in "$@"; do echo "ARG=$a"; done
} >"$STUB_DIR/cli.seen"
exit "${STUB_EXIT:-0}"
STUB
chmod +x "$T/bin/"*

fails=0
fail() { echo "FAIL: $*" >&2; fails=$((fails + 1)); }

# run <wrapper> <env assignments…> -- <args…>
run() {
  local w="$1" envs=()
  shift
  while [ "$1" != -- ]; do envs+=("$1"); shift; done
  shift
  rm -f "$T/cli.seen" "$T/agent.calls"
  env -i PATH="$T/bin:/usr/bin:/bin" HOME="$T/home" STUB_DIR="$T" \
    AF_GLAB_REAL="$T/bin/cli-real" AF_TEA_REAL="$T/bin/cli-real" \
    "${envs[@]}" bash "$HERE/$w-auth-wrapper.sh" "$@" >"$T/out" 2>"$T/err"
  rc=$?
}
expect() { # expect <label> <var> <want>
  local got
  got="$(sed -n "s/^$2=//p" "$T/cli.seen" 2>/dev/null)"
  [ "$got" = "$3" ] || fail "$1: $2 = '$got', want '$3'"
}
asked() { # asked <label> <want argv, | separated>
  local got
  got="$(cat "$T/agent.calls" 2>/dev/null)"
  [ "$got" = "$2" ] || fail "$1: forge-cred asked '$got', want '$2'"
}
no_leak() {
  if grep -q "^ARG=.*$2" "$T/cli.seen" 2>/dev/null; then fail "$1: secret in argv"; fi
  if grep -q "$2" "$T/out" "$T/err" 2>/dev/null; then fail "$1: secret in wrapper output"; fi
}
answer() { printf 'host=%s\nbase=%s\ntoken=%s\nca_file=%s\nconfig_dir=%s\n' "$@" >"$T/agent.out"; }
reset() { rm -f "$T/agent.out"; }

# --- glab -------------------------------------------------------------------

# 1. A connected GitLab at the root of its host: token and host, nothing else.
reset; answer git.example https://git.example fake-gl-tok "" /state/forge-glab/git
run glab -- mr list --label "needs review"
expect glab-root GITLAB_TOKEN fake-gl-tok
expect glab-root GITLAB_HOST git.example
expect glab-root GLAB_CONFIG_DIR /state/forge-glab/git
expect glab-root SSL_CERT_FILE '<unset>'
asked glab-root 'forge-cred|glab|'
grep -q '^ARG=needs review$' "$T/cli.seen" || fail "glab-root: argument with a space was split"
no_leak glab-root fake-gl-tok

# 2. A sub-path GitLab with a private CA: config dir and bundle too.
reset; answer sub.example:8443 https://sub.example:8443/forge fake-gl-sub /state/ca.bundle.pem /state/forge-glab/sub
run glab -- api version
expect glab-sub GLAB_CONFIG_DIR /state/forge-glab/sub
expect glab-sub SSL_CERT_FILE /state/ca.bundle.pem
expect glab-sub GITLAB_HOST sub.example:8443

# 2b. No config dir in the answer: glab would trust the member's config hosts, so nothing.
reset; answer git.example https://git.example fake-gl-tok "" ""
run glab -- mr list
expect glab-nocfg GITLAB_TOKEN '<unset>'

# 3. -R in each spelling reaches forge-cred.
for form in "-R|sub.example:8443/forge/g/p" "--repo|sub.example:8443/forge/g/p" "--repo=sub.example:8443/forge/g/p" "-Rsub.example:8443/forge/g/p" "-R=sub.example:8443/forge/g/p"; do
  reset; answer git.example https://git.example fake-gl-tok "" /state/forge-glab/git
  IFS='|' read -r -a a <<<"$form"
  run glab -- mr list "${a[@]}"
  asked "glab $form" 'forge-cred|glab|--repo|sub.example:8443/forge/g/p|'
done

# 4. The member's own setup, glab auth / config and --version: nothing asked, nothing injected.
for e in GITLAB_TOKEN=mine GITLAB_ACCESS_TOKEN=mine OAUTH_TOKEN=mine GITLAB_HOST=h GITLAB_URI=h GL_HOST=h GITLAB_URL=h \
  GLAB_CONFIG_DIR=/mine GITLAB_REPO=h/g/p GITLAB_HEAD_REPO=h/g/p GITLAB_API_HOST=h GITLAB_SUBFOLDER=s \
  GLAB_API_PROTOCOL=http API_PROTOCOL=http GLAB_SKIP_TLS_VERIFY=true SKIP_TLS_VERIFY=true \
  GLAB_ENABLE_CI_AUTOLOGIN=true GLAB_IS_OAUTH2=true GLAB_USE_KEYRING=true USE_KEYRING=true \
  GLAB_CA_CERT=/c CA_CERT=/c GLAB_CLIENT_CERT=/c CLIENT_CERT=/c GLAB_CLIENT_KEY=/k CLIENT_KEY=/k; do
  reset; answer git.example https://git.example fake-gl-tok "" /state/forge-glab/git
  run glab "$e" -- mr list
  [ ! -f "$T/agent.calls" ] || fail "glab $e: forge-cred asked"
  [ "$(sed -n 's/^GITLAB_TOKEN=//p' "$T/cli.seen")" != fake-gl-tok ] || fail "glab $e: token injected"
done
for args in "auth login" "config set editor vim" "--version" "version" \
  "api https://other.example/api/v4/user" "api --hostname other.example user" \
  "api --hostname=other.example user" "api projects --paginate -X GET http://git.example/x" \
  "api :u --placeholder u=https://other.example/x" "api :u --placeholder=u=https:x" "alias list" \
  "api :fullpath//other.example/x" "api projects/:repo" "api group/:namespace/:repo" "api x/:branch" \
  "api users/:username" "api groups/:group"; do
  reset; answer git.example https://git.example fake-gl-tok "" /state/forge-glab/git
  # shellcheck disable=SC2086 # split on purpose
  run glab -- $args
  [ ! -f "$T/agent.calls" ] || fail "glab $args: forge-cred asked"
  expect "glab $args" GITLAB_TOKEN '<unset>'
done

# 5. forge-cred answers nothing, or fails: glab runs untouched and keeps its exit status.
reset
run glab STUB_EXIT=7 -- mr list
[ "$rc" = 7 ] || fail "glab nothing: exit status $rc, want 7"
expect glab-nothing GITLAB_TOKEN '<unset>'
expect glab-nothing GITLAB_HOST '<unset>'
reset; printf 'host=git.example\ntoken=\n' >"$T/agent.out"
run glab -- mr list
expect glab-empty GITLAB_HOST '<unset>'

# 5b. A `--` anywhere is left alone: which level's flags it ends is not this wrapper's to guess.
for args in "api -- https://other.example/x" "-- api https://other.example/x" "mr -- list"; do
  reset; answer git.example https://git.example fake-gl-tok "" /state/forge-glab/git
  # shellcheck disable=SC2086 # split on purpose
  run glab -- $args
  [ ! -f "$T/agent.calls" ] || fail "glab $args: forge-cred asked"
  expect "glab $args" GITLAB_TOKEN '<unset>'
done
reset; answer git.example https://git.example fake-gl-tok "" /state/forge-glab/git
run glab -- api projects/1
expect glab-api-path GITLAB_TOKEN fake-gl-tok
reset; answer git.example https://git.example fake-gl-tok "" /state/forge-glab/git
run glab -- api projects/:id/merge_requests
expect glab-api-id GITLAB_TOKEN fake-gl-tok

# 6. An inherited xtrace never echoes the token, and the injection still happens.
reset; answer git.example https://git.example fake-gl-tok "" /state/forge-glab/git
run glab SHELLOPTS=xtrace -- mr list
expect glab-xtrace GITLAB_TOKEN fake-gl-tok
no_leak glab-xtrace fake-gl-tok

# --- tea --------------------------------------------------------------------

# 7. A connected Gitea: its base URL and token as tea's environment login.
reset; answer tea.example https://tea.example/tea fake-gt-tok /state/tea.bundle.pem ""
run tea GITEA_INSTANCE_INSECURE=true -- pr list
expect tea GITEA_INSTANCE_URL https://tea.example/tea
expect tea GITEA_TOKEN fake-gt-tok
expect tea SSL_CERT_FILE /state/tea.bundle.pem
expect tea GITEA_INSTANCE_INSECURE '<unset>'
asked tea 'forge-cred|tea|'
no_leak tea fake-gt-tok

# 7b. xtrace on tea too.
reset; answer tea.example https://tea.example/tea fake-gt-tok "" ""
run tea SHELLOPTS=xtrace -- pr list
expect tea-xtrace GITEA_TOKEN fake-gt-tok
no_leak tea-xtrace fake-gt-tok

# 8. --remote and --repo reach forge-cred.
reset; answer tea.example https://tea.example/tea fake-gt-tok "" ""
run tea -- pr list -R up --repo=/work/demo
asked tea-flags 'forge-cred|tea|--repo|/work/demo|--remote|up|'
reset; answer tea.example https://tea.example/tea fake-gt-tok "" ""
run tea -- pr list --remote=up -r own/demo
asked tea-flags2 'forge-cred|tea|--repo|own/demo|--remote|up|'
reset; answer tea.example https://tea.example/tea fake-gt-tok "" ""
run tea -- pr list -R=up -r=/work/demo
asked tea-flags3 'forge-cred|tea|--repo|/work/demo|--remote|up|'
for args in "-- api https://other.example/x" "pr -- checkout 3" "api /x -- --remote y" "pr list -- --debug"; do
  reset; answer tea.example https://tea.example/tea fake-gt-tok "" ""
  # shellcheck disable=SC2086 # split on purpose
  run tea -- $args
  [ ! -f "$T/agent.calls" ] || fail "tea $args: forge-cred asked"
  expect "tea $args" GITEA_TOKEN '<unset>'
done
reset; answer tea.example https://tea.example/tea fake-gt-tok "" ""
run tea -- api /repos/own/demo
expect tea-api-path GITEA_TOKEN fake-gt-tok
reset; answer tea.example https://tea.example/tea fake-gt-tok "" ""
run tea -- api "/repos/{owner}/{repo}/pulls"
expect tea-api-placeholders GITEA_TOKEN fake-gt-tok

# 8b. urfave/cli trims every argument before reading it: so does the scan, one argv element each.
# The wrapper runs under each locale (run's env -i would drop one set outside), since bash's
# pattern matching reads multibyte characters differently in each.
for loc in C C.UTF-8 POSIX; do
  for odd in " --debug" "--debug " " -- " "	--vvv" " --login=mine" " checkout" "clean " " api" \
    $'\xc2\xa0--debug' $'--debug\xe3\x80\x80' $'\xe2\x80\x83--\xc2\x85' $'\xe2\x80\xa8checkout'; do
    reset; answer tea.example https://tea.example/tea fake-gt-tok "" ""
    case "$odd" in
      *api*) run tea "LC_ALL=$loc" -- "$odd" https://other.example/x ;;
      *) run tea "LC_ALL=$loc" -- pr list "$odd" ;;
    esac
    [ ! -f "$T/agent.calls" ] || fail "tea [$odd] $loc: forge-cred asked"
    expect "tea [$odd] $loc" GITEA_TOKEN '<unset>'
  done
  # Control: a plain call under the same locale still gets the token.
  reset; answer tea.example https://tea.example/tea fake-gt-tok "" ""
  run tea "LC_ALL=$loc" -- pr list
  expect "tea $loc" GITEA_TOKEN fake-gt-tok
done
reset; answer tea.example https://tea.example/tea fake-gt-tok "" ""
run tea -- pr list " --remote" up
asked tea-trimmed-flag 'forge-cred|tea|--remote|up|'
# A value given as the next argument is urfave/cli's as it is: never trimmed on its way to
# forge-cred, and tea gets every argument unchanged.
reset; answer tea.example https://tea.example/tea fake-gt-tok "" ""
run tea -- pr list --repo "/work/demo " -R $'up\xc2\xa0'
asked tea-raw-values $'forge-cred|tea|--repo|/work/demo |--remote|up\xc2\xa0|'
[ "$(sed -n 's/^ARG=//p' "$T/cli.seen")" = "$(printf '%s\n' pr list --repo "/work/demo " -R $'up\xc2\xa0')" ] \
  || fail "tea argv changed: $(sed -n 's/^ARG=//p' "$T/cli.seen")"
reset; answer tea.example https://tea.example/tea fake-gt-tok "" ""
run tea -- pr list $'\xc2\xa0--remote\xc2\xa0' up
grep -qx $'ARG=\xc2\xa0--remote\xc2\xa0' "$T/cli.seen" || fail "tea: a trimmed flag reached tea trimmed"

# 9. The member's own setup and tea login: nothing asked, nothing injected.
for e in GITEA_TOKEN=mine GITEA_INSTANCE_URL=https://mine.example; do
  reset; answer tea.example https://tea.example/tea fake-gt-tok "" ""
  run tea "$e" -- pr list
  [ ! -f "$T/agent.calls" ] || fail "tea $e: forge-cred asked"
done
for args in "pr list --login mine" "pr list -l mine" "pr list --login=mine" "pr list -l=mine" "login add" "logins list" "logout x" "--version" \
  "clone own/demo" "C own/demo" "pr checkout 3" "pulls co 3" "pr clean" "pr create --agit --title t" \
  "pr list --debug" "pr list -vvv" "--vvv pr list" \
  "api https://tea.example/tea/api/v1/user" "api http://tea.example/api/v1/user" \
  "api /repos/{owner}/{repo} --repo http:/x" "api -r=o/r /repos/{owner}/{repo}" \
  "api {owner}" "api h{repo}//other.example/x" "api repos/{owner}/{repo}" "api x{branch}"; do
  reset; answer tea.example https://tea.example/tea fake-gt-tok "" ""
  # shellcheck disable=SC2086 # split on purpose
  run tea -- $args
  [ ! -f "$T/agent.calls" ] || fail "tea $args: forge-cred asked"
  expect "tea $args" GITEA_TOKEN '<unset>'
done

# 10. forge-cred answers nothing: tea runs untouched with its own exit status.
reset
run tea STUB_EXIT=5 -- pr list
[ "$rc" = 5 ] || fail "tea nothing: exit status $rc, want 5"
expect tea-nothing GITEA_INSTANCE_URL '<unset>'

if [ "$fails" -gt 0 ]; then
  echo "forge-cli-wrappers-test: $fails failure(s)" >&2
  exit 1
fi
echo "forge-cli-wrappers-test: ok"
