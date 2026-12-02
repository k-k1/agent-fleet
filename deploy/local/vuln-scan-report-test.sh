#!/usr/bin/env bash
# vuln-scan-report.py (scanner JSON -> verdict + issue body) and vuln-scan-issue.sh
# (open / update / close ONE issue) against fixtures and a fake `gh`.
#
#   deploy/local/vuln-scan-report-test.sh
#
# The scan runs weekly against live registries, so the first feedback on a wrong verdict
# would be a missing alert or a closed issue that should have stayed open. The cases that
# matter: an unreadable scanner file is an error, never "clean" (case 5-6), and a re-scan
# with the same findings changes nothing on the issue (case 9). Cases G* cover release-gate's
# verdict against deploy/release/vuln-accepted.tsv: accepted, new and expired findings, and a
# list it cannot read.
set -euo pipefail
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
FX="$HERE/testdata/vuln-scan"
REPORT="$HERE/vuln-scan-report.py"
ISSUE="$HERE/vuln-scan-issue.sh"
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

fail() { echo "NG: $1"; [ -f "$WORK/out" ] && { echo "--- out ---"; cat "$WORK/out"; }; [ -f "$WORK/err" ] && { echo "--- err ---"; cat "$WORK/err"; }; exit 1; }
report() { rc=0; python3 -I "$REPORT" --release 9.9.9 --out "$WORK/body.md" "$@" > "$WORK/out" 2> "$WORK/err" || rc=$?; }
has() { grep -qF -- "$1" "$WORK/body.md" || fail "body lacks: $1"; }
hasnt() { ! grep -qF -- "$1" "$WORK/body.md" || fail "body must not contain: $1"; }

# 1. Trivy: only HIGH/CRITICAL with a fixed version; OS packages rebuild; Go stdlib (pinned GO_VERSION) and a baked tool's findings bump.
report --trivy "image=$FX/trivy-findings.json" --pinned-dockerfile "$FX/Dockerfile.pins"
[ "$rc" = 0 ] || fail "1: rc=$rc"
[ "$(cat "$WORK/out")" = "fixable=5" ] || fail "1: expected fixable=5"
# A package the Dockerfile pins is not cured by a rebuild: bump, not rebuild.
grep -F "CVE-2099-0007" "$WORK/body.md" | grep -qF "| bump |" || fail "1: pinned chromium should be bump"
grep -F "CVE-2099-0002" "$WORK/body.md" | grep -qF "| rebuild |" || fail "1: unpinned OS package should be rebuild"
has "CVE-2099-0001"; has "CVE-2099-0002"
hasnt "CVE-2099-0003"   # no fix available
hasnt "CVE-2099-0004"   # MEDIUM
grep -F "CVE-2099-0005" "$WORK/body.md" | grep -qF "| bump |" || fail "1: own-binary stdlib should be bump (GO_VERSION is pinned)"
grep -F "CVE-2099-0006" "$WORK/body.md" | grep -qF "| bump |" || fail "1: third-party tool stdlib should be bump"
has "**2** can be cured by rebuilding with current Debian archive fixes or a refreshed base image"

# 2. Table cells cannot be broken by scanner text (the title is not rendered at all).
hasnt "a | b"

# 3. govulncheck: fixed findings only, de-duplicated, CVE alias shown, stdlib = bump.
report --govulncheck "bin=$FX/govuln-findings.json"
[ "$rc" = 0 ] && [ "$(cat "$WORK/out")" = "fixable=2" ] || fail "3: expected fixable=2"
has "GO-2099-0001 (CVE-2099-1001)"; hasnt "GO-2099-0003"
grep -F "GO-2099-0002" "$WORK/body.md" | grep -qF "| bump |" || fail "3: stdlib should be bump (GO_VERSION is pinned)"

# 4. Clean inputs: fixable=0, and the body says so.
report --trivy "image=$FX/trivy-clean.json" --govulncheck "bin=$FX/govuln-clean.json"
[ "$rc" = 0 ] && [ "$(cat "$WORK/out")" = "fixable=0" ] || fail "4: expected fixable=0"
has "No fixable HIGH/CRITICAL findings."

# 5. A missing file, an empty file and a file that is not the scanner's output are errors.
report --trivy "image=$WORK/nope.json";                          [ "$rc" = 2 ] || fail "5a: missing file, rc=$rc"
: > "$WORK/empty.json"
report --trivy "image=$WORK/empty.json";                         [ "$rc" = 2 ] || fail "5b: empty file, rc=$rc"
echo '{"Results":[]}' > "$WORK/noschema.json"
report --trivy "image=$WORK/noschema.json";                      [ "$rc" = 2 ] || fail "5c: no SchemaVersion, rc=$rc"
echo 'curl: (22) 404' > "$WORK/junk.json"
report --govulncheck "bin=$WORK/junk.json";                      [ "$rc" = 2 ] || fail "5d: junk, rc=$rc"

# 6. One bad input among good ones still fails the whole report (no partial "clean").
report --trivy "image=$FX/trivy-clean.json" --govulncheck "bin=$WORK/empty.json"
[ "$rc" = 2 ] || fail "6: rc=$rc"

