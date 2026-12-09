---
audience: "the maintainer who cuts a release, and anyone who reads the vulnerability tracking issue"
source_of_truth: ".github/workflows/image-vuln-scan.yml, .github/workflows/release-gate.yml, deploy/release/vuln-accepted.tsv, deploy/local/vuln-scan-report.py, deploy/local/vuln-scan-issue.sh, .github/workflows/publish-dist.yml"
---

# 94. Image vulnerability scan and the on-demand patch release

English | [日本語](94-patch-release.ja.md)

The shipped images build from floating base tags (`debian:trixie-slim`, `node:24-trixie-slim`)
and a Go build stage pinned to an exact patch (`golang:${GO_VERSION}-trixie`), and a Go binary only gets a newer standard library when it is rebuilt with a newer pin. A release therefore carries what was current on its build day, and
nothing moves until the next release. Hosts are covered elsewhere (Fargate, SSM-resolved AMIs).
This chapter covers the images: how a missing fix is **detected**, and the cheap path from the
detection to a **patch release**. Scheduled patch releases are not adopted; the maintainer
decides, from the issue. Decision record: [#3320](https://github.com/k-k1/agent-fleet/issues/3320).

## 94.1 Detect: `image-vuln-scan.yml`

Weekly (Monday), after every successful `publish-dist` run, and on dispatch
(`gh workflow run image-vuln-scan.yml [-f version=0.40.0]`).

| Target | How it is reached | Scanner |
|---|---|---|
| `control-plane` image | `ghcr.io/k-k1/agent-fleet/control-plane:<version>` (the tag `deploy/compose/release.sh` pushes; no `v`) | Trivy |
| `workspace` image | `ghcr.io/k-k1/agent-fleet/workspace:<version>` | Trivy |
| native rootfs | the `agent-fleet-rootfs-*-linux-<arch>.tar.zst` asset of dist release `v<version>`, extracted | Trivy |
| CP binary | `bin/af-cp` of the `agent-fleet-native-<version>-linux-<arch>.tar.gz` asset | `govulncheck -mode=binary` |
| Agent binary | `usr/local/bin/workspace-agent` inside that rootfs | `govulncheck -mode=binary` |

`<version>` is the highest `vX.Y.Z` non-draft, non-prerelease release of the dist repo. The
Every target is scanned for amd64 and, when that version published it, for arm64
(`publish-dist` builds the arm64 halves only on request, so each is looked up: an index entry for
the images, the `linux-arm64` native package, whose own `rootfs.json` names the rootfs: that may be one an earlier release published, so it is resolved from there and its sha256 checked). Nothing is executed, so
both run on the same runner: Trivy reads the arm64 layers and `govulncheck` reads the arm64 binary's
build info. A half that was not published is skipped; a lookup that fails is a red run, not a skip.
The architectures are matrix legs of one `scan` job; a single `report` job merges them, so exactly
one job writes the issue. A finding present on both architectures is one row, and its **Arch**
column says which architectures have it.

**What counts:** a Trivy finding is HIGH or CRITICAL *and* has a fixed version. The Go
vulnerability database has no severity, so every `govulncheck` finding with a fixed version
counts (binary mode only reports symbols present in the binary).

**Only the latest release owns the issue.** A dispatch with an older `version` still scans it (run summary and artifact), but leaves the issue alone, and the latest is asked again right before the issue is touched, so a release published mid-scan cannot close or overwrite the newer one's issue. The downloaded package and rootfs are treated as data: nothing from them is executed, and the rootfs is unpacked by `vuln-scan-extract.py`, which refuses paths and links that leave the directory.

**One issue, idempotent.** Label `image-vuln-scan`, opened by the workflow. Findings and no
issue: open it. Findings and an issue: rewrite the body only when the text differs (the body has
no timestamp or run link on purpose) and comment. Clean and an issue: comment and close. Clean and
no issue: nothing.

**A scan that did not run is red, never clean.** The Trivy download is checked against a pinned
sha256, `govulncheck` is installed at a pinned version, and `vuln-scan-report.py` exits 2 for a
missing, empty or non-scanner file. A red run leaves the issue as it was.

Each row has a **Remedy**:

- `rebuild`: an OS package that the Dockerfile does not pin. A rebuild
  with a refreshed base image cures it, so it is a patch-release case. The control-plane
  and workspace images (and so the native rootfs, built from the workspace Dockerfile) run `apt-get upgrade`,
  so their Debian fixes arrive on a rebuild even before the base tag is refreshed, provided the rebuild
  re-runs that layer: a release build has no layer cache, but a `dev-image.yml` build on an unchanged
  base can reuse the cached layer and skip it.
- `bump`: a Debian package the Dockerfile pins to an exact version (`chromium`, `chromium-common`, `chromium-sandbox` via `CHROMIUM_VERSION`: a fresh base reinstalls the same build), a Go module, the Go standard library in `af-cp` / `workspace-agent` (the Go build stage is pinned by `GO_VERSION`, so a rebuild keeps the same Go), an npm package, or a tool we bake in (its own pin, e.g. a Go tool built with
  an old toolchain). A rebuild does not move it. Fix it with a normal PR to `main`, which the next
  release carries; if it cannot wait, the patch release has to carry that bump too (see below).

Tests: `deploy/local/vuln-scan-report-test.sh` (fixtures and a fake `gh`; run in `ci.yml`). The
schedule itself has not been observed on GitHub at the time of writing; the scanner commands were
run by hand against the published 0.40.0, including `govulncheck` on an arm64 `af-cp` and Trivy on
the arm64 control-plane image.

## 94.2 Before publish: the release-gate scan (gate m)

The post-publish scan above sees a missing fix only after the release ships. `release-gate.yml`
(dispatched on the release-prep branch before every publish) scans the same images first: its
`compose-gate` job builds the images the way `publish-dist` does (lean workspace, staged-guide
control plane), and its last steps run Trivy on both images and `govulncheck -mode=binary` on
`af-cp` and `workspace-agent` copied out of them. The scanners are the same pinned versions
(`.github/actions/install-vuln-scanners`, shared by both workflows), and `vuln-scan-report.py`
counts and assigns the remedy the same way.

| Finding | Verdict | Fails the gate |
|---|---|---|
| on the accept list, `review_by` today or later | `accepted` | no |
| on the accept list, `review_by` has passed | `expired` | **yes** |
| not on the list, remedy `rebuild` (an unpinned Debian package) | `rebuild` | no |
| not on the list, any other remedy | `new` | **yes** |

Every row goes to the job summary as a table, blocking ones first (a summary past about 900 kB
is cut there, since GitHub shows none over 1 MiB; the full one is `summary.md` in the run's
`release-gate-vuln-scan` artifact), followed by the list rows that matched nothing (remove them once the finding is gone; the gate does not scan the native
rootfs or arm64, so check the post-publish issue first). A scanner that did not run, a scanner
file that is not its output, and a missing or malformed accept list fail the gate (exit 2),
never pass it.

Left out, and why: the native rootfs is built from the same `workspace/Dockerfile` with
`BAKE_OPTIONAL_TOOLS=0`, which only leaves tools out, so its findings are a subset of the
workspace image's; the arm64 halves are not built by this job. Both stay with the post-publish
scan. `default-image-gate`'s baked image is not scanned either: its agent CLIs do not ship.

**The accept list** is [`deploy/release/vuln-accepted.tsv`](../../deploy/release/vuln-accepted.tsv),
tab-separated: `id`, `package`, `where`, `reason`, `issue`, `review_by`.

- `id`: the scanner's id. A `govulncheck` finding can be accepted by its `GO-` id or any alias
  (the summary's **Aliases** column), but by one row only: two rows that match the same finding
  fail the gate (exit 2).
- `package`: the package or Go module as the scanner names it (`stdlib`, `golang.org/x/crypto`, `tar`).
- `where`: for a language package, the package's own path when Trivy reports one (an npm copy:
  `usr/local/lib/node_modules/npm/node_modules/tar/package.json`, since every copy shares the target
  `Node.js`) and the Trivy target otherwise (`usr/local/bin/gitleaks`); `os` for a Debian package; the
  binary (`af-cp`, `workspace-agent`) for a `govulncheck` finding. A row accepts only that place, so
  the same CVE turning up somewhere else is still new.
- `reason`: why it ships anyway, in words a reviewer can check. `issue`: the tracking issue, `#N`.
- `review_by`: `YYYY-MM-DD`. The row stops accepting the day after: the gate fails until someone
  fixes the finding, or looks again and moves the date with a PR. Keep it weeks out, not a year.

**To accept a finding**, open a one-line PR to the list. Take the row from `accept-rows.tsv` in the
run's `release-gate-vuln-scan` artifact, not from the summary page: it holds each new finding's
`id`, `package` and `where` exactly as the gate matches them (a rendered page can rewrite
characters), followed by the placeholders `REASON`, `#ISSUE` and `YYYY-MM-DD`, which the list
refuses until you replace them with a reason, the issue that tracks the fix and a review date.
Then re-run the gate.
Accept only what we cannot fix in this release (an upstream binary with no fixed release, a copy
inside a vendor CLI); a `bump` we own is fixed through a normal PR instead.

Tests: the `G` cases of `deploy/local/vuln-scan-report-test.sh` (accepted, new, expired, the
`review_by` boundary, rebuild, two npm copies of one CVE, `accept-rows.tsv` rows round-tripping keys Markdown would rewrite, aliases,
malformed lists and scanner JSON of the wrong shape), which also parse the committed list.

## 94.3 Patch release on demand

Use it when the issue has `rebuild` rows, and a normal release is not about to happen. It
produces `0.x.y+1` from the **last release tag**, so unreleased work on `main` stays out.

Constraints:

- Patch the **latest** published release only. If a newer version exists, release from `main`
  instead: GitHub marks the most recently *created* release as "latest", which is what the
  installer and `af update` follow, so publishing an older line last would point them backwards.
- Never re-push a tag or image. Published tags and digests are immutable; the fix is a new version.
- The images are built without a layer cache on a clean runner (`CP_CACHE_REF` / `WS_CACHE_REF`
  are empty for releases), so the floating base tags resolve to whatever they
  are *now*. That, plus the `apt-get upgrade` in the control-plane and workspace runtime stages, is
  the whole refresh. An older tag may lack that upgrade in one or both runtime stages (v0.51.0 has
  it in the control-plane stage only); step 2 checks and brings it over. The Go build stage is
  pinned (`GO_VERSION`), so a Go standard-library fix, whether in a patch or a minor release, is not carried by a rebuild: bump `GO_VERSION` in the Dockerfiles
  (`workspace/Dockerfile`, `control-plane/Dockerfile`, `deploy/release/native/Dockerfile.afcp`) and the `go` directives of every `go.mod` together by a normal PR.

Steps (in your own shell; `0.40.0` → `0.40.1` as the example):

```bash
# 1) a release branch off the last tag. publish-dist.yml and the Dockerfiles are
#    the tag's own, which is the point.
git fetch origin --tags
git switch -c release/0.40.1 v0.40.0

# 2) the Debian package pins. The publish preflight fails on a pin that trixie-security
#    no longer serves, and an old tag is exactly where that happens.
deploy/local/apt-pin-check.sh        # exit 0 only says the pin is still SERVED
#    Exit 0 is not enough: an old build can stay in trixie/main while the fix is in
#    security. For every pinned package in the issue (remedy `bump`), compare the pin in
#    workspace/Dockerfile with the issue's "Fixed in"; if the pin is older, bring the new
#    ARG value over from main (the apt-pin-bump PR) or run deploy/local/apt-pin-bump.sh,
#    and commit ("build(workspace): ...").
#    Then the runtime-stage upgrade: for each image with a Debian `rebuild` row (the native
#    rootfs counts as workspace/Dockerfile), check that the tag's runtime stage runs both
#    `apt-get update --error-on=any` and `apt-get upgrade`; if either is missing, bring main's
#    runtime-stage apt block over, and commit ("build(images): ..."). Without the upgrade the
#    patch release rebuilds the same vulnerable package from the same base; without
#    --error-on=any a failed trixie-security fetch still lets it publish without the fix.
git grep -n -e 'apt-get update' -e 'apt-get upgrade' HEAD -- workspace/Dockerfile control-plane/Dockerfile

# 3) the release notes, as for any release (deploy/release/notes/README.md): 0.40.1.md and
#    0.40.1.ja.md, a SUMMARY.md / SUMMARY.ja.md section, a `pending` row at the end of
#    index.tsv, then deploy/release/gen-changelog.sh. The notes say what the user gets:
#    "Updated base images to pick up security fixes. Nothing to do."
git commit -m "docs(release): draft 0.40.1 notes, ledger row and SUMMARY"
git push origin release/0.40.1

# 4) run the release gate on the branch head, then publish through the existing flow from that
#    branch. publish-dist refuses a commit with no green release-gate run, and a branch is not
#    covered by main's runs. (A branch cut from a tag older than this check has the old
#    publish-dist.yml and is not asked; run the gate anyway.)
gh workflow run release-gate.yml --ref release/0.40.1
#    wait until the run on that commit is green, then:
gh workflow run publish-dist.yml --ref release/0.40.1 -f version=0.40.1
#    Only if the gate cannot run on the branch AND the branch's publish-dist.yml declares the
#    input (a dispatch with an undeclared input is rejected): add -f skip_release_gate_check=true (logged).

# 5) record the build commit, tag it, push the tag (the same two steps as any release, in [deploy/release/notes](../../deploy/release/notes/README.md)).
#    Replace `pending` in index.tsv with the commit the run built.
git tag -a v0.40.1 <build commit> -m "agent-fleet 0.40.1" && git push origin v0.40.1

# 6) bring the notes, SUMMARY, ledger row and CHANGELOG to main with a PR, so the
#    ledger there stays complete (release-gate checks every ledger row has a SUMMARY section).
```

Dispatching `publish-dist.yml` from a branch works because the workflow file exists on the default
branch and on the ref; everything else (scripts, Dockerfiles) is read from the ref. After the run
succeeds, `image-vuln-scan` runs by itself and closes the issue if nothing fixable is left. If it
does not close, the remaining rows are `bump` rows or `rebuild` rows the build did not cure. For a
Debian package, check that the Dockerfile ran `apt-get upgrade` (step 2) and that the fixed version
is already in trixie-security or trixie-updates. For a Go `stdlib` row, compare the Go version the
binary was built with against "Fixed in": a fix in any Go release newer than the `GO_VERSION` pin in the Dockerfile at the tag being rebuilt
needs the toolchain bump above.

For a deployment, the patch version is an ordinary new `ImageTag`; there is nothing special to
roll out. The ordinary publish steps are in [deploy/release/notes](../../deploy/release/notes/README.md#publishing-a-version).
