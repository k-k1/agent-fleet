#!/usr/bin/env bash
# Run inside the ECS variant as the Workspace user with a fresh home.
set -euo pipefail

test "$(id -u)" -ne 0
for bin in go rustc cargo; do
  if command -v "$bin"; then
    echo "Unexpected bundled toolchain command: $bin" >&2
    exit 1
  fi
done

work="$(mktemp -d)"
agent_pid=""
cleanup() {
  if [ -n "$agent_pid" ]; then
    kill "$agent_pid" 2>/dev/null || true
    wait "$agent_pid" 2>/dev/null || true
  fi
  rm -rf "$work"
}
trap cleanup EXIT
export AGENT_ADDR=127.0.0.1:7700
export AF_TMUX_SOCKET=language-install-smoke
export AGENT_TOKEN
AGENT_TOKEN="$(head -c 24 /dev/urandom | base64)"
workspace-agent > "$work/agent.log" 2>&1 &
agent_pid=$!
api() {
  curl -fsS --max-time 20 -H "Authorization: Bearer $AGENT_TOKEN" \
    -H 'Content-Type: application/json' "$@"
}
base="http://$AGENT_ADDR"
ready=0
for _ in $(seq 1 60); do
  if api "$base/healthz" >/dev/null 2>&1; then ready=1; break; fi
  sleep 1
done
if [ "$ready" != 1 ]; then cat "$work/agent.log" >&2; exit 1; fi

pins=/usr/local/share/agent-fleet/versions.json
go_version="$(jq -er .go "$pins")"
rust_version="$(jq -er .rust "$pins")"
api "$base/env/toolchains" | jq -e '.go_baked == false and .rust_baked == false and .rust_ready == false'

install() {
  local language="$1" version="$2" status
  local route="$base/env/language-install/$language"
  api -X POST -d "$(jq -nc --arg version "$version" '{version:$version}')" "$route" \
    | jq -e '.state == "installing"'
  for _ in $(seq 1 180); do
    status="$(api "$route")"
    case "$(jq -er .state <<<"$status")" in
      done) return ;;
      error) jq -r .error <<<"$status" >&2; return 1 ;;
    esac
    sleep 2
  done
  cat "$work/agent.log" >&2
  return 1
}

api -X PUT -d "$(jq -nc --arg go "$go_version" '{go:$go}')" "$base/env/toolchains" \
  | jq -e '.go_ready == false'
install go "$go_version"
api "$base/env/toolchains" | jq -e '.go_ready == true and .rust_ready == false'
test ! -e "$HOME/.rustup"
install rust "$rust_version"
api "$base/env/toolchains" | jq -e '.go_ready == true and .rust_ready == true'

# A login shell can reset PATH, so exercise the selected Go root inside the new session.
mkdir -p "$work/src"
printf '[package]\nname = "language-smoke"\nversion = "0.1.0"\nedition = "2021"\n' > "$work/Cargo.toml"
printf '#[test]\nfn works() { assert_eq!(2 + 2, 4); }\n' > "$work/src/lib.rs"
printf 'package main\nimport "fmt"\nfunc main() { fmt.Println("go smoke passed") }\n' > "$work/main.go"
cat > "$work/check.sh" <<'EOF'
set -euo pipefail
cd "$(dirname "$0")"
go version
bash -lc 'go version'
go run main.go
rustc --version
cargo generate-lockfile --offline
cargo test --locked --offline
cargo fmt --version
cargo clippy --version
touch done
EOF
session="$(api -X POST -d '{"kind":"shell","title":"Language toolchains smoke"}' "$base/sessions" | jq -er .name)"
tmux -L "$AF_TMUX_SOCKET" send-keys -t "claude_$session" -l "bash '$work/check.sh' > '$work/check.log' 2>&1"
tmux -L "$AF_TMUX_SOCKET" send-keys -t "claude_$session" Enter
for _ in $(seq 1 90); do
  if [ -f "$work/done" ]; then break; fi
  sleep 1
done
cat "$work/check.log"
test -f "$work/done"
test "$(grep -Fc "go version go$go_version " "$work/check.log")" = 2
grep -Fx 'go smoke passed' "$work/check.log"
grep -F "rustc $rust_version " "$work/check.log"

cd "$work"
printf '[toolchain]\nchannel = "1.99.0"\nprofile = "minimal"\n' > rust-toolchain.toml
test "$(rustc --version | cut -d' ' -f2)" = 1.99.0
cargo test --locked --offline --target-dir "$work/project-target"