# 6b. A scan that inspected nothing is not clean: Trivy without an OS / os-pkgs result,
# govulncheck with only config/progress or a non-binary config.
echo '{"SchemaVersion":2,"ArtifactName":"x"}' > "$WORK/noos.json"
report --trivy "image=$WORK/noos.json";                          [ "$rc" = 2 ] || fail "6b: Trivy without OS, rc=$rc"
echo '{"SchemaVersion":2,"Metadata":{"OS":{"Family":"debian"}},"Results":[{"Class":"lang-pkgs","Target":"t"}]}' > "$WORK/noospkgs.json"
report --trivy "image=$WORK/noospkgs.json";                      [ "$rc" = 2 ] || fail "6c: Trivy without os-pkgs, rc=$rc"
head -2 "$FX/govuln-clean.json" > "$WORK/cfgonly.json"
report --govulncheck "bin=$WORK/cfgonly.json";                   [ "$rc" = 2 ] || fail "6d: config-only stream, rc=$rc"
sed 's/"scan_mode":"binary"/"scan_mode":"source"/' "$FX/govuln-clean.json" > "$WORK/src.json"
report --govulncheck "bin=$WORK/src.json";                       [ "$rc" = 2 ] || fail "6e: source-mode output, rc=$rc"

# 6f. The body stays under GitHub's 65536-character limit with 5 targets of long values,
# and the count is the full count, not the shown one.
python3 -I - "$WORK" <<'P'
import json, sys
w = sys.argv[1]
vulns = [{"VulnerabilityID": "CVE-2099-%05d" % i, "PkgName": "p" * 130, "InstalledVersion": "v" * 130,
          "FixedVersion": ", ".join("1.%d.%d" % (i, j) for j in range(15)), "Severity": "HIGH"} for i in range(60)]
doc = {"SchemaVersion": 2, "Metadata": {"OS": {"Family": "debian"}},
       "Results": [{"Target": "t" * 130, "Class": "lang-pkgs", "Vulnerabilities": vulns},
                   {"Target": "debian", "Class": "os-pkgs", "Vulnerabilities": vulns}]}
json.dump(doc, open(w + "/big.json", "w"))
P
report --trivy "a=$WORK/big.json" --trivy "b=$WORK/big.json" --trivy "c=$WORK/big.json" --trivy "d=$WORK/big.json" --trivy "e=$WORK/big.json"
[ "$rc" = 0 ] && [ "$(cat "$WORK/out")" = "fixable=600" ] || fail "6f: expected fixable=600, rc=$rc"
[ "$(wc -m < "$WORK/body.md")" -lt 60000 ] || fail "6f: body is $(wc -m < "$WORK/body.md") chars"
has "**600** fixable"; has "more (see the workflow run"

# 7. The body is deterministic: same input, same bytes.
report --trivy "image=$FX/trivy-findings.json"; cp "$WORK/body.md" "$WORK/body1.md"
report --trivy "image=$FX/trivy-findings.json"
cmp -s "$WORK/body.md" "$WORK/body1.md" || fail "7: body differs between runs"

# 7b. Two architectures of one target merge into ONE section: a finding present in both is
# one row (counted once) naming both, a finding of one architecture names only it, and a
# label without @arch keeps working. The same file twice must not double the count.
sed 's/CVE-2099-0002/CVE-2099-0102/' "$FX/trivy-findings.json" > "$WORK/trivy-arm.json"
report --trivy "image@amd64=$FX/trivy-findings.json" --trivy "image@arm64=$WORK/trivy-arm.json"
[ "$rc" = 0 ] || fail "7b: rc=$rc"
[ "$(cat "$WORK/out")" = "fixable=6" ] || fail "7b: expected fixable=6 (5 shared + 1 per-arch twin of 0002), got $(cat "$WORK/out")"
[ "$(grep -c '^### ' "$WORK/body.md")" = 1 ] || fail "7b: one section per target, not per architecture"
has "### image (amd64, arm64)"
grep -F "CVE-2099-0001" "$WORK/body.md" | grep -qF "| amd64, arm64 |" || fail "7b: shared finding should name both architectures"
grep -F "CVE-2099-0002" "$WORK/body.md" | grep -qF "| amd64 |" || fail "7b: amd64-only finding"
grep -F "CVE-2099-0102" "$WORK/body.md" | grep -qF "| arm64 |" || fail "7b: arm64-only finding"
report --trivy "image@amd64=$FX/trivy-findings.json" --trivy "image@arm64=$FX/trivy-findings.json"
[ "$(cat "$WORK/out")" = "fixable=5" ] || fail "7b: identical findings on both architectures count once"
# An unreadable arm64 file still fails the whole report.
report --trivy "image@amd64=$FX/trivy-findings.json" --trivy "image@arm64=$WORK/empty.json"
[ "$rc" = 2 ] || fail "7c: bad arm64 input must be an error, rc=$rc"
# govulncheck merges the same way (the binary is the same code; findings repeat per arch).
report --govulncheck "bin@amd64=$FX/govuln-findings.json" --govulncheck "bin@arm64=$FX/govuln-findings.json"
[ "$(cat "$WORK/out")" = "fixable=2" ] || fail "7d: govulncheck findings merge across architectures"

