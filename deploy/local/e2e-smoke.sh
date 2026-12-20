#!/usr/bin/env bash
# L1 image smoke test: verify what is baked into a built Workspace image.
#
# The centerpiece is asserting "actual CLI version = Dockerfile ARG pin". In the
# unpinned days we had an incident where the npm layer hit the build cache and a
# rebuilt image still shipped stale CLIs, so this detects that mechanically right
# after a build (expected values are parsed from the Dockerfile ARGs, so bumping
# a pin needs no update to this script).
#
# Usage:
#   deploy/local/e2e-smoke.sh [image]     # default agent-fleet/workspace:dev (or WS_IMAGE)
# run-dev.sh runs this automatically right after the image build (skip with WS_SMOKE=0).
#
# How it works: the script pipes itself into the container via
# `docker run -i ... bash -s -- --inner < $0` (no script baked into the image, no
# bind mount needed). --inner is the in-container execution path; expected values
# arrive via env. The entrypoint is bypassed (no seeding or self-update — inspect
# the baked state as-is).
set -euo pipefail

# ---- inner: verification body that runs inside the container --------------
if [ "${1:-}" = "--inner" ]; then
  set +e
  fail=0
  semver() { grep -oE '[0-9]+\.[0-9]+\.[0-9]+' | head -1; }
  # check_ver <name> <expected> <cmd...>: extract semver from output, compare to expected
  check_ver() {
    local name="$1" expected="$2" out ver; shift 2
    if ! out="$("$@" 2>&1)"; then
      echo "NG  $name: command failed: $out"; fail=1; return
    fi
    ver="$(printf '%s' "$out" | semver)"
    if [ "$ver" = "$expected" ]; then
      echo "ok  $name $ver"
    else
      echo "NG  $name: actual ${ver:-?} != pin $expected (output: $out)"; fail=1
    fi
  }
  check_file() {  # check_file <f|d|x> <path>
    local mode="$1" path="$2"
    if test -"$mode" "$path"; then echo "ok  $path"; else echo "NG  $path missing"; fail=1; fi
  }

  if [ "${EXPECT_AGENT_CLIS:-1}" = "1" ]; then
    check_ver claude   "$EXPECT_CLAUDE"   claude --version
    check_ver opencode "$EXPECT_OPENCODE" opencode --version
    check_ver codex    "$EXPECT_CODEX"    codex --version
    check_ver copilot  "$EXPECT_COPILOT"  copilot --version
    # cursor の版数は日付+sha 文字列（2026.07.20-8cc9c0b）で semver でない — check_ver は
    # semver 抽出で -sha 接尾辞を落とすので、--version 出力を丸ごとピンと突き合わせる。
    cursor_out="$(cursor-agent --disable-auto-update --version 2>&1 | head -1)"
    if [ "$cursor_out" = "$EXPECT_CURSOR" ]; then echo "ok  cursor $cursor_out"
    else echo "NG  cursor: actual ${cursor_out:-?} != pin $EXPECT_CURSOR"; fail=1; fi
    # kiro is baked only under BAKE_AGENT_CLIS=1 (like cursor/agy); when the agent
    # CLIs are baked it must be present at the pinned version.
    check_ver kiro "$EXPECT_KIRO" kiro-cli --version
    # muse も BAKE_AGENT_CLIS=1 のときだけ焼かれる。⚠️ check_ver は semver 抽出なので使えない:
    # `muse --version` は `Muse Code 1.3.0 (1.3.0-R3401.1)` で、ピンは**括弧内のビルド id**
    # （cursor と同じ理由・ADR 0095 決定 8）。括弧の中身を取り出して丸ごと突き合わせる。
    muse_out="$(muse --version 2>&1 | head -1)"
    muse_got="$(printf '%s' "$muse_out" | sed -n 's/.*(\([^)]*\)).*/\1/p')"
    if [ "$muse_got" = "$EXPECT_MUSE" ]; then echo "ok  muse $muse_out"
    else echo "NG  muse: actual ${muse_got:-?} != pin $EXPECT_MUSE (from: ${muse_out:-?})"; fail=1; fi
    # agy is a BoringCrypto (FIPS) build that dies with SIGABRT at start on an x86 host
    # whose kernel withdrew RDRAND (decisions/0008), so ask it the way the Agent and the
    # entrypoint do: through the OPENSSL_ia32cap mask there, bare on arm64 and on hosts
    # with RDRAND. The mask goes on this one command; exported it would reach every probe.
    if [ "$(uname -m)" = "aarch64" ] || grep -qw rdrand /proc/cpuinfo; then
      check_ver agy "$EXPECT_AGY" agy --version
    else
      check_ver agy "$EXPECT_AGY" env OPENSSL_ia32cap='~0x4000000000000000' agy --version
    fi
  else
    # Lean distribution variant (BAKE_AGENT_CLIS=0, docs/log/35 §35.7.1-7): verify the
    # agent CLIs really are absent (= we do not redistribute proprietary CLIs).
    # Whether the pinned versions are installable is covered by the versions.json
    # all-pins check (below) and the separate P1-gate boot-install run (needs network).
    for c in claude opencode codex copilot cursor-agent agy rtk kiro-cli muse; do
      if command -v "$c" >/dev/null 2>&1; then
        echo "NG  lean: $c is baked in (expected BAKE_AGENT_CLIS=0)"; fail=1
      else
        echo "ok  lean: $c absent"
      fi
    done
  fi
  check_ver rustc    "$EXPECT_RUST"     rustc --version
  if cargo --version; then echo "ok  cargo available"; else echo "NG  cargo missing"; fail=1; fi
  if cargo fmt --version && cargo clippy --version; then
    echo "ok  rustfmt and Clippy available"
  else echo "NG  rustfmt or Clippy missing"; fail=1; fi
  for component in rust-docs rust-docs-json-preview llvm-tools-preview rust-analyzer-preview; do
    if test -e "/usr/local/lib/rustlib/manifest-$component"; then
      echo "NG  unexpected Rust component $component"; fail=1
    fi
  done
  rust_smoke="$(mktemp -d)"
  if (cd "$rust_smoke" && mkdir src &&
      printf '[package]\nname = "smoke"\nversion = "0.1.0"\nedition = "2021"\n' > Cargo.toml &&
      printf '#[test] fn smoke() { assert_eq!(2 + 2, 4); }\n' > src/lib.rs &&
      cargo generate-lockfile --offline && cargo test --locked --offline); then
    echo "ok  cargo test --locked"
  else echo "NG  cargo test --locked"; fail=1; fi
  rm -rf "$rust_smoke"
  check_ver go       "$EXPECT_GO"       /usr/local/go/bin/go version
  check_ver gh       "$EXPECT_GH"       /usr/local/libexec/gh --version
  check_ver bkt      "$EXPECT_BKT"      /usr/local/libexec/bkt --version
  check_ver glab     "$EXPECT_GLAB"     /usr/local/libexec/glab --version
  check_ver tea      "$EXPECT_TEA"      /usr/local/libexec/tea --version
  check_ver gitleaks "$EXPECT_GITLEAKS" gitleaks version
  check_ver jira     "$EXPECT_JIRA"     /usr/local/libexec/jira version
  # Both are bumped by the pin-bump PR with this check as their gate (pr-gated), so the
  # binary itself must report the pin, not just versions.json.
  check_ver awscli      "$EXPECT_AWSCLI"      aws --version
  check_ver mcp_grafana "$EXPECT_MCP_GRAFANA" mcp-grafana --version

  # Chromium is pinned down to the Debian revision, so compare the dpkg version too —
  # `chromium --version` only prints the 4-part upstream version.
  chromium_pkg="$(dpkg-query -W -f='${Version}' chromium 2>/dev/null)"
  chromium_out="$(chromium --version 2>&1)"
  chromium_upstream="${EXPECT_CHROMIUM%%-*}"
  if [ "$chromium_pkg" = "$EXPECT_CHROMIUM" ] && printf '%s' "$chromium_out" | grep -Fq "$chromium_upstream"; then
    echo "ok  chromium $chromium_pkg ($chromium_out)"
  else
    echo "NG  chromium: actual ${chromium_pkg:-?} != pin $EXPECT_CHROMIUM (output: $chromium_out)"
    fail=1
  fi

  check_file x /usr/local/bin/workspace-agent
  check_file x /usr/local/bin/entrypoint.sh
  check_file x /usr/local/bin/gh                # transparent-auth wrapper (real binary in libexec)
  check_file x /usr/local/bin/bkt               # same for the Bitbucket CLI
  check_file x /usr/local/bin/glab              # the GitLab CLI
  check_file x /usr/local/bin/tea               # the Gitea / Forgejo CLI
  check_file x /usr/local/bin/jira              # and the Jira CLI
  # The linked Go modules' licence notices travel with every Go binary we build (NOTICE): a list
  # with module rows, and every text it names present.
  for t in workspace-agent bkt tea jira gitleaks; do
    d="/usr/local/share/doc/$t/licenses"
    rows="$(awk -F'\t' '$1 !~ /^#/ && $1 != "module" && NF == 6' "$d/modules.tsv" 2>/dev/null | wc -l)"
    missing="$(awk -F'\t' '$1 !~ /^#/ && $1 != "module" { n = split($5 " " $6, f, " "); for (i = 1; i <= n; i++) if (f[i] != "-") print f[i] }' \
      "$d/modules.tsv" 2>/dev/null | sort -u | while read -r f; do [ -f "$d/texts/$f" ] || echo "$f"; done)"
    if [ "$rows" -gt 0 ] && [ -z "$missing" ]; then echo "ok  $d ($rows modules)"
    else echo "NG  $d: $rows module rows, missing texts: ${missing:-none}"; fail=1; fi
  done
  check_file f /etc/claude-code/CLAUDE.md
  check_file f /etc/tmux.conf
  check_file d /usr/local/share/agent-fleet/opencode-plugin

  command -v tmux >/dev/null && echo "ok  $(tmux -V 2>/dev/null)" \
    || { echo "NG  tmux missing"; fail=1; }
  [ "${DISABLE_AUTOUPDATER:-}" = "1" ] && echo "ok  DISABLE_AUTOUPDATER=1" \
    || { echo "NG  DISABLE_AUTOUPDATER is not 1"; fail=1; }

  # versions.json mirrors the build-time pins (source of the pin display in the
  # settings UI "tool versions"; on the lean variant, the versions boot-install /
  # on-demand install fetches). All pins must be listed regardless of the BAKE
  # knobs (docs/log/35 §35.7.1-5/-7).
  VJ=/usr/local/share/agent-fleet/versions.json
  if [ -f "$VJ" ]; then
    for pair in "claude=$EXPECT_CLAUDE" "opencode=$EXPECT_OPENCODE" "codex=$EXPECT_CODEX" "copilot=$EXPECT_COPILOT" \
                "cursor=$EXPECT_CURSOR" "kiro=$EXPECT_KIRO" "muse=$EXPECT_MUSE" \
                "agy=$EXPECT_AGY" "agy_build=$EXPECT_AGY_BUILD" "rtk=$EXPECT_RTK_VER" \
                "go=$EXPECT_GO" "rust=$EXPECT_RUST" "gh=$EXPECT_GH" "chromium=$EXPECT_CHROMIUM" \
                "chromium_cft=$EXPECT_CHROMIUM_CFT" \
                "chromium_dl=$EXPECT_CHROMIUM_DL" "noto_cjk=$EXPECT_NOTO_CJK" \
                "mcp_grafana=$EXPECT_MCP_GRAFANA" \
                "cloudwatch_mcp=$EXPECT_CLOUDWATCH_MCP" "aws_mcp_proxy=$EXPECT_AWS_MCP_PROXY" \
                "awscli=$EXPECT_AWSCLI" \
                "session_manager_plugin=$EXPECT_SMP" "gcloud=$EXPECT_GCLOUD"; do
      k="${pair%%=*}"; want="${pair#*=}"
      got="$(jq -r ".$k" "$VJ" 2>/dev/null)"
      if [ "$got" = "$want" ]; then echo "ok  versions.json $k=$got"
      else echo "NG  versions.json $k: ${got:-?} != $want"; fail=1; fi
    done
    # agy_sha256 depends on the image arch (verification value for boot-install;
    # docs/log/35 §35.4.1).
    case "$(dpkg --print-architecture)" in
      amd64) agy_sha_want="$EXPECT_AGY_SHA_X64" ;;
      arm64) agy_sha_want="$EXPECT_AGY_SHA_ARM64" ;;
      *)     agy_sha_want="" ;;
    esac
    got="$(jq -r .agy_sha256 "$VJ" 2>/dev/null)"
    if [ -n "$agy_sha_want" ] && [ "$got" = "$agy_sha_want" ]; then
      echo "ok  versions.json agy_sha256=$got"
    else
      echo "NG  versions.json agy_sha256: ${got:-?} != ${agy_sha_want:-?}"; fail=1
    fi
    # cursor_sha256 も arch 依存の焼き込み値（boot-install の検証材料）。
    case "$(dpkg --print-architecture)" in
      amd64) cursor_sha_want="$EXPECT_CURSOR_SHA_X64" ;;
      arm64) cursor_sha_want="$EXPECT_CURSOR_SHA_ARM64" ;;
      *)     cursor_sha_want="" ;;
    esac
    got="$(jq -r .cursor_sha256 "$VJ" 2>/dev/null)"
    if [ -n "$cursor_sha_want" ] && [ "$got" = "$cursor_sha_want" ]; then
      echo "ok  versions.json cursor_sha256=$got"
    else
      echo "NG  versions.json cursor_sha256: ${got:-?} != ${cursor_sha_want:-?}"; fail=1
    fi
    # kiro_sha256 も arch 依存の焼き込み値（on-demand install-kiro の検証材料）。
    # x86_64=gnu 版 sha、aarch64=musl 版 sha（install-kiro が arch でアセットを選ぶのと対）。
    case "$(dpkg --print-architecture)" in
      amd64) kiro_sha_want="$EXPECT_KIRO_SHA_X64" ;;
      arm64) kiro_sha_want="$EXPECT_KIRO_SHA_ARM64" ;;
      *)     kiro_sha_want="" ;;
    esac
    got="$(jq -r .kiro_sha256 "$VJ" 2>/dev/null)"
    if [ -n "$kiro_sha_want" ] && [ "$got" = "$kiro_sha_want" ]; then
      echo "ok  versions.json kiro_sha256=$got"
    else
      echo "NG  versions.json kiro_sha256: ${got:-?} != ${kiro_sha_want:-?}"; fail=1
    fi
    # muse_sha256 も arch 依存の焼き込み値（on-demand install-muse の検証材料）。
    # x86_linux / aarch64_linux の release manifest checksum と対（agents/muse/install.go の museAsset）。
    case "$(dpkg --print-architecture)" in
      amd64) muse_sha_want="$EXPECT_MUSE_SHA_X64" ;;
      arm64) muse_sha_want="$EXPECT_MUSE_SHA_ARM64" ;;
      *)     muse_sha_want="" ;;
    esac
    got="$(jq -r .muse_sha256 "$VJ" 2>/dev/null)"
    if [ -n "$muse_sha_want" ] && [ "$got" = "$muse_sha_want" ]; then
      echo "ok  versions.json muse_sha256=$got"
    else
      echo "NG  versions.json muse_sha256: ${got:-?} != ${muse_sha_want:-?}"; fail=1
    fi
    # gcloud_sha256 is the build arch's archive sum that install-gcloud checks (ADR 0107).
    case "$(dpkg --print-architecture)" in
      amd64) gcloud_sha_want="$EXPECT_GCLOUD_SHA_X64" ;;
      arm64) gcloud_sha_want="$EXPECT_GCLOUD_SHA_ARM64" ;;
      *)     gcloud_sha_want="" ;;
    esac
    got="$(jq -r .gcloud_sha256 "$VJ" 2>/dev/null)"
    if [ -n "$gcloud_sha_want" ] && [ "$got" = "$gcloud_sha_want" ]; then
      echo "ok  versions.json gcloud_sha256=$got"
    else
      echo "NG  versions.json gcloud_sha256: ${got:-?} != ${gcloud_sha_want:-?}"; fail=1
    fi
  else
    echo "NG  $VJ missing"; fail=1
  fi

  # rtk is baked in by default (BAKE_RTK=1). Pass EXPECT_RTK=0 only when verifying
  # an air-gapped BAKE_RTK=0 build. The lean variant (EXPECT_AGENT_CLIS=0) is
  # covered by the absence check above.
  if [ "${EXPECT_AGENT_CLIS:-1}" = "1" ]; then
    if [ "${EXPECT_RTK:-1}" = "1" ]; then
      if command -v rtk >/dev/null; then check_ver rtk "$EXPECT_RTK_VER" rtk --version
      # ⚠️ Absent WITH a reason is a pass, absent without one is not. On arm64 upstream
      # ships no runnable binary for this base image (docs/log/70 §70.9.2), and the build
      # records that instead of shipping something that cannot start — but "rtk quietly
      # stopped being baked" must still fail, so the marker is what tells them apart.
      elif [ -f /usr/local/share/agent-fleet/rtk-unavailable ]; then
        echo "ok  rtk absent: $(cat /usr/local/share/agent-fleet/rtk-unavailable)"
      else echo "NG  rtk: should always be baked in but is missing from the image"; fail=1; fi
    else
      if command -v rtk >/dev/null; then echo "ok  rtk $(rtk --version 2>/dev/null | semver) (present in image)"
      else echo "ok  rtk absent (BAKE_RTK=0 build)"; fi
    fi
  fi

  # As the default USER=dev, render a fixed Japanese page without turning the
  # persistent home into a profile. The image job checks that headless Chromium
  # itself can start, the same way BrowserManager does.
  if [ "$(id -u)" = 1000 ] && [ "$(id -un)" = dev ]; then
    echo "ok  Chromium smoke user=dev(1000)"
  else
    echo "NG  Chromium smoke user=$(id -un)($(id -u)) (want dev(1000))"; fail=1
  fi
  sandbox_mode="$(stat -c '%u:%g:%a' /usr/lib/chromium/chrome-sandbox 2>/dev/null)"
  if [ "$sandbox_mode" = "0:0:4755" ]; then
    echo "ok  Chromium setuid sandbox $sandbox_mode"
  else
    echo "NG  Chromium setuid sandbox: ${sandbox_mode:-missing} (want 0:0:4755)"; fail=1
  fi
  if grep -Eq '^NoNewPrivs:[[:space:]]+0$' /proc/self/status; then
    echo "ok  Docker runtime NoNewPrivs=0 (setuid sandbox usable)"
  else
    echo "NG  Docker runtime forbids the setuid sandbox: $(grep '^NoNewPrivs:' /proc/self/status)"; fail=1
  fi
  cap_eff="$(awk '/^CapEff:/ { print $2 }' /proc/self/status)"
  cap_bnd="$(awk '/^CapBnd:/ { print $2 }' /proc/self/status)"
  sys_admin_mask=$((1 << 21))
  if (( (16#$cap_eff & sys_admin_mask) == 0 && (16#$cap_bnd & sys_admin_mask) != 0 )); then
    echo "ok  dev lacks effective SYS_ADMIN; setuid helper's bounding set has it"
  else
    echo "NG  unexpected SYS_ADMIN capability state: CapEff=$cap_eff CapBnd=$cap_bnd"; fail=1
  fi
  unexpected_suid="$(find / -xdev -type f -perm /6000 \
    ! -path /usr/lib/chromium/chrome-sandbox -print 2>/dev/null)"
  if [ -z "$unexpected_suid" ]; then
    echo "ok  the Chromium helper is the only setuid/setgid executable"
  else
    echo "NG  setuid/setgid executables other than the Chromium helper: $unexpected_suid"; fail=1
  fi
  profile="$(mktemp -d /tmp/af-chromium-smoke.XXXXXX)"
  page="$profile/page.html"
  screenshot="$profile/page.png"
  printf '%s\n' \
    '<!doctype html><meta charset="utf-8"><style>body{font-family:sans-serif;font-size:32px}</style>' \
    '<title>Agent Fleet Chromium smoke</title><p>Agent Fleet 日本語表示 ✓</p>' > "$page"
  # ⚠️ --virtual-time-budget bounds the PAGE, not the PROCESS. A Chromium that hangs before
  # it gets that far produces no output and never returns: compose-gate run 34314963170 sat
  # in this one step for 46 minutes and died on the job's own timeout-minutes, which reads
  # as "cancelled" rather than as a failure and takes the rest of the job's evidence with
  # it. The same job passes in ~5 minutes, so bound the process too — a hang has to be a
  # fast, named NG.
  chromium_timeout=120
  chromium_rc=0
  timeout "$chromium_timeout" chromium \
    --headless=new --disable-gpu --disable-dev-shm-usage \
    --user-data-dir="$profile/data" --window-size=800,600 \
    --run-all-compositor-stages-before-draw --virtual-time-budget=1000 \
    --screenshot="$screenshot" "file://$page" >/tmp/af-chromium-smoke.log 2>&1 || chromium_rc=$?
  if [ "$chromium_rc" = 0 ] \
     && [ "$(od -An -tx1 -N8 "$screenshot" 2>/dev/null | tr -d ' \n')" = "89504e470d0a1a0a" ]; then
    echo "ok  Chromium headless Japanese-text screenshot"
  elif [ "$chromium_rc" = 124 ]; then
    # Expect this tail to be EMPTY — that is the signature of the hang, not a missing log.
    echo "NG  Chromium headless screenshot hung, killed after ${chromium_timeout}s: $(tail -20 /tmp/af-chromium-smoke.log 2>/dev/null)"
    fail=1
  else
    echo "NG  Chromium headless screenshot failed (exit $chromium_rc): $(tail -20 /tmp/af-chromium-smoke.log 2>/dev/null)"
    fail=1
  fi
  if fc-match 'sans-serif:lang=ja' | grep -Fq 'Noto Sans CJK'; then
    echo "ok  Japanese font $(fc-match 'sans-serif:lang=ja')"
  else
    echo "NG  Japanese font: $(fc-match 'sans-serif:lang=ja' 2>&1)"; fail=1
  fi
  # Exercise the product binary's pipe-CDP path with the sandbox enabled. Render two
  # animating Pages at once and confirm per-Page ACK pacing stays within the set fps.
  # Bounded for the same reason as the screenshot above. Its own deadlines are seconds
  # (15s to reach the first Page, 1250ms of pacing), so 180s only catches a launch that
  # never returns at all.
  smoke_timeout=180
  smoke_rc=0
  timeout "$smoke_timeout" workspace-agent browser-smoke >/tmp/af-browser-manager-smoke.log 2>&1 || smoke_rc=$?
  if [ "$smoke_rc" = 0 ]; then
    echo "ok  $(tail -1 /tmp/af-browser-manager-smoke.log)"
  elif [ "$smoke_rc" = 124 ]; then
    echo "NG  BrowserManager sandbox/2-Page smoke hung, killed after ${smoke_timeout}s: $(tail -30 /tmp/af-browser-manager-smoke.log 2>/dev/null)"
    fail=1
  else
    echo "NG  BrowserManager sandbox/2-Page smoke failed (exit $smoke_rc): $(tail -30 /tmp/af-browser-manager-smoke.log 2>/dev/null)"
    fail=1
  fi
  rm -rf "$profile"
  rm -f /tmp/af-chromium-smoke.log
  rm -f /tmp/af-browser-manager-smoke.log

  [ "$fail" = 0 ] && echo "== smoke OK ==" || echo "== smoke FAILED ==" >&2
  exit "$fail"
fi

# ---- outer: read expected values from the Dockerfile, then docker run -----
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
IMAGE="${1:-${WS_IMAGE:-agent-fleet/workspace:dev}}"
DOCKERFILE="$ROOT/workspace/Dockerfile"

arg_pin() {
  local v
  v="$(sed -n "s/^ARG $1=//p" "$DOCKERFILE" | head -1)"
  [ -n "$v" ] || { echo "ERROR: ARG $1 not found in $DOCKERFILE" >&2; exit 1; }
  printf '%s' "$v"
}
EXPECT_CLAUDE="$(arg_pin CLAUDE_CODE_VERSION)"
EXPECT_OPENCODE="$(arg_pin OPENCODE_VERSION)"
EXPECT_CODEX="$(arg_pin CODEX_VERSION)"
EXPECT_COPILOT="$(arg_pin COPILOT_VERSION)"
EXPECT_CURSOR="$(arg_pin CURSOR_VERSION)"
EXPECT_CURSOR_SHA_X64="$(arg_pin CURSOR_SHA256_X64)"
EXPECT_CURSOR_SHA_ARM64="$(arg_pin CURSOR_SHA256_ARM64)"
EXPECT_KIRO="$(arg_pin KIRO_VERSION)"
EXPECT_KIRO_SHA_X64="$(arg_pin KIRO_SHA256_X64)"
EXPECT_KIRO_SHA_ARM64="$(arg_pin KIRO_SHA256_ARM64)"
EXPECT_MUSE="$(arg_pin MUSE_VERSION)"
EXPECT_MUSE_SHA_X64="$(arg_pin MUSE_SHA256_X64)"
EXPECT_MUSE_SHA_ARM64="$(arg_pin MUSE_SHA256_ARM64)"
EXPECT_AGY="$(arg_pin AGY_VERSION)"
EXPECT_AGY_BUILD="$(arg_pin AGY_RELEASE_BUILD)"
EXPECT_AGY_SHA_X64="$(arg_pin AGY_SHA256_X64)"
EXPECT_AGY_SHA_ARM64="$(arg_pin AGY_SHA256_ARM64)"
# run-dev.sh can override the rtk pin with a build-arg; it passes the same value here so
# the smoke checks the rtk it asked for rather than the Dockerfile default.
EXPECT_RTK_VER="${EXPECT_RTK_VER:-$(arg_pin RTK_VERSION)}"
EXPECT_GO="$(arg_pin GO_VERSION)"
EXPECT_RUST="$(arg_pin RUST_VERSION)"
EXPECT_GH="$(arg_pin GH_VERSION)"
EXPECT_BKT="$(arg_pin BKT_VERSION)"
EXPECT_GLAB="$(arg_pin GLAB_VERSION)"
EXPECT_TEA="$(arg_pin TEA_VERSION)"
EXPECT_GITLEAKS="$(arg_pin GITLEAKS_VERSION)"
EXPECT_JIRA="$(arg_pin JIRA_CLI_VERSION)"
EXPECT_CHROMIUM="$(arg_pin CHROMIUM_VERSION)"
EXPECT_CHROMIUM_CFT="$(arg_pin CHROMIUM_CFT_VERSION)"
EXPECT_CHROMIUM_DL="$(arg_pin CHROMIUM_DL_VERSION)"
EXPECT_NOTO_CJK="$(arg_pin NOTO_CJK_VERSION)"
EXPECT_MCP_GRAFANA="$(arg_pin MCP_GRAFANA_VERSION)"
EXPECT_CLOUDWATCH_MCP="$(arg_pin CLOUDWATCH_MCP_VERSION)"
EXPECT_AWS_MCP_PROXY="$(arg_pin AWS_MCP_PROXY_VERSION)"
EXPECT_AWSCLI="$(arg_pin AWSCLI_VERSION)"
EXPECT_SMP="$(arg_pin SESSION_MANAGER_PLUGIN_VERSION)"
EXPECT_GCLOUD="$(arg_pin GCLOUD_VERSION)"
EXPECT_GCLOUD_SHA_X64="$(arg_pin GCLOUD_SHA256_X64)"
EXPECT_GCLOUD_SHA_ARM64="$(arg_pin GCLOUD_SHA256_ARM64)"
EXPECT_RTK="${EXPECT_RTK:-1}" # default = always baked in; pass 0 only to verify a BAKE_RTK=0 build
# Pass 0 when verifying a lean distribution variant image (BAKE_AGENT_CLIS=0;
# docs/log/35 §35.7.1-7 — verification switches to CLI absence + versions.json listing all pins).
EXPECT_AGENT_CLIS="${EXPECT_AGENT_CLIS:-1}"
SMOKE_MEMORY="${WS_MEMORY:-1g}"

echo "==> image smoke: $IMAGE (agent_clis=$EXPECT_AGENT_CLIS claude=$EXPECT_CLAUDE opencode=$EXPECT_OPENCODE codex=$EXPECT_CODEX copilot=$EXPECT_COPILOT cursor=$EXPECT_CURSOR agy=$EXPECT_AGY rtk_ver=$EXPECT_RTK_VER go=$EXPECT_GO gh=$EXPECT_GH chromium=$EXPECT_CHROMIUM rtk=$EXPECT_RTK)"
exec docker run --rm -i --init --network none --memory "$SMOKE_MEMORY" --cap-add=SYS_ADMIN \
  -e EXPECT_CLAUDE="$EXPECT_CLAUDE" \
  -e EXPECT_OPENCODE="$EXPECT_OPENCODE" \
  -e EXPECT_CODEX="$EXPECT_CODEX" \
  -e EXPECT_COPILOT="$EXPECT_COPILOT" \
  -e EXPECT_CURSOR="$EXPECT_CURSOR" \
  -e EXPECT_CURSOR_SHA_X64="$EXPECT_CURSOR_SHA_X64" \
  -e EXPECT_CURSOR_SHA_ARM64="$EXPECT_CURSOR_SHA_ARM64" \
  -e EXPECT_KIRO="$EXPECT_KIRO" \
  -e EXPECT_KIRO_SHA_X64="$EXPECT_KIRO_SHA_X64" \
  -e EXPECT_KIRO_SHA_ARM64="$EXPECT_KIRO_SHA_ARM64" \
  -e EXPECT_MUSE="$EXPECT_MUSE" \
  -e EXPECT_MUSE_SHA_X64="$EXPECT_MUSE_SHA_X64" \
  -e EXPECT_MUSE_SHA_ARM64="$EXPECT_MUSE_SHA_ARM64" \
  -e EXPECT_AGY="$EXPECT_AGY" \
  -e EXPECT_AGY_BUILD="$EXPECT_AGY_BUILD" \
  -e EXPECT_AGY_SHA_X64="$EXPECT_AGY_SHA_X64" \
  -e EXPECT_AGY_SHA_ARM64="$EXPECT_AGY_SHA_ARM64" \
  -e EXPECT_RTK_VER="$EXPECT_RTK_VER" \
  -e EXPECT_GO="$EXPECT_GO" \
  -e EXPECT_RUST="$EXPECT_RUST" \
  -e EXPECT_GH="$EXPECT_GH" \
  -e EXPECT_BKT="$EXPECT_BKT" \
  -e EXPECT_GLAB="$EXPECT_GLAB" \
  -e EXPECT_TEA="$EXPECT_TEA" \
  -e EXPECT_GITLEAKS="$EXPECT_GITLEAKS" \
  -e EXPECT_JIRA="$EXPECT_JIRA" \
  -e EXPECT_CHROMIUM="$EXPECT_CHROMIUM" \
  -e EXPECT_CHROMIUM_CFT="$EXPECT_CHROMIUM_CFT" \
  -e EXPECT_CHROMIUM_DL="$EXPECT_CHROMIUM_DL" \
  -e EXPECT_NOTO_CJK="$EXPECT_NOTO_CJK" \
  -e EXPECT_MCP_GRAFANA="$EXPECT_MCP_GRAFANA" \
  -e EXPECT_CLOUDWATCH_MCP="$EXPECT_CLOUDWATCH_MCP" \
  -e EXPECT_AWS_MCP_PROXY="$EXPECT_AWS_MCP_PROXY" \
  -e EXPECT_AWSCLI="$EXPECT_AWSCLI" \
  -e EXPECT_SMP="$EXPECT_SMP" \
  -e EXPECT_GCLOUD="$EXPECT_GCLOUD" \
  -e EXPECT_GCLOUD_SHA_X64="$EXPECT_GCLOUD_SHA_X64" \
  -e EXPECT_GCLOUD_SHA_ARM64="$EXPECT_GCLOUD_SHA_ARM64" \
  -e EXPECT_RTK="$EXPECT_RTK" \
  -e EXPECT_AGENT_CLIS="$EXPECT_AGENT_CLIS" \
  --entrypoint /bin/bash "$IMAGE" -s -- --inner < "${BASH_SOURCE[0]}"
