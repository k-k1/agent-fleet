# Release notes

One file per released version, written by hand before publishing. These are the
bodies of the public GitHub Releases on the dist repo, so they are **user-facing**
text: describe what changed for someone running Agent Fleet, not what changed in the
tree. Internal-only work (CI, refactors, docs for this repo) does not belong here.

```
0.3.0.md      English — canonical
0.3.0.ja.md   Japanese — same content
index.tsv     published release ledger: version → publish date → build commit
SUMMARY.md    one-line index of every release's features, fixes and CLI pin bumps
SUMMARY.ja.md Japanese — same content
```

`SUMMARY*.md` are not release bodies: they are the cross-release index, one line per
item, tagged with the area each item belongs to. They are updated as part of
publishing (step 2 below) and `release-gate` fails when a ledger row has no section
in them. How to write a section is in [Keeping SUMMARY current](#keeping-summary-current)
below.

**These files are also shipped in the user guide.** `deploy/release/stage-docs.sh` copies
`SUMMARY*.md` and the notes of every version in `index.tsv` into the staged guide at
`ref/releases/`, where the Console's user guide and the builtin assistants read them. So
anything written here is read inside every workspace too: links must stay inside this
directory (a relative link to anything else is dead in the staged copy, and the staging
script fails the build on one), and the notes of versions that were never published stay
out because the ledger, not the presence of a file, decides what is copied.

Same convention as the READMEs: English is canonical, Japanese sits alongside as
`.ja.md`. A missing `<version>.md` fails the publish; a missing `.ja.md` only omits
the Japanese section.

## Structure

Open with a one- or two-sentence summary of the release — `gen-changelog.sh` lifts
that first paragraph into the dist repo's CHANGELOG, so it should stand alone. Then
use `###` sections, keeping only the ones that apply:

`### New` · `### Improved` · `### Fixed` · `### Upgrade notes` · `### Other changes`

Lead each bullet with the user-visible effect, in bold when it is a headline item.
For a fix, say what went wrong rather than which function was patched — that is what
tells a reader whether they were affected.

## Keep it short

These notes are read to answer "is there anything in here for me?", not to explain the
work. Earlier releases grew into essays nobody finishes, so:

- **One or two sentences per bullet.** A bullet that needs a third is carrying
  background, and background belongs in `docs/`.
- **No causes, no measurements, no internals.** Not the design that was wrong, not the
  before/after milliseconds, not what a component is called. Name the symptom and the
  outcome and stop.
- **Never list a fix to something new in the same release.** The reader only ever sees
  the shipped state, so a bullet about it describes a version nobody ran. If the repair
  left a limitation, say that in the feature's own bullet instead.
- **Collect the small stuff.** Several minor fixes in one area are one bullet, not six.
  A bullet nobody would act on can simply go.
- **Only write `### Upgrade notes` when there is something to do.** When there is not,
  one line ("Nothing to do.") is the whole section — do not restate the release.

Bold is for headline items, not for every bullet: if most of a section is bold, none of
it stands out.

## Issue references

From 0.24.0, bugs and requests are tracked as issues on `k-k1/agent-fleet`, and a bullet
that came from one ends with it. Older releases are not backfilled.

- **Write the full URL:** `([#1057](https://github.com/k-k1/agent-fleet/issues/1057))`.
  A bare `#1057` in the release body links to the *dist* repository's issue of that
  number, and `k-k1/agent-fleet#1057` is plain text in the guide's copy under
  `ref/releases/`. Only the full link works in both.
- **The reference follows the bullet, it does not replace it.** The bullet still names
  the symptom and the outcome; the issue is where the background lives.
- **Never in the first paragraph** — `gen-changelog.sh` lifts it into the dist CHANGELOG.
- **Cite the issue the change came from**, open or closed: an issue can be closed while
  a live acceptance is still owed (then cite the open follow-up too), or still open
  after its PR merged (`Refs #N`). What decides is `git merge-base --is-ancestor
  <PR merge commit> <build commit>`, not the issue's state.
- A limitation in a feature's bullet may point at the open issue that tracks it.
- Several issues folded into one bullet are listed together: `([#1040](…), [#1042](…))`.
- `SUMMARY*.md` lines carry the same links at the end, so "which release fixed #N?" is
  one search.

## Credits

Thank the people outside the project whose report or pull request led to a change in the
release. The maintainers, bots and duplicate reports are not credited.

- **Find them before publishing.** List the issues and pull requests that bots and the
  maintainer did not open, then keep the ones in the release's range:
  `gh api --paginate 'search/issues?q=repo:k-k1/agent-fleet+-author:k-k1+-author:app/github-actions&per_page=100' --jq '.items[] | [.number, .user.login, .title] | @tsv'`
- **Reports sent by email are not in that list**, because the maintainer opens their issue.
  Put the words `Reported privately` in the body of such an issue, and search for them too.
  The issue is public, so add the reporter's name only once they have agreed to it:
  `gh api --paginate 'search/issues?q=repo:k-k1/agent-fleet+is:issue+in:body+%22Reported+privately%22&per_page=100' --jq '.items[] | [.number, .title] | @tsv'`
- **A bullet's credit is its last sentence**, not counted in the one or two sentences a
  bullet may have, and comes before the issue links: `Reported by
  [@name](https://github.com/name).` or `Contributed by [@name](https://github.com/name).`
- **A contribution with no bullet of its own** (small, or internal) goes in one closing
  line: `**Thanks** to [@name](https://github.com/name) for … ([#N](…)).` This is the one
  place where internal work may be named.
- **Write the full profile URL**, for the same reason as issue links: a bare `@name` is
  plain text in the guide's copy.
- **Ask a security reporter who wrote privately** whether to name them, and how. Anyone who
  asks not to be named is left out.
- `SUMMARY*.md` lines carry no credits.

Do **not** put the download links, asset names or the rootfs file names in these files:
`notes-body.sh` appends that footer, because the rootfs content hash is only known at
build time.

## Keeping SUMMARY current

- Add the new version's section at the top **as part of publishing** (step 2 of
  [Publishing a version](#publishing-a-version)); `release-gate` fails when a ledger row
  has no section in `SUMMARY.md` or `SUMMARY.ja.md`. The two move together.
- One line per item, condensed from that version's notes, each starting with its area
  tag (`**[mirror]**` / `**[ミラー]**`). Upgrade steps stay in the notes and do not come
  here.
- The **CLI pins** line lists only the agent CLIs whose pin moved in that version;
  no line means nothing moved. Take the values from the build commit rather than
  from the prepared notes — a pin bump can land between writing them and publishing:
  `git show <build-commit>:workspace/Dockerfile | grep -E '^ARG (CLAUDE_CODE|OPENCODE|CODEX|COPILOT|AGY|CURSOR|KIRO|RTK)_VERSION='`
  diffed against the previous version's build commit.
- Only versions in `index.tsv` belong here. Notes exist for a couple of versions that
  were prepared and then never published (0.8.1, 0.12.5); the ledger, not the presence
  of a file, says what shipped.
- The file's own header is read by users (it ships in the guide), so maintainer
  instructions like these stay in this README.

## Rendering

```sh
# preview the exact release body
VERSION=0.3.0 ROOTFS=0acd1112b7b0 deploy/release/notes-body.sh

# re-render an already published release (notes are metadata, so this is allowed —
# unlike the assets, which are immutable)
VERSION=0.2.3 ROOTFS=0acd1112b7b0 deploy/release/notes-body.sh \
  | gh release edit v0.2.3 -R k-k1/agent-fleet-dist --notes-file -
```

Wrap the notes as usual: a release body turns every newline into a line break, so
`notes-body.sh` joins the lines of each paragraph and list item before publishing (the files
themselves, the guide's copy and the CHANGELOG render as ordinary Markdown).

`publish-dist.sh` renders the body itself and writes it to
`deploy/release/dist/RELEASE_NOTES-<version>.md`, so what was published can be
inspected afterwards.

## Publishing a version

Covered by the runbook in [docs/log/35 §35.8.2](../../../docs/log/35-packaging.md); the parts
that concern this directory:

1. Write `<version>.md` and `<version>.ja.md`. In the same PR, bring the front pages
   up to date: read `README*.md` and `dist-repo/README*.md` against the notes, and **look at
   every picture in `docs/img/`** beside the Console being released. Nothing else catches a
   stale one: the publish and the site only check that the files match, not what they show.
   Retake the ones that differ ([how](../../../console/scripts/shots/README.md)).
2. Add the version's section to `SUMMARY.md` and `SUMMARY.ja.md` (CLI pins read from
   the build commit, not from the notes — see
   [Keeping SUMMARY current](#keeping-summary-current)).
3. Append the row to `index.tsv` (version, publish date, build commit).
4. Run `deploy/release/gen-changelog.sh` and commit the regenerated
   `dist-repo/CHANGELOG*.md`.
5. Run `release-gate` on the commit you are about to publish (`gh workflow run release-gate.yml
   --ref <branch>`) and wait for it to pass. `publish-dist` refuses a commit with no green
   `release-gate` run for that exact sha, so run it after the notes, ledger and CHANGELOG
   commits are pushed, and before tagging: a defect the gate finds means a new commit.
6. Publish with `--seed` so the CHANGELOG reaches the dist repo. The only way past the
   gate check is the explicit `skip_release_gate_check` input, which is logged as a warning.
7. Once the publish run has succeeded, tag the commit it built `v<version>` in this repo and push the tag.

Steps 3, 4 and 7 exist because the version→commit mapping used to be recoverable only from
the `publish-dist` workflow runs' `head_sha`. Releases 0.1.0-0.2.3 were reconstructed
that way and tagged retroactively; keep the ledger and the tags current so that never
has to be repeated.

A patch release built from the last tag (`0.x.y+1`, a refreshed base image and Go toolchain
only) uses the same steps on a release branch: see
[docs/build/94](../../../docs/build/94-patch-release.md).