# 7e. The rootfs a native package points at may live in an EARLIER release (publish-dist.sh
# --rootfs-json reuse); the package's reference decides, and only this repo's asset is accepted.
REF="$HERE/vuln-scan-rootfs-ref.py"
SHA=$(printf 'a%.0s' $(seq 64))
mkref() { printf '{"version":"x1","url":"%s","sha256":"%s"}' "$1" "$2" > "$WORK/rootfs.json"; }
ref() { rc=0; python3 -I "$REF" k-k1/agent-fleet-dist "$1" < "$WORK/rootfs.json" > "$WORK/out" 2> "$WORK/err" || rc=$?; }
B=https://github.com/k-k1/agent-fleet-dist/releases/download
mkref "$B/v0.39.0/agent-fleet-rootfs-db7b97f5951a-linux-arm64.tar.zst" "$SHA"
ref arm64; [ "$rc" = 0 ] && [ "$(cat "$WORK/out")" = "v0.39.0 agent-fleet-rootfs-db7b97f5951a-linux-arm64.tar.zst $SHA" ] || fail "7e: reused rootfs from an earlier release, rc=$rc"
ref amd64; [ "$rc" = 1 ] || fail "7e: wrong architecture accepted"
mkref "https://evil.example/k-k1/agent-fleet-dist/releases/download/v0.39.0/agent-fleet-rootfs-x-linux-arm64.tar.zst" "$SHA"
ref arm64; [ "$rc" = 1 ] || fail "7e: foreign host accepted"
mkref "$B/v0.39.0/../../x/agent-fleet-rootfs-x-linux-arm64.tar.zst" "$SHA"
ref arm64; [ "$rc" = 1 ] || fail "7e: path trick accepted"
mkref "$B/v0.39.0/agent-fleet-rootfs-x-linux-arm64.tar.zst" "nothex"
ref arm64; [ "$rc" = 1 ] || fail "7e: bad sha accepted"
echo '{}' > "$WORK/rootfs.json"; ref arm64; [ "$rc" = 1 ] || fail "7e: missing keys accepted"

# G. Gate mode (release-gate.yml): the same findings judged against an accept list. A finding
# blocks when it is not on the list (new) or its row's review_by has passed (expired); an
# unpinned Debian package (rebuild) and an accepted row do not. Exit 1 = blocking, 2 = could
# not judge.
ACC_ROOT="$(cd "$HERE/../.." && pwd)/deploy/release/vuln-accepted.tsv"
T=$'\t'
acc() { { echo "# comment"; echo; printf 'id\tpackage\twhere\treason\tissue\treview_by\n'; printf '%s\n' "$@"; } > "$WORK/acc.tsv"; }
gate() { rc=0; python3 -I "$REPORT" --accept "$WORK/acc.tsv" --out "$WORK/body.md" --keys "$WORK/keys.tsv" --pinned-dockerfile "$FX/Dockerfile.pins" "$@" > "$WORK/out" 2> "$WORK/err" || rc=$?; }
verdict() { grep -F "| \`$2\` |" "$WORK/body.md" | grep -qF "| $1 |" || fail "$3: $2 should be $1"; }
# The --keys rows with the placeholders filled in, as a person would before committing them.
filled() { grep -v '^#' "$WORK/keys.tsv" | sed $'s/\tREASON\t#ISSUE\tYYYY-MM-DD$/\tfilled in\t#7\t2099-12-31/'; }
OUT2() { [ "$(tr '\n' ' ' < "$WORK/out")" = "$1 " ] || fail "$2: stdout '$(tr '\n' ' ' < "$WORK/out")', want '$1'"; }

acc "CVE-2099-0006${T}stdlib${T}usr/local/libexec/tool${T}upstream tool${T}#1${T}2099-12-31" \
    "CVE-2099-0005${T}stdlib${T}usr/local/bin/workspace-agent${T}waiting on Go${T}#2${T}2026-01-01" \
    "CVE-2099-0007${T}chromium${T}usr/lib/chromium${T}wrong where${T}#3${T}2099-12-31" \
    "CVE-2099-1001${T}golang.org/x/net${T}bin${T}alias of GO-2099-0001${T}#4${T}2099-12-31" \
    "CVE-2099-9999${T}gone${T}os${T}fixed long ago${T}#5${T}2099-12-31"
