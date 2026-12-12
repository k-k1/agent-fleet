#!/usr/bin/env bash
# Run as the Workspace user inside an image with a fresh writable home.
set -euo pipefail
[ "$(id -u)" -ne 0 ]
[ ! -e "$HOME/.cargo" ] && [ ! -e "$HOME/.rustup" ]
test "$(rustc --version | cut -d' ' -f2)" = 1.100.1
test "$(bash -l -c 'rustc --version' | cut -d' ' -f2)" = 1.100.1
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/src"
printf '[package]\nname = "rust-smoke"\nversion = "0.1.0"\nedition = "2021"\n' > "$work/Cargo.toml"
printf '#[test]\nfn works() { assert_eq!(2 + 2, 4); }\n' > "$work/src/lib.rs"
cd "$work"
cargo generate-lockfile --offline
cargo test --locked --offline
curl -fsSL --retry 5 --retry-delay 2 --retry-all-errors https://sh.rustup.rs -o "$work/rustup-init.sh"
sh "$work/rustup-init.sh" -y --no-modify-path --default-toolchain none
test "$(command -v rustup)" = "$HOME/.cargo/bin/rustup"
rustup toolchain link system /usr/local
rustup default system
test "$(rustc --version | cut -d' ' -f2)" = 1.100.1
cargo test --locked --offline
printf '[toolchain]\nchannel = "1.99.0"\nprofile = "minimal"\n' > rust-toolchain.toml
test "$(rustc --version | cut -d' ' -f2)" = 1.99.0
test "$(bash -l -c 'rustc --version' | cut -d' ' -f2)" = 1.99.0
cargo test --locked --offline