# G1. accepted, expired, new (also: a row whose `where` differs accepts nothing), rebuild, and a
# govulncheck finding accepted by its CVE alias. The same scanner files as cases 1 and 3.
gate --today 2026-06-01 --trivy "image=$FX/trivy-findings.json" --govulncheck "bin=$FX/govuln-findings.json"
[ "$rc" = 1 ] || fail "G1: blocking findings must exit 1, rc=$rc"
OUT2 "fixable=7 blocking=3" G1
verdict accepted CVE-2099-0006 G1
verdict expired CVE-2099-0005 G1
verdict new CVE-2099-0007 G1
verdict rebuild CVE-2099-0001 G1; verdict rebuild CVE-2099-0002 G1
verdict accepted GO-2099-0001 G1
# shellcheck disable=SC2016 # the backticks are a Markdown code span, not a substitution
grep -F '| `GO-2099-0001` |' "$WORK/body.md" | grep -qF "| CVE-2099-1001 |" || fail "G1: the alias column"
verdict new GO-2099-0002 G1
has "### Blocking (3)"; has "### Not blocking (4)"
has "review-by 2026-01-01 passed (#2)"
# Rows that matched nothing are listed for removal; they never block.
# shellcheck disable=SC2016 # the backticks are a Markdown code span, not a substitution
has '| `CVE-2099-9999` | `gone` | `os` |'
# shellcheck disable=SC2016
has '| `CVE-2099-0007` | `chromium` | `usr/lib/chromium` |'
# The keys file holds new findings only (an expired one already has its row).
[ "$(grep -vc '^#' "$WORK/keys.tsv")" = 2 ] || fail "G1: keys file rows"
if grep -qF CVE-2099-0005 "$WORK/keys.tsv"; then fail "G1: an expired finding is not a new row"; fi

# G2. The review_by day itself is still accepted; the day after is not.
gate --today 2026-01-01 --trivy "image=$FX/trivy-findings.json"
OUT2 "fixable=5 blocking=1" G2; verdict accepted CVE-2099-0005 G2
gate --today 2026-01-02 --trivy "image=$FX/trivy-findings.json"
OUT2 "fixable=5 blocking=2" G2b; verdict expired CVE-2099-0005 G2b

# G3. Everything accepted or rebuild: exit 0. An accepted govulncheck finding by its GO id too.
acc "CVE-2099-0006${T}stdlib${T}usr/local/libexec/tool${T}r${T}#1${T}2099-12-31" \
    "CVE-2099-0005${T}stdlib${T}usr/local/bin/workspace-agent${T}r${T}#2${T}2099-12-31" \
    "CVE-2099-0007${T}chromium${T}os${T}r${T}#3${T}2099-12-31" \
    "GO-2099-0001${T}golang.org/x/net${T}bin${T}r${T}#4${T}2099-12-31" \
    "GO-2099-0002${T}stdlib${T}bin${T}r${T}#4${T}2099-12-31"
gate --today 2026-06-01 --trivy "image@amd64=$FX/trivy-findings.json" --govulncheck "bin@amd64=$FX/govuln-findings.json"
[ "$rc" = 0 ] || fail "G3: nothing blocking must exit 0, rc=$rc"
OUT2 "fixable=7 blocking=0" G3
has "### Blocking (0)"; hasnt "matched nothing"
# The same finding in two targets is judged in each (each target ships on its own).
gate --today 2026-06-01 --trivy "a=$FX/trivy-findings.json" --trivy "b=$FX/trivy-findings.json"
OUT2 "fixable=10 blocking=0" G3b

# G4. Clean scans pass with an empty list, and with the committed list (which must parse).
acc
gate --trivy "image=$FX/trivy-clean.json" --govulncheck "bin=$FX/govuln-clean.json"
[ "$rc" = 0 ] || fail "G4: clean, rc=$rc"; OUT2 "fixable=0 blocking=0" G4
cp "$ACC_ROOT" "$WORK/acc.tsv"
gate --trivy "image=$FX/trivy-clean.json"
[ "$rc" = 0 ] || fail "G4b: the committed accept list does not parse: $(cat "$WORK/err")"
gate --trivy "image=$FX/trivy-findings.json"
[ "$rc" = 1 ] || fail "G4c: findings not on the committed list must block, rc=$rc"

# G3c. Every npm copy has the Trivy target `Node.js`; `where` is the copy's own path, so
# accepting one copy does not accept another one of the same CVE.
python3 -I - "$WORK" <<'P'
import json, sys
v = lambda p: {"VulnerabilityID": "CVE-2099-0300", "PkgName": "tar", "PkgPath": p,
               "InstalledVersion": "7.5.22", "FixedVersion": "8.0.0", "Severity": "HIGH"}
doc = {"SchemaVersion": 2, "Metadata": {"OS": {"Family": "debian"}},
       "Results": [{"Target": "debian 13", "Class": "os-pkgs"},
                   {"Target": "Node.js", "Class": "lang-pkgs", "Type": "node-pkg", "Vulnerabilities": [
                       v("usr/local/lib/node_modules/npm/node_modules/tar/package.json"),
                       v("usr/local/lib/node_modules/vendor-cli/node_modules/tar/package.json")]}]}
json.dump(doc, open(sys.argv[1] + "/npm.json", "w"))
P
acc "CVE-2099-0300${T}tar${T}usr/local/lib/node_modules/vendor-cli/node_modules/tar/package.json${T}vendor-owned${T}#6${T}2099-12-31"
gate --trivy "image=$WORK/npm.json"
[ "$rc" = 1 ] || fail "G3c: the npm-owned copy must still block, rc=$rc"
OUT2 "fixable=2 blocking=1" G3c
grep -F "vendor-cli" "$WORK/body.md" | grep -qF "| accepted |" || fail "G3c: vendor copy should be accepted"
grep -F "node_modules/npm/" "$WORK/body.md" | grep -qF "| new |" || fail "G3c: npm copy should be new"

# G3d. The --keys file holds each new finding as a list row, exactly as the gate matches it
# (Debian `os`, a Trivy path, a govulncheck binary by its GO- id): filled in and pasted, it
# accepts exactly those findings. As written, its placeholders are refused (exit 2).
acc
gate --trivy "image=$FX/trivy-findings.json" --govulncheck "bin=$FX/govuln-findings.json"
OUT2 "fixable=7 blocking=5" G3d
has "Copy the key from \`keys.tsv\`"
cp "$WORK/keys.tsv" "$WORK/keys-raw.tsv"
{ printf 'id\tpackage\twhere\treason\tissue\treview_by\n'; cat "$WORK/keys-raw.tsv"; } > "$WORK/acc.tsv"
gate --trivy "image=$FX/trivy-findings.json"; [ "$rc" = 2 ] || fail "G3d: unfilled placeholders must be refused, rc=$rc"
# Each placeholder alone is refused, the reason included.
for left in REASON '#ISSUE' YYYY-MM-DD; do
  { printf 'id\tpackage\twhere\treason\tissue\treview_by\n'
    grep -v '^#' "$WORK/keys-raw.tsv" | head -1 | awk -F'\t' -v OFS='\t' -v k="$left" \
      '{ $4 = (k == "REASON") ? $4 : "filled in"; $5 = (k == "#ISSUE") ? $5 : "#7"; $6 = (k == "YYYY-MM-DD") ? $6 : "2099-12-31"; print }'
  } > "$WORK/acc.tsv"
  grep -qF "$left" "$WORK/acc.tsv" || fail "G3d: fixture lost $left"
  gate --trivy "image=$FX/trivy-findings.json"; [ "$rc" = 2 ] || fail "G3d: placeholder $left left in must be refused, rc=$rc"
done
acc
gate --trivy "image=$FX/trivy-findings.json" --govulncheck "bin=$FX/govuln-findings.json"
mapfile -t rows < <(filled)
[ "${#rows[@]}" = 5 ] || fail "G3d: expected 5 rows in the keys file, got ${#rows[@]}"
acc "${rows[@]}"
gate --trivy "image=$FX/trivy-findings.json" --govulncheck "bin=$FX/govuln-findings.json"
[ "$rc" = 0 ] || fail "G3d: rows from the keys file must accept, rc=$rc"; OUT2 "fixable=7 blocking=0" G3d
# A finding in two targets is one row (the list refuses a repeated key).
acc; gate --trivy "a=$FX/trivy-findings.json" --trivy "b=$FX/trivy-findings.json"
[ "$(grep -vc '^#' "$WORK/keys.tsv")" = 3 ] || fail "G3d: one row per key across targets"

# G3f. Keys the summary's Markdown would rewrite or cut (a long path, `|`, `*`, `&amp;`, a
# backslash) round-trip exactly through the keys file and accept that finding and no look-alike.
# The summary shows each as a code span, so the renderer leaves it alone.
for P in "usr/local/lib/node_modules/$(printf 'a%.0s' $(seq 120))/node_modules/tar/package.json" \
         'opt/vendor|runtime/node_modules/tar/package.json' 'opt/*vendor*/node_modules/tar/package.json' \
         'opt/vendor&amp;runtime/node_modules/tar/package.json' 'opt/ven\dor/node_modules/tar/package.json'; do
  python3 -I -c 'import json,sys; d=json.load(open(sys.argv[1])); vs=d["Results"][1]["Vulnerabilities"]; vs[0]["PkgPath"]=sys.argv[2]; vs[1]["PkgPath"]="opt/vendor/node_modules/tar/package.json"; json.dump(d,open(sys.argv[3],"w"))' \
    "$WORK/npm.json" "$P" "$WORK/npm-key.json"
  acc
  gate --trivy "image=$WORK/npm-key.json"; OUT2 "fixable=2 blocking=2" "G3f $P"
  acc "$(filled | grep -vF 'opt/vendor/node_modules')"
  [ "$(cut -f3 "$WORK/acc.tsv" | grep -cxF -- "$P")" = 1 ] || fail "G3f: the keys file changed $P"
  gate --trivy "image=$WORK/npm-key.json"; OUT2 "fixable=2 blocking=1" "G3f $P"
  grep -F 'opt/vendor/node_modules' "$WORK/body.md" | grep -qF "| new |" || fail "G3f: the look-alike of $P must stay new"
done
acc; python3 -I -c 'import json,sys; d=json.load(open(sys.argv[1])); d["Results"][1]["Vulnerabilities"][0]["PkgPath"]="opt/a|b"; json.dump(d,open(sys.argv[2],"w"))' "$WORK/npm.json" "$WORK/npm-pipe.json"
gate --trivy "image=$WORK/npm-pipe.json"
# shellcheck disable=SC2016 # the backticks are a Markdown code span, not a substitution
grep -qF '| `opt/a\|b` |' "$WORK/body.md" || fail "G3f: a | in a key cell must be escaped inside its code span"

# G3e. A govulncheck finding is accepted by any alias, not only the first CVE; two rows that
# match one finding (its GO- id and an alias) are an error, whatever their dates.
sed 's/"aliases":\["CVE-2099-1001"\]/"aliases":["GHSA-xxxx-yyyy-zzzz","CVE-2099-1001","CVE-2099-1002"]/' \
  "$FX/govuln-findings.json" > "$WORK/govuln-aliases.json"
grep -qF CVE-2099-1002 "$WORK/govuln-aliases.json" || fail "G3e: fixture edit did not apply"
acc "CVE-2099-1002${T}golang.org/x/net${T}bin${T}second alias${T}#8${T}2099-12-31"
gate --today 2026-06-01 --govulncheck "bin=$WORK/govuln-aliases.json"
verdict accepted GO-2099-0001 G3e
acc "GO-2099-0001${T}golang.org/x/net${T}bin${T}old${T}#8${T}2026-01-01" \
    "CVE-2099-1001${T}golang.org/x/net${T}bin${T}new${T}#8${T}2099-12-31"
gate --today 2026-06-01 --govulncheck "bin=$WORK/govuln-aliases.json"
[ "$rc" = 2 ] || fail "G3e: two rows for one finding must be an error, rc=$rc"

# G5. A list the gate cannot read is an error, never "nothing accepted" or "all accepted".
bad() { gate --today 2026-06-01 --trivy "image=$FX/trivy-clean.json"; [ "$rc" = 2 ] || fail "G5 $1: rc=$rc"; }
rm -f "$WORK/acc.tsv"; bad missing
: > "$WORK/acc.tsv"; bad empty
printf 'CVE-1\tp\tos\tr\t#1\t2099-01-01\n' > "$WORK/acc.tsv"; bad "no header"
printf 'id\tpackage\twhere\treason\tissue\n' > "$WORK/acc.tsv"; bad "short header"
acc "CVE-1${T}p${T}os${T}r${T}#1"; bad "5 cells"
acc "CVE-1${T}p${T}os${T}r${T}#1${T}2099-01-01${T}x"; bad "7 cells"
acc "CVE-1${T}p${T}os${T}${T}#1${T}2099-01-01"; bad "empty reason"
acc "CVE-1${T}p${T}os${T}r ${T}#1${T}2099-01-01"; bad "padded cell"
acc "CVE-1${T}p${T}os${T}r${T}5680${T}2099-01-01"; bad "issue without #"
acc "CVE-1${T}p${T}os${T}r${T}#1${T}2099-1-1"; bad "short date"
acc "CVE-1${T}p${T}os${T}r${T}#1${T}2099-02-30"; bad "impossible date"
acc "CVE-1${T}p${T}os${T}r${T}#1${T}2099-01-01" "CVE-1${T}p${T}os${T}s${T}#2${T}2099-02-01"; bad duplicate
acc "CVE-1 p os r #1 2099-01-01"; bad "spaces, not tabs"

# G6. A scanner file that cannot be read fails the gate the same way (exit 2, not 0 or 1),
# including valid JSON of the wrong shape, which must not read as "no findings".
acc
gate --trivy "image=$FX/trivy-clean.json" --govulncheck "bin=$WORK/empty.json"
[ "$rc" = 2 ] || fail "G6: unreadable scanner file, rc=$rc"
shape() { python3 -I -c 'import json,sys; d=json.load(open(sys.argv[1])); exec(sys.argv[2]); json.dump(d, open(sys.argv[3], "w"))' "$FX/trivy-findings.json" "$1" "$WORK/shape.json"
          for mode in gate report; do
            if [ "$mode" = gate ]; then gate --trivy "image=$WORK/shape.json"; else report --trivy "image=$WORK/shape.json"; fi
            [ "$rc" = 2 ] || fail "G6 $mode: $2, rc=$rc"
          done; }
shape 'd["Results"][1]["Vulnerabilities"] = {}' "Vulnerabilities is an object"
shape 'd["Results"][1]["Vulnerabilities"] = ["x"]' "a finding is a string"
shape 'd["Results"] = {"a": 1}' "Results is an object"
shape 'd["Results"][1] = "x"' "a result is a string"
shape 'd["Results"][0]["Vulnerabilities"][0]["Severity"] = False' "Severity is not a string"
shape 'd["Results"][0]["Vulnerabilities"][0]["FixedVersion"] = {}' "FixedVersion is an object"
shape 'd["Results"][1]["Vulnerabilities"][0]["PkgPath"] = 5' "PkgPath is a number"
shape 'd["Results"][1]["Vulnerabilities"][0]["VulnerabilityID"] = 7' "VulnerabilityID is a number"
shape 'd["Results"][0]["Vulnerabilities"] = None' "Vulnerabilities is null"
shape 'd["Results"] = None' "Results is null"
shape 'd["Results"][0]["Vulnerabilities"][4]["Severity"] = None' "Severity is null"
shape 'd["Results"][0]["Vulnerabilities"][4]["FixedVersion"] = None' "FixedVersion is null"
shape 'del d["Results"][0]["Vulnerabilities"][4]["PkgName"]' "PkgName is missing"
shape 'del d["Results"][0]["Vulnerabilities"][4]["VulnerabilityID"]' "VulnerabilityID is missing"
printf '%s\n' "$(head -3 "$FX/govuln-findings.json")" '{"finding":{"osv":5,"fixed_version":"v1"}}' > "$WORK/gv-shape.json"
gate --govulncheck "bin=$WORK/gv-shape.json"; [ "$rc" = 2 ] || fail "G6: govulncheck finding of the wrong shape, rc=$rc"
printf '%s\n' "$(head -3 "$FX/govuln-findings.json")" '{"finding":{"osv":"GO-2099-0009","fixed_version":{},"trace":[{"module":"stdlib","version":"go1.26.0"}]}}' > "$WORK/gv-shape.json"
gate --govulncheck "bin=$WORK/gv-shape.json"; [ "$rc" = 2 ] || fail "G6: govulncheck fixed_version of the wrong type, rc=$rc"
sed 's/"fixed_version":{}/"fixed_version":null/' "$WORK/gv-shape.json" > "$WORK/gv-null.json"
grep -qF '"fixed_version":null' "$WORK/gv-null.json" || fail "G6: fixture edit did not apply"
gate --govulncheck "bin=$WORK/gv-null.json"; [ "$rc" = 2 ] || fail "G6: govulncheck fixed_version null, rc=$rc"
printf '%s\n' "$(head -3 "$FX/govuln-findings.json")" '{"finding":null}' > "$WORK/gv-null.json"
gate --govulncheck "bin=$WORK/gv-null.json"; [ "$rc" = 2 ] || fail "G6: govulncheck finding null, rc=$rc"

# G7. Exactly one mode, and a well-formed --today.
rc=0; python3 -I "$REPORT" --out "$WORK/body.md" --trivy "image=$FX/trivy-clean.json" > "$WORK/out" 2> "$WORK/err" || rc=$?
[ "$rc" = 2 ] || fail "G7: neither --release nor --accept, rc=$rc"
rc=0; python3 -I "$REPORT" --release 9.9.9 --accept "$WORK/acc.tsv" --out "$WORK/body.md" --trivy "image=$FX/trivy-clean.json" > "$WORK/out" 2> "$WORK/err" || rc=$?
[ "$rc" = 2 ] || fail "G7: both --release and --accept, rc=$rc"
gate --today 2026-6-1 --trivy "image=$FX/trivy-clean.json"
[ "$rc" = 2 ] || fail "G7: malformed --today, rc=$rc"

# 8-11. Issue sync against a fake gh backed by files: $FAKE/issue (body; present = open issue),
# $FAKE/log (one line per mutating call).
FAKE="$WORK/fake"; mkdir -p "$FAKE/bin"
cat > "$FAKE/bin/gh" <<'G'
#!/usr/bin/env bash
F="${FAKE:?}"
case "$1 $2" in
  "issue list")    if [ -f "$F/issue" ]; then echo 7; fi ;;
  "issue view")    cat "$F/issue" ;;
  "issue create")  shift 2; while [ $# -gt 0 ]; do [ "$1" = --body-file ] && cp "$2" "$F/issue"; shift; done; echo "create" >> "$F/log" ;;
  "issue edit")    shift 2; while [ $# -gt 0 ]; do [ "$1" = --body-file ] && cp "$2" "$F/issue"; shift; done; echo "edit" >> "$F/log" ;;
  "issue comment") echo "comment" >> "$F/log" ;;
  "issue close")   rm -f "$F/issue"; echo "close" >> "$F/log" ;;
  "label create")  echo "label" >> "$F/log" ;;
  *) echo "unexpected gh $*" >&2; exit 99 ;;
esac
G
chmod +x "$FAKE/bin/gh"
export FAKE
PATH="$FAKE/bin:$PATH"
sync() { : > "$FAKE/log"; "$ISSUE" sync "$@" > "$WORK/out" 2> "$WORK/err" || fail "sync $* failed"; }
log() { tr '\n' ' ' < "$FAKE/log"; }

report --trivy "image=$FX/trivy-findings.json"; cp "$WORK/body.md" "$WORK/with.md"
report --trivy "image=$FX/trivy-clean.json";    cp "$WORK/body.md" "$WORK/clean.md"

sync "$WORK/with.md" 4 http://run/1 9.9.9 9.9.9
[ "$(log)" = "label create " ] || fail "8: findings, no issue -> label+create, got '$(log)'"
sync "$WORK/with.md" 4 http://run/2 9.9.9 9.9.9
[ "$(log)" = "" ] || fail "9: same findings -> nothing, got '$(log)'"
printf '%s\r\n' "$(cat "$WORK/with.md")" > "$FAKE/issue"   # GitHub may hand the body back with CRLF
sync "$WORK/with.md" 4 http://run/2 9.9.9 9.9.9
[ "$(log)" = "" ] || fail "9b: CRLF body must not look changed, got '$(log)'"
echo "stale" > "$FAKE/issue"
sync "$WORK/with.md" 4 http://run/3 9.9.9 9.9.9
[ "$(log)" = "edit comment " ] || fail "10: changed findings -> edit+comment, got '$(log)'"
sync "$WORK/clean.md" 0 http://run/4 9.9.9 9.9.9
[ "$(log)" = "comment close " ] || fail "11: clean with open issue -> comment+close, got '$(log)'"
sync "$WORK/clean.md" 0 http://run/5 9.9.9 9.9.9
[ "$(log)" = "" ] || fail "12: clean, no issue -> nothing, got '$(log)'"

# 12b. An older version scanned while a newer one is latest must not touch the issue, whether
# it is clean (would close it) or has other findings (would overwrite it).
echo "latest-vulnerable" > "$FAKE/issue"
sync "$WORK/clean.md" 0 http://run/7 9.9.8 9.9.9
[ "$(log)" = "" ] && [ "$(cat "$FAKE/issue")" = "latest-vulnerable" ] || fail "12b: older clean scan touched the issue, got '$(log)'"
sync "$WORK/with.md" 4 http://run/8 9.9.8 9.9.9
[ "$(log)" = "" ] && [ "$(cat "$FAKE/issue")" = "latest-vulnerable" ] || fail "12c: older vulnerable scan touched the issue, got '$(log)'"
rm -f "$FAKE/issue"

# 13. Bad arguments fail instead of guessing.
rc=0; "$ISSUE" sync "$WORK/with.md" many http://run/6 9.9.9 9.9.9 > "$WORK/out" 2> "$WORK/err" || rc=$?
[ "$rc" = 2 ] || fail "13: non-numeric count, rc=$rc"

# 13b. A Dockerfile with no pins is an error (a stale pattern must not silently turn pins into rebuild).
printf 'FROM debian\n' > "$WORK/Dockerfile.none"
report --trivy "image=$FX/trivy-clean.json" --pinned-dockerfile "$WORK/Dockerfile.none"
[ "$rc" = 2 ] || fail "13b: no pins found, rc=$rc"

# 14. The rootfs is extracted as data: escapes are refused, plain trees and absolute symlinks are kept.
EXTRACT="$HERE/vuln-scan-extract.py"
python3 -I - "$WORK" <<'P'
import io, sys, tarfile
w = sys.argv[1]
def mk(name, members):
    with tarfile.open(f"{w}/{name}.tar", "w") as t:
        for m in members:
            t.addfile(*m)
def f(path, data=b"x"):
    i = tarfile.TarInfo(path); i.size = len(data); i.mode = 0o4755; return (i, io.BytesIO(data))
def l_h(path, target):
    i = tarfile.TarInfo(path); i.type = tarfile.LNKTYPE; i.linkname = target; return (i,)
def l(path, target):
    i = tarfile.TarInfo(path); i.type = tarfile.SYMTYPE; i.linkname = target; return (i,)
mk("good", [f("usr/bin/tool"), l("etc/abs", "/usr/bin/tool")])
mk("dotdot", [f("../escape")])
mk("hl-rel", [l_h("h", "../outside"), f("h", b"CHANGED")])
mk("hl-abs", [l_h("h", "/etc/hostname")])
mk("hl-chain", [l("lnk", "/tmp"), l_h("h", "lnk/x")])
mk("viasym", [l("lnk", "/tmp"), f("lnk/pwned")])
P
rc=0; python3 -I "$EXTRACT" "$WORK/x-good" < "$WORK/good.tar" > "$WORK/out" 2> "$WORK/err" || rc=$?
[ "$rc" = 0 ] && [ -f "$WORK/x-good/usr/bin/tool" ] && [ -L "$WORK/x-good/etc/abs" ] || fail "14a: good tar, rc=$rc"
[ ! -u "$WORK/x-good/usr/bin/tool" ] || fail "14a: setuid bit kept"
rc=0; python3 -I "$EXTRACT" "$WORK/x-dd" < "$WORK/dotdot.tar" > "$WORK/out" 2> "$WORK/err" || rc=$?
[ "$rc" = 1 ] && [ ! -e "$WORK/escape" ] || fail "14b: .. member, rc=$rc"
rc=0; python3 -I "$EXTRACT" "$WORK/x-vs" < "$WORK/viasym.tar" > "$WORK/out" 2> "$WORK/err" || rc=$?
[ "$rc" = 1 ] && [ ! -e /tmp/pwned ] || fail "14c: write through a symlink, rc=$rc"
for c in hl-rel hl-abs hl-chain; do
  mkdir -p "$WORK/iso-$c/dest"; echo sentinel > "$WORK/iso-$c/outside"
  rc=0; python3 -I "$EXTRACT" "$WORK/iso-$c/dest" < "$WORK/$c.tar" > "$WORK/out" 2> "$WORK/err" || rc=$?
  [ "$rc" = 1 ] || fail "14d: $c should be refused, rc=$rc"
  [ "$(cat "$WORK/iso-$c/outside")" = sentinel ] || fail "14d: $c changed the file outside"
done

echo "OK: vuln-scan report + issue sync (all cases)"
