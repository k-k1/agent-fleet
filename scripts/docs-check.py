#!/usr/bin/env python3
"""Structural checks over the documentation trees. Runs in CI
(.github/workflows/docs.yml) and locally with the same command.

The documentation splits by reader (ADR 0064): the product introduction is the root
README, `docs/` is for developers, `guide/` is the user guide. Only `guide/` is shipped
into containers, so the directory boundary *is* the distribution boundary. When that
boundary erodes, links break silently in the reader's copy, so the conventions are
machine-checked here rather than left to human review.

The checks:

  links      relative links resolve (anchors ignored); also the root's *.md files
  anchors    a #fragment points at a heading that exists (Console's slug rule in guide/,
             GitHub's elsewhere); living shelves, decisions/ and the root's *.md files
  closure    no link out of guide/ — the shipped tree is self-contained
  chapters   chapter numbers agree with the file name and with cross-reference labels
  index      every file on a living shelf is linked from that shelf's README (per language)
  lang       bilingual closure (en links to .md, ja to .ja.md) and the counterpart exists
  header     every file on a living shelf has front matter (audience / source_of_truth)
  vocab      reader-facing vocabulary and neutral Japanese headings
  polite     Japanese guide prose uses です・ます, and polite list items end in 。
  frozen     no link from a living shelf into docs/log/ (the frozen archive)
  ref        ref/ tables agree with the source of truth in code, and the ✓ marks match the
             translation; deployment decisions cover the required configuration inputs
  image      the workspace contents page (ref/workspace-image) matches workspace/Dockerfile
  settings   every personal settings tab in ref/settings points at a page under user/
  features   member rows of the feature catalogue point at a task page on the user/ shelf
  knowledge  the assistant knowledge covers the member rows of the feature catalogue
  notes      the operating policy shipped to every container names guide pages only by site URL,
             and the shipped copy only in its one fallback line
  site       every https://agent-fleet.org/docs/ URL in the policy, the topic notes, the
             assistant knowledge and Go strings maps to a guide page and heading
  tables     tables render as one block and use a consistent Japanese sentence style
  emphasis   GitHub renders ** as bold; Japanese particles and verbs follow it without stray spaces
  labels     a quoted bold label in user/ and admin/ exists in the Console's catalogue
  size       Japanese list items have a size limit; long guide chapters warn
  history    task pages (user/, ref/cli/ and the ref pages written for them) carry no ADR numbers, journal
             paths, issue numbers or dates, and their titles no preamble or trailing parenthesis

ref is checked at three levels. (a) Axis coverage: the agent columns cover the session
kind constants, the deployment rows cover the runtime profiles. (b) Row agreement:
every row that restates a Caps() field (CAPS_ROWS) must match exactly (not ⊇ — marking a
capability ✓ that is not set is the worst kind of lie), and every Caps field must be either
mapped or excused. Rows resting on code outside Caps()
(RTK artifacts, the image studio refusal) are derived the same way (DERIVED_ROWS). (c) Translation agreement: the ✓ marks are in the
same places in en and ja. Checking only that a translation exists does not stop a
translation whose content has drifted, and a capability table that is stale on one side
does the same harm as having two tables.

`--strict` promotes only the warnings a check opts in (check_vocab); other warnings, such as
the chapter size budget, stay warnings so `--strict` cannot go red on them.
"""

from __future__ import annotations

import argparse
import bisect
import json
import os
import re
import sys
import unicodedata
import urllib.parse
from dataclasses import dataclass, field

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))

# --- the two trees ------------------------------------------------------------
# The documentation splits by reader (ADR 0064). The product introduction is the root
# README; the other two are the trees checked here.
#
#   guide/ … the user guide. The only tree shipped into containers, and everyone gets
#            the same copy.
#   docs/  … for developers. Shipped to nobody (decisions / log / build / conventions).
#
# The whole point of the split is that the distribution boundary coincides with the
# directory boundary. A link from guide/ into docs/ is always broken in the reader's
# copy (check_closure).
DOCS = os.path.join(ROOT, "docs")
GUIDE = os.path.join(ROOT, "guide")
TREES = (GUIDE, DOCS)

# --- shelf classification -----------------------------------------------------
# Living = shelves that all the conventions apply to (header / lang / vocab / frozen /
# anchors). Shelf names are unique across both trees, so a shelf is identified without
# saying which tree it is in.
LIVING = ("user", "admin", "operate", "ref", "build")
# Reader-facing = shelves that must not use implementation vocabulary. operate/ is
# written for a reader at a terminal, so commands, paths and variables are fine there,
# and ref/ is the shelf that carries the mapping table itself (screen column = Console,
# implementation column = code); neither belongs here (CONVENTIONS §4).
READER_FACING = ("user", "admin")
# Shelves of the guide/ tree, i.e. what is shipped into containers. Not cut by role
# (ADR 0064).
GUIDE_SHELVES = ("user", "admin", "operate", "ref")
# Shelves the guide no longer has. Recognised only so that a pointer into one fails with
# "the shelf is gone" instead of passing as an unknown path no check looks at.
RETIRED_SHELVES = ("member",)
# Bilingual = English is authoritative (X.md), Japanese accompanies it (X.ja.md).
# decisions/ is not LIVING (an ADR is immutable, so it carries no front matter) but it is
# bilingual: as with the reader-based shelves, an English-only reader who cannot reach
# the reasoning behind a decision is the same gap.
BILINGUAL = LIVING + ("decisions",)
# Japanese-only = out of scope for the bilingual checks. log/ is the frozen archive.
JA_ONLY_DIRS = ("log",)

# Living files that are allowed to reference log/.
FROZEN_REF_ALLOWLIST: set[str] = {
    "docs/log/README.md",
}

LINK_RE = re.compile(r"(?<!!)\[([^\]]*)\]\(([^)\s]+)(?:\s+\"[^\"]*\")?\)")
# Front matter (YAML fenced by ---). Values must always be double-quoted: a
# `Source of truth` value contains colons and commas, e.g. "the commands are the scripts
# under deploy/, …".
FM_RE = re.compile(r"^---\n(.*?)\n---\s*\n", re.S)
FM_KEY_RE = re.compile(r'^([a-z_]+):\s*"(.*)"\s*$', re.M)
FM_KEYS = ("audience", "source_of_truth")
# Optional: the site's search index weights this value (docs/CONVENTIONS.md §3). A line
# FM_KEY_RE cannot read (unquoted) is dropped from the index without a sound, so it is an error.
FM_SEARCH_KEY = "search_keywords"
FM_SEARCH_LINE_RE = re.compile(r"^[ \t]*search_keywords[ \t]*:.*$", re.M)
FM_SEARCH_VALUE_RE = re.compile(r'^search_keywords: "([^"\\\n]*)"$')

# Implementation vocabulary that must not appear on reader-facing shelves. The brake
# that keeps those shelves written in the names shown on screen.
VOCAB_BANNED = (
    (re.compile(r"\bAF_[A-Z][A-Z0-9_]+"), "an env variable name"),
    (re.compile(r"\bkind=[a-z]"), "an internal kind identifier"),
    (re.compile(r"(?<![\w/])/api/[a-z]"), "an API path"),
    (re.compile(r"(?<![\w/])/internal/[a-z]"), "an internal API path"),
)
# Developer slang that leaks out of ADRs and commit messages. The glossary's words are
# instance (箱), S3 bucket (バケツ), copy / mirror (鏡), family (族) and tool (道具); these are checked
# on every guide/ shelf, operate/ and ref/ included, because a reader at a shell is still
# a reader. Compounds that are ordinary Japanese (ごみ箱, 受信箱, 空の箱) are excluded.
SLANG_BANNED = (
    (re.compile(r"(?<!ごみ)(?<!ゴミ)(?<!受信)(?<!空の)箱"), "「箱」(write インスタンス / マシン)"),
    (re.compile(r"バケツ"), "「バケツ」(write S3 Bucket)"),
    (re.compile(r"(?<!眼)鏡"), "「鏡」(write ミラー or 複製)"),
    (re.compile(r"(?<![家親民貴一水部])族"), "「族」(write ファミリー, or 系統 on the image pane)"),
    (re.compile(r"道具"), "「道具」(write ツール)"),
    # The guide-wide term pass replaced these (glossary.ja.md records the choices); each had
    # 0 hits in guide/ when it was added, so a hit is a regression, not an old page.
    (re.compile(r"待ち行列"), "「待ち行列」(write キュー)"),
    (re.compile(r"(?<![施解手])錠"), "「錠」(write ロック)"),
    (re.compile(r"金庫"), "「金庫」(write シークレットストア / パスワードマネージャー)"),
    (re.compile(r"試走"), "「試走」(write テスト生成)"),
    (re.compile(r"家系"), "「家系」(write 親子関係)"),
    (re.compile(r"封じ"), "「封じる」(write 暗号化する)"),
    (re.compile(r"打鍵"), "「打鍵」(write キー入力)"),
    (re.compile(r"予行"), "「予行」(write リハーサル / 復元テスト)"),
    (re.compile(r"身元"), "「身元」(write ID)"),
    (re.compile(r"重ね合わせ"), "「重ね合わせ」(write オーバーレイ)"),
    (re.compile(r"退役"), "「退役」(write アーカイブ)"),
    (re.compile(r"短命"), "「短命」(write 一時的な)"),
    (re.compile(r"名指"), "「名指す」(write 指定する)"),
    (re.compile(r"焼き直|焼く|焼いた"), "「焼く」(write ビルドする)"),
    (re.compile(r"建て直|建てる|建てた|建てて"), "「建てる」(write 構築する)"),
    (re.compile(r"文脈窓"), "「文脈窓」(write コンテキストウィンドウ)"),
    (re.compile(r"\b(?:GPU|engine|fleet's) box(?:es)?\b|\bwhich box\b|\bbuy(?:s|ing)? (?:a|the) box\b"),
     "\"box\" (write instance)"),
)
# The agent's own memory has one name (ref/glossary.md); these are the variants it replaced, which
# readers took for Agent Fleet memory or for a separate feature. The glossary names them on
# purpose, so it is exempt.
OWN_MEMORY_BANNED = (
    (re.compile(r"ネイティブメモリ|自前のメモリ"), "「ネイティブメモリ」「自前のメモリ」(write エージェント自身のメモリ)"),
    (re.compile(r"\bnative[ -]memory\b", re.I), "\"native memory\" (write the agent's own memory)"),
)
OWN_MEMORY_EXEMPT = ("ref/glossary.md", "ref/glossary.ja.md")
# The guide describes current behaviour only (CONVENTIONS section 4, "Writing conventions"): no release
# status and no "not yet verified" hedge, because open work and pending live checks live in
# issues. The phrases are narrow on purpose: "unverified" and "not confirmed" are also product
# terms (the self-declared app name, the "reset not confirmed" chip, `unverified` in af-memory),
# and a Japanese "確かめていません" is ordinary prose, so only the phrases that can mean
# "nobody has tested this" are listed.
UNTESTED_NOTE_BANNED = (
    (re.compile(
        r"\bnot\s+yet\s+(?:been\s+)?(?:verified|confirmed|released)\b"
        r"|\b(?:has|have|had)\s+not\s+been\s+(?:verified|confirmed)\b"
        r"|\bnot\s+verified\s+(?:that|against)\b|\buntested\b"
        r"|\buntil\b[^.\n]*\b(?:has|have)\s+been\s+verified\b", re.I),
     "release status or an untested hedge"),
    (re.compile(r"未リリース|リリースされていません|まだ検証|まだ試していません|での確認(?:が|は)まだ|確認は残っています"),
     "release status or an untested hedge"),
)


@dataclass
class Findings:
    errors: list[str] = field(default_factory=list)
    warns: list[str] = field(default_factory=list)

    def error(self, msg: str) -> None:
        self.errors.append(msg)

    def warn(self, msg: str) -> None:
        self.warns.append(msg)


def rel(path: str) -> str:
    """Repository-relative path (`guide/user/start/quickstart.md`).

    With two trees, returning only the shelf leaves `README.md` ambiguous about which
    tree it belongs to. Error messages stay in a form that can be handed straight to
    `git`.
    """
    return os.path.relpath(path, ROOT).replace(os.sep, "/")


def tree(relpath: str) -> str:
    """`guide` or `docs`. This is what decides whether a file is shipped."""
    return relpath.split("/", 1)[0]


def shelf(relpath: str) -> str:
    """Shelf name (`user` / `build` / `log` …). Empty for a file directly in a tree."""
    parts = relpath.split("/")
    return parts[1] if len(parts) > 2 else ""


def is_ja(relpath: str) -> bool:
    return relpath.endswith(".ja.md")


def counterpart(relpath: str) -> str:
    """Swap between the en and ja file names."""
    if is_ja(relpath):
        return relpath[: -len(".ja.md")] + ".md"
    return relpath[: -len(".md")] + ".ja.md"


def all_docs() -> list[str]:
    out = []
    for base in TREES:
        for dirpath, dirnames, filenames in os.walk(base):
            dirnames[:] = [d for d in dirnames if not d.startswith(".")]
            for name in filenames:
                if name.endswith(".md"):
                    out.append(os.path.join(dirpath, name))
    return sorted(out)


def root_docs() -> list[str]:
    """The Markdown files directly in the repository root (SECURITY.md, CONTRIBUTING.md …).

    They belong to neither tree, so only the checks that need no shelf run on them: links
    and anchors. They are read on GitHub, and SECURITY.md is what an operator reads
    before choosing a deployment, so a dead link there is not cosmetic.
    """
    return sorted(
        os.path.join(ROOT, name)
        for name in os.listdir(ROOT)
        if name.endswith(".md") and os.path.isfile(os.path.join(ROOT, name))
    )


def bilingual_scope(relpath: str) -> bool:
    s = shelf(relpath)
    if s in JA_ONLY_DIRS:
        return False
    if not s:  # directly in a tree: only README / CONVENTIONS are bilingual
        return os.path.basename(relpath).split(".")[0] in ("README", "CONVENTIONS")
    return s in BILINGUAL


# --- checks -------------------------------------------------------------------


def check_links(files: list[str], f: Findings) -> None:
    for path in files:
        src = rel(path)
        body = strip_code(read(path))
        for m in LINK_RE.finditer(body):
            target = m.group(2)
            # A leading "/" is a site-absolute URL (e.g. an example of the open link
            # the Console returns), not a path inside the repository.
            if target.startswith(("http://", "https://", "mailto:", "#", "/")):
                continue
            target = target.split("#", 1)[0]
            if not target:
                continue
            resolved = os.path.normpath(
                os.path.join(os.path.dirname(path), target)
            )
            # Targets outside docs (../../deploy/... and the like) are resolved by the
            # same rule.
            if os.path.exists(resolved):
                continue
            f.error(f"{src}: broken link -> {m.group(2)}")


# --- anchors ------------------------------------------------------------------

INLINE_MARKUP = (
    (re.compile(r"\[([^\]]*)\]\([^)]*\)"), r"\1"),  # a link keeps only its visible text
    (re.compile(r"\*\*([^*]*)\*\*"), r"\1"),
    (re.compile(r"\*([^*]*)\*"), r"\1"),
)
HEADING_RE = re.compile(r"^(#{1,6})\s+(.*?)\s*$", re.M)


def heading_text(raw: str) -> str:
    """Build, from a heading line, the same string a browser sees as `textContent`.

    Code spans are set aside first: their content is literal, so `` `[a](b)` `` keeps
    `[a](b)` rather than being read as a link.
    """
    spans: list[str] = []

    def hold(m: re.Match[str]) -> str:
        code = m.group(2).replace("\n", " ")
        if code.startswith(" ") and code.endswith(" ") and code.strip():
            code = code[1:-1]  # CommonMark strips one space from each side
        spans.append(code)
        return f"\0{len(spans) - 1}\0"

    raw = CODE_SPAN_RE.sub(hold, raw)
    for pattern, repl in INLINE_MARKUP:
        raw = pattern.sub(repl, raw)
    return re.sub("\0(\\d+)\0", lambda m: spans[int(m.group(1))], raw)


def console_slug(text: str) -> str:
    """The id the Console assigns to a heading. This is not GitHub's rule.

    The source of truth is `slug()` in `console/src/lib/filemeta.ts`: lowercase and trim,
    drop everything that is not a letter, digit, space or hyphen, and collapse a *run* of
    spaces into a single hyphen.

    GitHub emits one hyphen per space, so the two rules disagree on any
    heading containing a symbol surrounded by spaces, such as `—` or `/` (`a — b` is
    `a-b` in the Console and `a--b` on GitHub).

    Which rule wins was decided by measurement: across the repository, 52 links resolve
    only under the Console rule and 10 only under GitHub's. The Console is also where
    readers open the guide (`Source of truth` is the Console), so it takes both the
    majority and the reader.
    """
    t = text.lower().strip()
    t = "".join(
        c for c in t if unicodedata.category(c)[0] in ("L", "N") or c in " -"
    )
    return re.sub(r"\s+", "-", t)


# GitHub's heading ids (github-slugger, script/generate-regex.js): lowercase and trim,
# keep letters, marks, decimal and letter numbers, connector punctuation such as `_`,
# `-` and spaces, drop everything else, and emit one hyphen per space. Fullwidth
# parentheses `（）` and `・` are dropped like any other punctuation (measured against
# the ids GitHub rendered for every docs/ heading with a non-ASCII character: 6,453 of
# 6,455 match; the two misses contain `<…>`, which GitHub renders as an HTML tag).
GITHUB_KEEP_CATEGORIES = ("Lu", "Ll", "Lt", "Lm", "Lo", "Mn", "Mc", "Me", "Nd", "Nl", "Pc")
# Symbols (So) that are Alphabetic, which github-slugger keeps: circled and squared
# Latin letters (Ⓐ, ⓘ, 🄰 …). Python's unicodedata has no Alphabetic property.
GITHUB_KEEP_SYMBOLS = re.compile("[\u24b6-\u24e9\U0001f130-\U0001f149\U0001f150-\U0001f169\U0001f170-\U0001f189]")


def github_slug(text: str) -> str:
    t = text.lower().strip()
    t = "".join(
        c
        for c in t
        if c in " -"
        or unicodedata.category(c) in GITHUB_KEEP_CATEGORIES
        or GITHUB_KEEP_SYMBOLS.match(c)
    )
    return t.replace(" ", "-")


def heading_slugs(path: str, on_github: bool = False) -> set[str]:
    """The document's heading ids, built with the rule of whatever renders `path`.

    The rule is decided by the destination tree, unless `on_github` says the link is
    followed on GitHub whatever it points at (a link from a repository-root file). `guide/` is opened by readers in the
    container's Console, so it uses the Console's `slug()`; `docs/` and files at the
    repository root (CONTRIBUTING.md and the like) are only ever read on GitHub, so they
    use github-slugger. Applying one rule to both reports anchors that are correct on
    GitHub, such as `CONTRIBUTING.md#commits--prs`, as broken — which is what happened.

    Only fenced blocks are removed, so that a `#` line inside one is not read as a
    heading. Inline code stays: both renderers keep its text in the id
    (`` (`console/src/`) `` gives `consolesrc`), and `heading_text` drops the backticks.
    `FENCE_RE` cannot be used here: it pairs any two ``` runs, including the delimiters
    of an inline code span, and does not know `~~~` fences.
    """
    rule = (
        console_slug
        if path.startswith(GUIDE + os.sep) and not on_github
        else github_slug
    )
    return {
        rule(heading_text(m.group(2)))
        for m in HEADING_RE.finditer(strip_fenced_blocks(read(path)))
    }


def check_anchors(files: list[str], f: Findings) -> None:
    """Does a `#fragment` point at a heading that exists in the destination file?

    `check_links` only checks that the file exists and ignores the anchor, so "the page
    opens but lands somewhere else" — indistinguishable from a broken link to the reader
    — used to pass unnoticed.
    """
    for path in files:
        src = rel(path)
        # decisions/ is not living (no front matter), but an ADR's anchors are read on
        # GitHub like any other; log/ is the frozen archive and is left as written. A
        # file in the repository root has no shelf and is always checked.
        if "/" in src and shelf(src) not in LIVING + ("decisions",):
            continue
        for m in LINK_RE.finditer(strip_code(read(path))):
            target = m.group(2)
            if target.startswith(("http://", "https://", "mailto:", "/")):
                continue
            if "#" not in target:
                continue
            p, _, frag = target.partition("#")
            if not frag:
                continue
            dest = (
                path
                if not p
                else os.path.normpath(os.path.join(os.path.dirname(path), p))
            )
            if not dest.endswith(".md") or not os.path.exists(dest):
                continue  # a missing file is check_links' business
            # A root file is read on GitHub, so its link into guide/ lands on the id
            # GitHub renders, not the Console's.
            on_github = "/" not in src
            if frag in heading_slugs(dest, on_github):
                continue
            who = (
                "Console"
                if dest.startswith(GUIDE + os.sep) and not on_github
                else "GitHub"
            )
            f.error(
                f"{src}: anchor with no matching heading -> {target}"
                f" (does not match the id {who} assigns)"
            )


# --- closure of the shipped tree ----------------------------------------------

# Links that may point out of guide/ (prefix -> reason).
# State the reason explicitly. Before adding one, confirm that the reader can actually
# reach the target from inside the container; if they cannot, it is not an exception but
# a link to fix.
_RUNBOOK_REASON = (
    "a runbook sits next to what it operates and is part of the release bundle itself. "
    "deploy/release/stage-docs.sh copies it into operate/runbooks/ when shipping and "
    "rewrites this link to point there, so it stays live both ways: deploy/ on GitHub, "
    "runbooks/ in the container"
)
_RELEASES_REASON = (
    "the release history stays next to the dist repo's release bodies it is rendered "
    "into. deploy/release/stage-docs.sh copies SUMMARY*.md and every published "
    "version's notes into ref/releases/ when shipping and rewrites this link to point "
    "there (and fails the build on a link that would be dead in the copy)"
)
# Listed as individual paths. This used to be the prefix `deploy/`, which exempted the
# six links to `deploy/compose/.env.example` along with the five runbooks that are
# actually rewritten, leaving links that are dead inside the shipped tree reported as
# green. An exception is only kept in a form that explains, one by one, why the target
# is reachable.
CLOSURE_EXEMPT: dict[str, str] = {
    "deploy/compose/README.md": _RUNBOOK_REASON,
    "deploy/native/README.md": _RUNBOOK_REASON,
    "deploy/local/README-wsl.md": _RUNBOOK_REASON,
    "deploy/aws/ecs/README.md": _RUNBOOK_REASON,
    "deploy/aws/ec2-single/README.md": _RUNBOOK_REASON,
    "deploy/kubernetes/README.md": _RUNBOOK_REASON,
    "deploy/release/notes/SUMMARY.md": _RELEASES_REASON,
    "deploy/release/notes/SUMMARY.ja.md": _RELEASES_REASON,
}


def check_closure(files: list[str], f: Findings) -> None:
    """Is the shipped tree (guide/) self-contained — not one link pointing outside it?

    This was the real cause of readers reporting "lots of broken links". `check_links`
    only checks existence in the repository, so a link from `guide/` into the developer
    tree `docs/` passes green. But what the reader opens is the tree shipped into the
    container, and `docs/` is not there. A whole family of links that exist in the
    repository yet always break in the reader's copy survived that way.

    Prose mentions are out of scope: only links are checked. Writing "the mechanism is
    described in the developer documentation" is correct; making it clickable is the
    error.
    """
    for path in files:
        src = rel(path)
        if tree(src) != "guide":
            continue
        for m in LINK_RE.finditer(strip_code(read(path))):
            target = m.group(2)
            if target.startswith(("http://", "https://", "mailto:", "#", "/")):
                continue
            p = target.split("#", 1)[0]
            if not p:
                continue
            dest = os.path.normpath(os.path.join(os.path.dirname(path), p))
            if dest == GUIDE or dest.startswith(GUIDE + os.sep):
                continue
            out = os.path.relpath(dest, ROOT).replace(os.sep, "/")
            if out in CLOSURE_EXEMPT:
                continue
            f.error(
                f"{src}: points outside the shipped tree -> {target} ({out})"
                " — only guide/ is shipped into containers, so this breaks for the reader"
            )


# --- chapter numbers ----------------------------------------------------------

CHAPTER_FILE_RE = re.compile(r"^(\d{2})-")
# The "NN." of an H1, and the "NN <chapter name>" of a cross-reference label in the body.
# Both must give the same number.
H1_NUM_RE = re.compile(r"^#\s+(\d{1,2})\.\s")
LABEL_NUM_RE = re.compile(r"^(\d{1,2})[.\s]")


def chapter_of(relpath: str) -> str | None:
    m = CHAPTER_FILE_RE.match(os.path.basename(relpath))
    return m.group(1) if m else None


def check_chapters(files: list[str], f: Findings) -> None:
    """Do the chapter numbers agree with each other?

    A numbered file has a numbered H1 and is referred to from other chapters as
    "NN <chapter name>". When the three disagree, the reader sees "11 Troubleshooting"
    in the index and "09. Troubleshooting" on the page — which happened, with
    `09-collaboration` and `11-troubleshooting` both claiming 09. The numbers are the
    table of contents, not decoration, so they are reconciled mechanically with the file
    name as the source of truth.
    """
    numbers = {rel(p): chapter_of(rel(p)) for p in files}
    for path in files:
        src = rel(path)
        if shelf(src) not in LIVING:
            continue
        want = numbers[src]
        body = read(path)
        # Front matter comes first, so the H1 is the first `# ` line, not the first line.
        h1 = next((ln for ln in body.splitlines() if ln.startswith("# ")), "")
        got = H1_NUM_RE.match(h1)
        if want and not got:
            f.error(f"{src}: H1 has no chapter number (start it with \"# {want}. …\")")
        elif want and got.group(1).zfill(2) != want:
            f.error(
                f"{src}: H1 chapter number differs from the file name"
                f" (H1={got.group(1)} / file name={want})"
            )
        elif not want and got:
            f.error(
                f"{src}: unnumbered file carries a chapter number (H1={got.group(1)})"
            )
        # Does the cross-reference label "NN <chapter name>" match the number of the
        # chapter it points at?
        for m in LINK_RE.finditer(strip_code(body)):
            label, target = m.group(1), m.group(2).split("#", 1)[0]
            lm = LABEL_NUM_RE.match(label.strip())
            if not lm or not target.endswith(".md"):
                continue
            dest = os.path.normpath(os.path.join(os.path.dirname(path), target))
            if not os.path.exists(dest):
                continue  # check_links' business
            dest_num = chapter_of(rel(dest))
            if dest_num and lm.group(1).zfill(2) != dest_num:
                f.error(
                    f"{src}: wrong chapter number in a cross-reference"
                    f" -> [{label}]({target}) (the target is {dest_num})"
                )


def check_index(files: list[str], f: Findings) -> None:
    """Does each living shelf's README link every file on the shelf?

    The README is the shelf's table of contents. `check_chapters` reconciles the numbers
    of the rows that exist, but a chapter added without a row is invisible to it and was
    only ever found by a reader. Each language is checked against its own README
    (`README.md` for X.md, `README.ja.md` for X.ja.md).
    """
    present = {rel(p) for p in files}
    missing: set[str] = set()
    for path in files:
        src = rel(path)
        name = os.path.basename(src)
        if shelf(src) not in LIVING or src.count("/") != 2 or name.startswith("README."):
            continue
        index = os.path.join(os.path.dirname(src), "README.ja.md" if is_ja(src) else "README.md")
        if index not in present:
            if index not in missing:
                missing.add(index)
                f.error(f"{src}: the shelf has no index {index} to list it")
            continue
        index_path = os.path.join(ROOT, index)
        linked = {
            os.path.normpath(os.path.join(os.path.dirname(index_path), m.group(2).split("#", 1)[0]))
            for m in LINK_RE.finditer(strip_code(read(index_path)))
        }
        if os.path.normpath(path) not in linked:
            f.error(f"{src}: not linked from the shelf index {index}")


def check_lang(files: list[str], f: Findings) -> None:
    present = {rel(p) for p in files}
    for path in files:
        src = rel(path)
        if not bilingual_scope(src):
            continue
        mate = counterpart(src)
        if mate not in present:
            f.error(f"{src}: no translation ({mate} is required)")
        body = strip_code(read(path))
        for m in LINK_RE.finditer(body):
            target = m.group(2).split("#", 1)[0]
            if target.startswith(("http://", "https://", "mailto:")) or not target:
                continue
            if not target.endswith(".md"):
                continue
            dest = os.path.normpath(os.path.join(os.path.dirname(path), target))
            if not any(dest.startswith(b + os.sep) for b in TREES):
                continue  # outside both trees (deploy/ etc.) there is no language
            dest_rel = rel(dest)
            if not bilingual_scope(dest_rel):
                continue  # both languages point at the same target on a ja-only shelf
            # The language switcher right after the H1 is the one legitimate
            # cross-language link.
            if dest_rel == mate:
                continue
            if is_ja(src) != is_ja(dest_rel):
                want = counterpart(dest_rel)
                f.error(
                    f"{src}: link crosses languages -> {target} (point at {want})"
                )


def front_matter(path: str) -> dict[str, str] | None:
    """The leading YAML front matter as key -> value, or None if there is none.

    The Console splits front matter off from the body and renders it in a metadata frame
    (`splitYamlFrontMatter` in `console/src/features/viewer/MarkdownView.tsx`), so the
    lines meant for machines never mix into the prose. This reads it as structure too,
    not by string matching.
    """
    m = FM_RE.match(read(path))
    if m is None:
        return None
    return dict(FM_KEY_RE.findall(m.group(1)))


def is_shelf_readme(relpath: str) -> bool:
    return os.path.basename(relpath) in ("README.md", "README.ja.md")


def check_header(files: list[str], f: Findings, strict: bool) -> None:
    """Does every file on a living shelf have front matter?

    `source_of_truth` alone may be inherited from the shelf README. Where every page of a
    shelf would carry a word-for-word identical value, writing it on each page repeats one
    sentence many times — boilerplate carrying no information for the reader. Where the value differs per file, as in `guide/ref/`
    (all 10 differ) and `guide/operate/`, it is what tells a reader who meets a
    contradiction which side to believe, so it is written in each file.
    """
    defaults: dict[tuple[str, bool], dict[str, str]] = {}
    for path in files:
        src = rel(path)
        if shelf(src) in LIVING and is_shelf_readme(src):
            defaults[(shelf(src), is_ja(src))] = front_matter(path) or {}

    for path in files:
        src = rel(path)
        if shelf(src) not in LIVING:
            continue
        fm = front_matter(path)
        if fm is None:
            f.error(
                f"{src}: no front matter at the top of the file"
                " (fence it with --- and give audience / source_of_truth)"
            )
            continue
        inherited = (
            {} if is_shelf_readme(src)
            else defaults.get((shelf(src), is_ja(src)), {})
        )
        for key in FM_KEYS:
            if key in fm:
                continue
            if key == "source_of_truth" and key in inherited:
                continue  # the shelf README declares it on their behalf
            f.error(f"{src}: front matter has no {key}")
        m = FM_RE.match(read(path))
        lines = FM_SEARCH_LINE_RE.findall(m.group(1)) if m else []
        if len(lines) > 1:
            f.error(f"{src}: {FM_SEARCH_KEY} appears more than once")
        for line in lines[:1]:
            # Judge the raw line: FM_KEY_RE reads across newlines and keeps only the last of
            # a duplicated key, so it would accept lines the index then drops.
            v = FM_SEARCH_VALUE_RE.match(line.rstrip("\r"))
            if v is None:
                f.error(f"{src}: {FM_SEARCH_KEY} must be one double-quoted line starting at column 0")
            elif not [w for w in v.group(1).split(",") if w.strip()]:
                f.error(f"{src}: {FM_SEARCH_KEY} is empty")


def check_vocab(files: list[str], f: Findings, strict: bool) -> None:
    for path in files:
        src = rel(path)
        if tree(src) == "guide" and is_ja(src) and src != "guide/ref/glossary.ja.md":
            check_japanese_wording(src, read(path), f)
        sh = shelf(src)
        if sh not in GUIDE_SHELVES:
            continue
        body = strip_code(read(path))
        banned = list(SLANG_BANNED)
        if sh in READER_FACING:
            banned += list(VOCAB_BANNED)
        g = os.path.relpath(path, GUIDE).replace(os.sep, "/")
        if g not in OWN_MEMORY_EXEMPT:
            banned += list(OWN_MEMORY_BANNED)
        for pattern, label in UNTESTED_NOTE_BANNED:
            hit = pattern.search(body)
            if hit:
                f.error(f"{src}: {label} ({hit.group(0)}); open work belongs in an issue")
        # A task page is written to the current rules, so a hit there is an error even
        # without --strict; the old chapters only warn until they are rewritten.
        task = any(g.startswith(t) for t in TASK_PAGES)
        for pattern, label in banned:
            hit = pattern.search(body)
            if hit:
                msg = (
                    f"{src}: {label} appears on a reader-facing shelf"
                    f" ({hit.group(0)})"
                )
                (f.error if strict or task else f.warn)(msg)


# --- the polite style of the Japanese guide (CONVENTIONS §11) ----------------
# The Japanese guide is written in the polite style (です・ます調). A section translated or
# written in a hurry lands in the plain style and nobody notices in review, because each
# sentence reads fine alone; only the switch against the rest of the page jars.

# A sentence ending that counts as polite.
POLITE_END_RE = re.compile(
    r"(?:です|ます|ません|ました|でした|ましょう|でしょう|ください|ませんか|ですか|ますか|でしょうか)$"
)
# A plain-form predicate: a verb in the dictionary, た or ない form, an adjective, or the
# copula だ / である. Checked after POLITE_END_RE, which already took ます / です / ください.
# The past forms count too: 終わった, しなかった, よかった.
# A noun ending (体言止め: "…の一覧。", "…していること。", "これは必要。") is not detected: in a
# list it is a fragment, and telling a plain noun-ended sentence from one needs a parser;
# flagging every noun ending was hundreds of false positives. Review catches those.
# A counter ("値は 1 つ") and the noun かた ("動きかた") end like a verb and are not one.
PLAIN_END_RE = re.compile(r"(?:[うくすぬむぶぐるだ]|(?<!\d )(?<!\d)つ|(?<!か)た|い)$")
# Nouns made from a verb stem end in い like an adjective ("設定の違い"), and a noun ending is
# not checked (above). Only the ones that can end a sentence in the guide are listed; there is
# no telling 違い from 高い without a dictionary.
NOUN_I_RE = re.compile(r"(?:違|扱|使|払|狙|願|伝|迷|戦|行|争|集|誘|伺)い$")
STYLE_LIST_RE = re.compile(r"[ \t]*(?:[-*+]|\d+[.)])[ \t]+")
# An image's alt text describes the screenshot, not a sentence of the page.
STYLE_IMAGE_RE = re.compile(r"!\[[^\]]*\]\([^)]*\)")
STYLE_LINK_RE = re.compile(r"\[([^\]]*)\]\([^)]*\)")
STYLE_HTML_RE = re.compile(r"<[^>]+>")
# Innermost quotation; applied until nothing changes, so nested quotes go too.
STYLE_QUOTE_RE = re.compile(r"「[^「」]*」|『[^『』]*』")
STYLE_LITERAL_RE = re.compile(STYLE_QUOTE_RE.pattern + r'|“[^“”]*”|"[^"\n]*"')
STYLE_QUOTE_PREFIX_RE = re.compile(r"^(?: {0,3}>[ \t]?)+", re.M)
STYLE_TRAIL_PAREN_RE = re.compile(r"(?:（[^（）]*）|\([^()]*\))$")
# Sentences that stay in the short form on purpose, keyed by guide-relative path and a
# fragment of the sentence's end. Each one says why.
POLITE_EXEMPT: dict[tuple[str, str], str] = {}
STYLE_BOLD_LEAD_RE = re.compile(r"^\*\*[^*]+\*\*(?:（[^（）]*）|\([^()]*\))?")
STYLE_CONTROL_RE = re.compile(r"^\[[ xX]\]|^(?:\[[^\]]*\]\([^)]*\)|X)\s*[：:]")


def style_source(body: str) -> str:
    """Prose outside front matter, comments and fences, with physical lines preserved."""
    body = FM_RE.sub(lambda m: "\n" * m.group().count("\n"), body, count=1)
    body = re.sub(r"<!--.*?-->", lambda m: "\n" * m.group().count("\n"), body, flags=re.S)
    body = strip_fenced_blocks(body, quoted=True)
    return STYLE_QUOTE_PREFIX_RE.sub("", body)


def unquote_style(text: str, replacement: str, quotes: re.Pattern[str] = STYLE_QUOTE_RE) -> str:
    while True:
        cleaned = quotes.sub(lambda m: replacement + "\n" * m.group().count("\n"), text)
        if cleaned == text:
            return cleaned
        text = cleaned


# Match unambiguous forms. Context-dependent words such as 行 and 枠 also name legitimate
# table rows and quota/slot concepts, so the rule uses specific UI phrases where possible.
SECOND_WAVE_WORDING = tuple((re.compile(pattern), prefer) for pattern, prefer in (
    (r"配備", "デプロイメント / デプロイ"),
    (r"既定", "デフォルト"),
    (r"掃除", "クリーンアップ"),
    (r"畳[むまみめん]", "折りたたむ"),
    (r"サインイン方式", "サインイン方法"),
    (r"資格情報の扱い", "認証情報の扱い"),
    (r"モデルのルート", "モデル経路"),
    (r"要(?:る|ら|り|っ)", "必要 / 不要"),
    (r"断(?:る|ら|り|っ|れ)", "拒否する / 利用できない"),
    (r"訊|たずね", "問い合わせる / 確認する"),
    (r"(?:制約|リスク|コスト|負担|手間)を引き受け", "許容する / 前提とする"),
    (r"持ち物|持ち主", "所有者 / オーナー"),
    (r"命令を取り下げ", "命令を無効化する"),
    (r"ひとりでに", "自動で"),
    (r"面倒を見", "管理する / 監視する"),
    (r"大もと", "ルート / 親"),
    (r"天井", "上限"),
    (r"(?<!同)窓(?!口|辺)", "ウィンドウ"),
    (r"代償", "影響 / トレードオフ"),
    (r"見かた|分けかた|付けかた|しかた", "確認方法 / 構成方法 / 命名規則 / 手順"),
    (r"ふだん|たいてい|わざと|いっしょに", "通常 / 多くの場合 / 意図的に / 同時に"),
    (r"(?:リポジトリ|セッション|プロファイル)(?:の)?行(?![為動先きう])", "項目 / エントリ"),
    (r"既に|無い", "すでに / ない"),
    (r"あなた", "omit the subject or name the role"),
))


def check_japanese_wording(src: str, body: str, f: Findings) -> None:
    body = CODE_SPAN_RE.sub(lambda m: "\n" * m.group().count("\n") + " ", style_source(body))
    body = "".join(unquote_style(block, "Q", STYLE_LITERAL_RE)
                   for block in re.split(r"(\n[ \t]*\n)", body))
    for line, raw in enumerate(body.splitlines(), 1):
        prose = STYLE_IMAGE_RE.sub(" ", raw)
        prose = STYLE_LINK_RE.sub(r"\1", prose)
        prose = STYLE_HTML_RE.sub(" ", prose).replace("*", "")
        if re.match(r"^ {0,3}#{1,6}[ \t]+", prose) and prose.rstrip(" #\t").endswith(("？", "?")):
            f.error(f"{src}:{line}: casual question heading; use a neutral heading (CONVENTIONS §11)")
        for pattern, prefer in SECOND_WAVE_WORDING:
            hit = pattern.search(prose)
            if hit:
                f.error(f"{src}:{line}: deprecated wording ({hit.group()}); prefer {prefer} (CONVENTIONS §11)")


def style_blocks(body: str) -> list[tuple[int, str, bool]]:
    """(first line, text, is a list item) for each prose block of a Japanese page.

    Front matter, fences, tables, headings and HTML are dropped; blockquotes (GitHub alerts)
    are prose and kept. Line breaks inside a block are joined without a space, the way a
    Japanese paragraph renders.
    """
    lines = style_source(body).split("\n")
    out: list[tuple[int, str, bool]] = []
    cur: list[str] = []
    start, item = 0, False

    def flush() -> None:
        if cur:
            out.append((start, "".join(cur), item))
        cur.clear()

    for i, line in enumerate(lines):
        s = line.strip()
        if not s or s.startswith(("|", "#", "<", "[!")) or re.fullmatch(r"[-*_ ]{3,}", s):
            flush()
            continue
        lm = STYLE_LIST_RE.match(line)
        if lm:
            flush()
            start, item = i + 1, True
            cur.append(line[lm.end():].strip())
        else:
            if not cur:
                start, item = i + 1, False
            elif cur[-1][-1:].isascii() and s[:1].isascii():
                cur.append(" ")
            cur.append(s)
    flush()
    return out


def style_text(text: str, item: bool = False, *, lead_in: bool = False) -> str:
    t = CODE_SPAN_RE.sub("X", text)
    t = STYLE_HTML_RE.sub("", t)
    # Checklists record state; link and command lists describe their target in short form.
    if item and STYLE_CONTROL_RE.match(t):
        return ""
    # A bold lead-in ("**秘密は表示しない。** 本文") is the label of what follows, not prose.
    if lead_in:
        t = STYLE_BOLD_LEAD_RE.sub("", t.lstrip(), count=1)
    t = STYLE_IMAGE_RE.sub("", t)
    t = STYLE_LINK_RE.sub(r"\1", t)
    return unquote_style(t, "Q").replace("*", "").strip()


def sentence_ending(text: str) -> str:
    s = text.strip()
    prev = None
    while prev != s:
        prev = s
        m = STYLE_TRAIL_PAREN_RE.search(s)
        # A sentence wholly in parentheses is checked by its inside.
        s = (s[:m.start()].rstrip() or m.group(0)[1:-1].strip()) if m else s
        if s.count("（") < s.count("）") or s.count("(") < s.count(")"):
            s = s.rstrip("）) ")
    return s


def plain_sentences(text: str, item: bool) -> list[str]:
    """The 。-terminated sentences of one block whose ending is not polite."""
    out = []
    for piece in style_text(text, item, lead_in=True).split("。")[:-1]:
        s = sentence_ending(piece)
        if not s or not re.search(r"[぀-ヿ一-鿿]", s):
            continue
        if not POLITE_END_RE.search(s) and PLAIN_END_RE.search(s) and not NOUN_I_RE.search(s):
            out.append(s)
    return out


def periodless_polite_ending(text: str) -> str:
    prose = style_text(text, item=True)
    if prose.endswith("。"):
        return ""
    # Parenthetical punctuation does not terminate the enclosing sentence.
    ending = sentence_ending(prose).rsplit("。", 1)[-1].strip()
    return ending if POLITE_END_RE.search(ending) else ""


def check_polite(files: list[str], f: Findings) -> None:
    """Does every sentence of the Japanese guide end in the polite style?

    Polite list items also need a final 。. Short forms are allowed in table cells,
    headings, fragments, checklist items, the description after
    "：" in a link list, and quoted text (「…」 and code).
    """
    used: set[tuple[str, str]] = set()
    for path in files:
        src = rel(path)
        if tree(src) != "guide" or not is_ja(src):
            continue
        g = os.path.relpath(path, GUIDE).replace(os.sep, "/")
        for line, text, item in style_blocks(read(path)):
            violations = [(s, False) for s in plain_sentences(text, item)]
            if item and (ending := periodless_polite_ending(text)):
                violations.append((ending, True))
            for s, missing_period in violations:
                key = next((k for k in POLITE_EXEMPT if k[0] == g and s.endswith(k[1])), None)
                if key:
                    used.add(key)
                    continue
                if missing_period:
                    f.error(f"{src}:{line}: polite list item lacks a final 。 (…{s[-30:]}) (CONVENTIONS §11)")
                else:
                    f.error(f"{src}:{line}: a sentence in the plain style (…{s[-30:]}。); write です・ます (CONVENTIONS §11)")
    for key in POLITE_EXEMPT:
        if key not in used:
            f.error(f"POLITE_EXEMPT: {key} matches no sentence any more; remove it")


def check_frozen(files: list[str], f: Findings) -> None:
    for path in files:
        src = rel(path)
        if shelf(src) not in LIVING:
            continue
        if src in FROZEN_REF_ALLOWLIST:
            continue
        for m in LINK_RE.finditer(strip_code(read(path))):
            target = m.group(2)
            dest = os.path.normpath(os.path.join(os.path.dirname(path), target))
            if dest.startswith(os.path.join(DOCS, "log")):
                f.error(
                    f"{src}: references the frozen archive log/ -> {target}"
                    " (copy the fact into a current document instead)"
                )


# --- check the ref/ axes against the source of truth in code -------------------


def source_kinds() -> set[str]:
    path = os.path.join(
        ROOT, "workspace", "agent", "internal", "session", "session.go"
    )
    body = read(path)
    return set(re.findall(r'^\s*Kind\w+\s*=\s*"([a-z]+)"', body, re.M))


def source_caps() -> dict[str, set[str]]:
    """kind -> the set of field names its Caps() sets to true (a Tri field: to agents.TriYes).

    The documented kinds come from session's kind declarations. For each kind, the Caps()
    method under workspace/agent/internal/agents/<kind>/ is the source of truth for its
    capabilities. Runtime packages can land before the kind is declared.
    """
    base = os.path.join(ROOT, "workspace", "agent", "internal", "agents")
    out: dict[str, set[str]] = {}
    if not os.path.isdir(base):
        return out
    for kind in sorted(source_kinds()):
        d = os.path.join(base, kind)
        if not os.path.isdir(d):
            continue
        fields: set[str] = set()
        for name in sorted(os.listdir(d)):
            if not name.endswith(".go") or name.endswith("_test.go"):
                continue
            body = read(os.path.join(d, name))
            for m in re.finditer(r"\)\s*Caps\(\)\s*(?:agents\.)?Caps\s*\{", body):
                # The method body runs to the first "\n}". Caps only returns a plain
                # struct literal, so that is both sufficient and free of false hits.
                end = body.find("\n}", m.end())
                blk = body[m.end() : end if end > 0 else len(body)]
                fields |= set(re.findall(r"(\w+)\s*:\s*(?:true|agents\.TriYes)\b", blk))
        if fields:
            out[kind] = fields
    return out


def source_caps_fields() -> list[str]:
    """Field names of the agents.Caps struct (bool and Tri), in declaration order."""
    path = os.path.join(ROOT, "workspace", "agent", "internal", "agents", "agents.go")
    if not os.path.exists(path):
        return []
    m = re.search(r"^type Caps struct \{\n(.*?)^\}", read(path), re.M | re.S)
    if not m:
        return []
    return re.findall(r"^\s*([A-Z]\w*)\s+(?:bool|Tri)\b", m.group(1), re.M)


# Rows of ref/agents.md that restate a Caps() field: (row label, field, negated). A negated
# row is ✓ exactly for the kinds whose Caps() leaves the field false — including kinds with
# no Caps() at all (shell, ssm). "Read-only history while stopped" also rests on
# CanTranscript but is deliberately absent: cursor's cell is a qualified — (footnote 3, none
# under Managed, a history over the CLI route), not the negation of the field.
CAPS_ROWS = (
    ("Terminal (CLI) execution", "ManagedOnly", True),
    ("Live chat mirror", "CanTranscript", False),
    ("Copy the conversation into a new session", "CanFork", False),
    ("Fork from a past message", "CanForkAt", False),
    ("Choosing to skip permission prompts", "PermissionChoice", False),
    ("Receives integration (MCP) servers", "MCPClient", False),
    # Starting child sessions and messaging other sessions are tools of the af MCP server, and
    # a kind receives that server exactly when MCPClient is yes (mcpreg builtin af, which
    # targets every session). The target side (peerTargetAllowed, spawnKindRefusal) refuses
    # only shell / ssm, which have no Caps() and so never appear here.
    ("Starts child sessions and messages other sessions", "MCPClient", False),
)

def source_rtk_kinds() -> set[str]:
    """Kinds with an rtk artifact: a package under agents/<kind>/ that defines ApplyRTK (the
    plugin, hook file or instruction block the Console's RTK toggle writes), or, for claude,
    the settings hook command. RTK is not a Caps() field, so this is the only link from the
    ref/agents.md row to the code."""
    base = os.path.join(ROOT, "workspace", "agent", "internal", "agents")
    out: set[str] = set()
    if not os.path.isdir(base):
        return out
    for kind in sorted(os.listdir(base)):
        d = os.path.join(base, kind)
        if not os.path.isdir(d):
            continue
        for name in sorted(os.listdir(d)):
            if name.endswith(".go") and not name.endswith("_test.go"):
                body = read(os.path.join(d, name))
                if re.search(r"^func ApplyRTK\(|^const rtkHookCommand\b", body, re.M):
                    out.add(kind)
    return out


def source_studio_kinds() -> set[str]:
    """Kinds an image studio can be bound to under at least one execution method.

    imagegen.StudioSessionUnsupported refuses a Managed session of some kinds. A kind is
    unusable only when it is refused AND has no Terminal route (ManagedOnly) to fall back on,
    so the kinds are every agent kind (one with a Caps()) minus that intersection."""
    internal = os.path.join(ROOT, "workspace", "agent", "internal")
    path = os.path.join(internal, "imagegen", "studio_store.go")
    sess = os.path.join(internal, "session", "session.go")
    if not (os.path.exists(path) and os.path.exists(sess)):
        return set()
    src = read(path)
    # The refused kinds are the keys of studioManagedRefusal, and the function must still
    # consult it; any other shape reads as "nothing found", which the caller reports as an
    # error: a guess here would approve a wrong cell.
    fn = re.search(r"^func StudioSessionUnsupported\(.*?^\}", src, re.M | re.S)
    tbl = re.search(r"^var studioManagedRefusal = map\[string\]func\(kind string\) string\{(.*?)^\}", src, re.M | re.S)
    if not fn or not tbl or "studioManagedRefusal[" not in fn.group(0):
        return set()
    consts = dict(re.findall(r'^\s*(Kind\w+)\s*=\s*"([a-z]+)"', read(sess), re.M))
    refused: set[str] = set()
    for key in re.findall(r"^\t(\S+?):", tbl.group(1), re.M):
        ref = re.fullmatch(r"session\.(Kind\w+)", key)
        if not ref or ref.group(1) not in consts:
            return set()  # a literal, an unknown constant or an expression
        refused.add(consts[ref.group(1)])
    if not refused:
        return set()
    caps = source_caps()
    managed_only = {k for k, fields in caps.items() if "ManagedOnly" in fields}
    return set(caps) - (refused & managed_only)


# Rows of ref/agents.md that restate a fact the code holds outside Caps(): (row label, function
# returning the kinds that are ✓). Same exact-match rule as CAPS_ROWS.
DERIVED_ROWS = (
    ("RTK (token savings)", source_rtk_kinds),
    ("Bound to an image studio", source_studio_kinds),
)

# Caps fields with no row in the table, and why. Every field must be either in CAPS_ROWS or
# here, so a field added later cannot be left out of the check without a stated reason.
CAPS_UNMAPPED = {
    "UsesLabel": "claude's --name display label, an implementation detail with no member-facing row",
    "ManagedDefault": "the driver an MCP or scheduled create asks for; 'Managed execution' is"
    " whether that driver exists, not which one is the default",
}


def table_check_marks(path: str, row_label: str) -> set[str] | None:
    """Column names marked ✓ in the table row row_label, or None if the row is absent."""
    header: list[str] = []
    for line in read(path).splitlines():
        line = line.strip()
        if not line.startswith("|"):
            continue
        cells = [c.strip() for c in line.strip("|").split("|")]
        if not header:
            header = [c.strip("`*") for c in cells]
            continue
        if cells[0].startswith(row_label):
            return {
                header[i]
                for i, c in enumerate(cells)
                if i < len(header) and c.startswith("✓")
            }
    return None


# File and function name holding the switch over runtime forms. The location moves when
# code is relocated: the alias relocation of ADR 0067 moved newRuntimeFactory from
# control-plane/runtime.go to NewFactory in control-plane/internal/runtime/runtime.go,
# leaving a thin wrapper in main that only calls runtime.NewFactory. Tried newest first.
RUNTIME_FACTORY_SOURCES = (
    (("control-plane", "internal", "runtime", "runtime.go"), "func NewFactory("),
    (("control-plane", "runtime.go"), "func newRuntimeFactory("),
)


def source_runtime_groups() -> list[set[str]]:
    """Deployment forms, returned as groups of aliases.

    The runtime factory's switch allows several spellings for one adapter (local=docker /
    ecs=aws / native=wsl). Whichever spelling the table picked should pass, so a group
    counts as satisfied when any one of its members is present. The groups come from that
    switch, the required set from the "want ..." error message in the same function.

    Fail hard when it cannot be found. Returning [] here silently removes just the
    deploy-targets.md check, leaving a rotten table green — and since this check is
    exactly the one that breaks when files are relocated, being quietly disabled is the
    most expensive outcome.
    """
    for parts, fn in RUNTIME_FACTORY_SOURCES:
        path = os.path.join(ROOT, *parts)
        if not os.path.exists(path):
            continue
        body = read(path)
        start = body.find(fn)
        if start >= 0:
            break
    else:
        raise SystemExit(
            "docs-check: cannot find the switch over runtime forms. If it was relocated,"
            " add the new location to RUNTIME_FACTORY_SOURCES in scripts/docs-check.py"
            " (looked in: "
            + ", ".join(f + " in " + "/".join(p) for p, f in RUNTIME_FACTORY_SOURCES)
            + ")"
        )
    end = body.find("\nfunc ", start + 1)
    scope = body[start : end if end > 0 else len(body)]
    groups = [
        {a.strip().strip('"') for a in labels.split(",")}
        for labels in re.findall(r"case\s+(\"[^\n:]*)\s*:", scope)
    ]
    groups = [{a for a in g if a} for g in groups]
    want = re.search(r"want ([a-z0-9|-]+)", scope)
    required = set(want.group(1).split("|")) if want else set()
    # Only groups that touch the required set are checked.
    return [g for g in groups if g & required]


def table_columns(path: str) -> set[str]:
    """Cells of the first table's header row, excluding the first column."""
    for line in read(path).splitlines():
        line = line.strip()
        if line.startswith("|") and line.count("|") >= 3:
            cells = [c.strip() for c in line.strip("|").split("|")]
            return {c for c in cells[1:] if c}
    return set()


def table_first_column(path: str) -> set[str]:
    out = set()
    for line in read(path).splitlines():
        line = line.strip()
        if not line.startswith("|") or set(line) <= set("|-: "):
            continue
        cell = line.strip("|").split("|")[0].strip()
        if cell:
            out.add(cell)
    return out


COMPOSE_ENV_EXAMPLE = "deploy/compose/.env.example"
ECS_CFN_DIR = "deploy/aws/ecs/cfn"
GKE_VARIABLES = "deploy/gcp/gke/variables.tf"

# Exceptions are scoped to one source file and one knob.
DEPLOY_DECISION_ALLOWLIST = {
    COMPOSE_ENV_EXAMPLE: {
        "DOCKER_GID",  # Read from the Docker host.
        "CP_ADDR",  # Preset loopback address for the bundled proxy.
        "WS_MEMORY",  # Preset workspace sizing.
        "AF_TRUSTED_PROXY_HOPS",  # Derived from the proxy topology.
        "AF_COOKIE_SECRET",  # Generated session signing material.
    },
}


def compose_baseline_variables(body: str) -> set[str]:
    """The active assignments make up the install baseline, including preset values."""
    return set(re.findall(r"(?m)^[ \t]*([A-Za-z_][A-Za-z0-9_]*)[ \t]*=", body))


def required_cfn_parameters(body: str) -> set[str]:
    """Read the Parameters block in the ECS templates' block-mapping format."""
    section = re.search(r"(?ms)^Parameters:[^\n]*\n(.*?)(?=^[^ \t#\n]|\Z)", body)
    if not section:
        return set()
    fields = re.split(r"(?m)^  ([A-Za-z][A-Za-z0-9]*):", section[1])
    return {
        name for name, definition in zip(fields[1::2], fields[2::2])
        if not re.search(r"(?m)^    Default[ \t]*:", definition)
    }


def mask_gke_literals_and_comments(body: str) -> str:
    """Hide heredoc bodies and block comments from the line-based Terraform check."""
    block_comment = r'/\*[\s\S]*?\*/'
    code = re.compile(
        rf'^(?P<indent>[ \t]*)(?:{block_comment}[ \t]*)+'
        rf'|(?:#|//)[^\n]*|(?P<comment>{block_comment})'
        r'|<<-?(?P<delimiter>\S+)\n[\s\S]*?^[ \t]*(?P=delimiter)[ \t]*$|["{}]',
        re.MULTILINE,
    )
    quoted = re.compile(r'\\.|(?:\$\$|%%)\{|[$%]\{|"')
    masked = []
    scopes: list[str] = []
    pos = kept = 0
    while True:
        in_string = bool(scopes and scopes[-1] == '"')
        token = (quoted if in_string else code).search(body, pos)
        if token is None:
            break
        pos = token.end()
        if scopes and token[0] == scopes[-1]:
            scopes.pop()
        elif in_string:
            # Inner quotes in a template expression do not end the outer string.
            if token[0] in ("${", "%{"):
                scopes.append("}")
        elif token[0] == '"':
            scopes.append('"')
        elif scopes and token[0] == "{":
            scopes.append("}")
        elif not scopes and token.lastgroup is not None:
            masked.append(body[kept:token.start()])
            if token.lastgroup == "delimiter":
                # A heredoc still counts as the value of the attribute that introduced it.
                masked.append('""')
            else:
                # Keep the original indentation when comments precede an attribute.
                indent = token["indent"]
                masked.append(" " if indent is None else indent)
            kept = pos
    masked.append(body[kept:])
    return "".join(masked)


def required_gke_variables(body: str) -> set[str]:
    """Read defaults at variable-block depth in the terraform fmt layout."""
    variables = re.findall(
        r'(?m)^variable[ \t]+"([^"\n]+)"[ \t]*\{'
        r'(?:[ \t]*(?:(?:#|//)[^\n]*)?\n([\s\S]*?)^}|([^\n]*)\})',
        mask_gke_literals_and_comments(body),
    )
    return {
        name for name, block, inline in variables
        if not re.search(r"(?m)^  default[ \t]*=", block)
        and not re.match(r"[ \t]*default[ \t]*=", inline)
    }


def check_deploy_decisions(f: Findings) -> None:
    """Check required knobs in the corresponding target column of both decision tables."""
    cfn_dir = os.path.join(ROOT, ECS_CFN_DIR)
    cfn_paths = sorted(
        name for name in os.listdir(cfn_dir) if name.endswith(".yaml")
    ) if os.path.isdir(cfn_dir) else []
    if not cfn_paths:
        f.error(f"{ECS_CFN_DIR}: no CloudFormation templates found for the deployment decisions check")
    sources = [
        (COMPOSE_ENV_EXAMPLE, 0, compose_baseline_variables),
        *((f"{ECS_CFN_DIR}/{name}", 1, required_cfn_parameters) for name in cfn_paths),
        (GKE_VARIABLES, 2, required_gke_variables),
    ]
    required_inputs = []
    for source, column, required in sources:
        try:
            knobs = required(read(os.path.join(ROOT, source)))
        except OSError as e:
            f.error(f"{source}: cannot read deployment decision inputs ({e.strerror})")
            continue
        required_inputs.append((source, column, knobs - DEPLOY_DECISION_ALLOWLIST.get(source, set())))

    for name in ("deploy-decisions.md", "deploy-decisions.ja.md"):
        path = os.path.join(GUIDE, "ref", name)
        if not os.path.isfile(path):
            f.error(f"guide/ref/{name}: deployment decision table is missing")
            continue
        columns: list[set[str]] = [set(), set(), set()]
        for line in style_source(read(path)).splitlines():
            cells = table_cells(line)
            if len(cells) == 4 and re.fullmatch(r"D-\d+", cells[0]):
                for column, cell in zip(columns, cells[1:]):
                    column.update(span[1:-1] for span in INLINE_RE.findall(cell))
        for source, column, knobs in required_inputs:
            missing = sorted(knobs - columns[column])
            if missing:
                f.error(
                    f"guide/ref/{name}: required inputs from {source} are missing from the table -> "
                    + ", ".join(missing)
                    + " (add them to a decision row or DEPLOY_DECISION_ALLOWLIST)"
                )


SETTING_TAB_KEY_RE = re.compile(r"(?:set|tenant)\.tab_[a-z0-9_]+")

_JS_ESCAPES = {"n": "\n", "t": "\t", "r": "\r", "b": "\b", "f": "\f", "v": "\v", "0": "\0"}


def ts_tokens(text: str) -> list[tuple[str, str | None, int]]:
    """A TypeScript source as (kind, value, offset) tokens, enough to read object literals.

    kind is "str" (a quoted string or a backtick literal without `${`, value decoded),
    "tmpl" (a backtick literal with `${`, value None), "punct" (one character) or "word"
    (anything else). Comments are dropped and a string is never rescanned, so a key named
    in a comment or quoted inside another value is not a key. Regex literals are not
    recognised; the files read with this hold none.
    """
    out: list[tuple[str, str | None, int]] = []
    i, n = 0, len(text)
    while i < n:
        c = text[i]
        if c.isspace():
            i += 1
        elif text.startswith("//", i):
            j = text.find("\n", i)
            i = n if j < 0 else j
        elif text.startswith("/*", i):
            j = text.find("*/", i + 2)
            i = n if j < 0 else j + 2
        elif c in "\"'`":
            start, i, buf, interp = i, i + 1, [], False
            while i < n and text[i] != c:
                ch = text[i]
                if ch == "\\" and i + 1 < n:
                    e = text[i + 1]
                    i += 2
                    if e == "u" and text.startswith("{", i):
                        j = text.index("}", i)
                        buf.append(chr(int(text[i + 1 : j], 16)))
                        i = j + 1
                    elif e == "u":
                        buf.append(chr(int(text[i : i + 4], 16)))
                        i += 4
                    elif e == "x":
                        buf.append(chr(int(text[i : i + 2], 16)))
                        i += 2
                    elif e == "\r" and text.startswith("\n", i):
                        i += 1  # a line continuation adds nothing
                    elif e != "\n":
                        buf.append(_JS_ESCAPES.get(e, e))
                    continue
                if c == "`" and text.startswith("${", i):
                    interp = True
                buf.append(ch)
                i += 1
            i += 1
            out.append(("tmpl", None, start) if interp else ("str", "".join(buf), start))
        elif c.isalnum() or c in "_$":
            start = i
            while i < n and (text[i].isalnum() or text[i] in "_$"):
                i += 1
            out.append(("word", text[start:i], start))
        else:
            out.append(("punct", c, i))
            i += 1
    return out


def source_setting_tabs(locale: str) -> tuple[dict[str, str], list[str]]:
    """Console settings tab labels (key -> displayed string), and the entries it could not read.

    A user looks for the name shown on screen, so a row of ref/settings.md must be the
    Console label verbatim. A new tab means a new row.

    The entries live per domain in `locales/<locale>/*.ts`; `locales/<locale>.ts` only
    spreads them together and holds no key, so reading it yields nothing. An empty result
    is the caller's error, never a skip: a skipped check reads exactly like a passing one.
    A tab key whose value is not a plain string (interpolated, a constant) is reported
    rather than dropped, for the same reason.
    """
    folder = os.path.join(ROOT, "console", "src", "lib", "i18n", "locales", locale)
    if not os.path.isdir(folder):
        return {}, []
    out: dict[str, str] = {}
    problems: list[str] = []
    for name in sorted(os.listdir(folder)):
        if not name.endswith(".ts") or name.endswith(".test.ts"):
            continue
        text = read(os.path.join(folder, name))
        toks = ts_tokens(text)
        for k in range(1, len(toks) - 2):
            kind, key, _ = toks[k]
            # A property: a key string right after `{` or `,`, then `:`.
            if (
                kind != "str"
                or not SETTING_TAB_KEY_RE.fullmatch(key or "")
                or toks[k - 1][:2] not in (("punct", "{"), ("punct", ","))
                or toks[k + 1][:2] != ("punct", ":")
            ):
                continue
            vkind, value, voff = toks[k + 2]
            # The literal must be the whole value: `"A" + "B"` or `"A" ? "B" : "C"` start
            # with a string too, and taking "A" would pass a row the screen never shows.
            end = toks[k + 3][:2] if k + 3 < len(toks) else None
            if vkind == "str" and end in (("punct", ","), ("punct", "}")):
                out[key] = value
            else:
                line = text.count("\n", 0, voff) + 1
                problems.append(
                    f"console/src/lib/i18n/locales/{locale}/{name}:{line}: '{key}' is not"
                    " a plain string literal, so its label cannot be read"
                )
    return out, problems


def table_mark_shape(path: str) -> list[tuple[str, ...]]:
    """Every table in the file flattened to marks only, preserving row order.

    Each cell becomes one of three values: ✓, — or "." (prose). The normalisation exists
    so that comparison ignores the wording of a translation and looks only at where the
    ✓ marks are.
    """
    shape: list[tuple[str, ...]] = []
    for line in read(path).splitlines():
        line = line.strip()
        if not line.startswith("|") or set(line) <= set("|-: "):
            continue
        cells = [c.strip() for c in line.strip("|").split("|")]
        shape.append(
            tuple(
                "✓" if c.startswith("✓") else "—" if c.startswith("—") else "."
                for c in cells
            )
        )
    return shape


def check_knowledge(f: Findings) -> None:
    """Does the assistant knowledge cover the member rows of the feature catalogue?

    `workspace/agent/knowledge/af-usage.md` summarises `docs/use/` and is baked into the
    agent binary with //go:embed. It cannot be generated: the agent image's build context
    is only `workspace/agent/`, so `docs/` is not visible, and the file is not
    concatenated prose but a prompt folded into the order it should be read in.

    Being hand-copied it will always lag, so make the lag visible. What it is checked
    against are the member rows of ref/features.ja.md; admin and operator rows have a
    different reader and are outside this assistant's remit.

    What can be checked is only whether a record exists saying someone decided to write
    about a feature, not whether what they wrote is correct. The possibility that the
    ledger merely claims coverage cannot be ruled out — what can be ruled out is a new
    catalogue row that nobody looked at.
    """
    cat = os.path.join(GUIDE, "ref", "features.ja.md")
    doc = os.path.join(ROOT, "workspace", "agent", "knowledge", "af-usage.md")
    led = os.path.join(ROOT, "workspace", "agent", "knowledge", "af-usage.coverage.tsv")
    if not (os.path.exists(cat) and os.path.exists(doc) and os.path.exists(led)):
        return

    # Member rows of the catalogue: the "who" column starts with the Japanese word
    # for member (「メンバー」), which is what the catalogue is written in.
    wanted: list[str] = []
    for line in read(cat).splitlines():
        line = line.strip()
        if not line.startswith("|") or set(line) <= set("|-: "):
            continue
        cells = [c.strip() for c in line.strip("|").split("|")]
        if not cells[0] or cells[0] == "機能":
            continue
        if len(cells) > 1 and cells[1].startswith("メンバー"):
            wanted.append(cells[0])

    ledger: dict[str, str] = {}
    for i, line in enumerate(read(led).splitlines(), 1):
        if not line.strip() or line.lstrip().startswith("#"):
            continue
        if "\t" not in line:
            f.error(f"af-usage.coverage.tsv:{i}: not tab-separated -> {line!r}")
            continue
        name, where = line.split("\t", 1)
        ledger[name.strip()] = where.strip()

    sections = set(re.findall(r"^##\s+(\d+)\.", read(doc), re.M))

    for name in wanted:
        if name not in ledger:
            f.error(
                f"af-usage.coverage.tsv: feature catalogue row missing from the ledger"
                f" -> '{name}'"
                " (write it into the assistant knowledge, or give the reason for not"
                " writing it after a `-`)"
            )
            continue
        where = ledger[name]
        if where.startswith("-"):
            if not where[1:].strip():
                f.error(
                    f"af-usage.coverage.tsv: give a reason for excluding '{name}'"
                )
        elif where not in sections:
            f.error(
                f"af-usage.coverage.tsv: '{name}' points at a section that does not"
                f" exist in af-usage.md -> {where}"
            )

    for name in ledger:
        if name not in wanted:
            f.error(
                f"af-usage.coverage.tsv: ledger row absent from the feature catalogue"
                f" -> '{name}' (it was removed or renamed in the catalogue)"
            )


# The personal settings tab table of ref/settings (locale -> (file, page column heading)).
# The headings are matched against the documents, so they stay in the document's language.
SETTINGS_PAGE_COLUMNS = (
    ("settings.ja.md", "説明のページ"),
    ("settings.md", "Page"),
)


def settings_tab_rows(path: str, page_head: str) -> list[tuple[str, str]]:
    """(tab, page cell) of the table whose header row has the `page_head` column."""
    rows: list[tuple[str, str]] = []
    col = -1
    for line in read(path).splitlines():
        s = line.strip()
        if not s.startswith("|"):
            col = -1
            continue
        if set(s) <= set("|-: "):
            continue
        cells = [c.strip() for c in s.strip("|").split("|")]
        if col < 0:
            col = cells.index(page_head) if page_head in cells else -1
            continue
        # A row too short to reach the page column is a row with no page, not a row to skip.
        rows.append((cells[0], cells[col] if len(cells) > col else ""))
    return rows


def check_settings(f: Findings) -> None:
    """Does every personal settings tab in ref/settings point at the page that explains it?

    ref/settings is the one map of the settings dialog. check_ref already makes every
    Console tab label a row of it, so a new screen always adds a row; this adds the other
    half — a row whose page cell leads nowhere is a tab the reader can find but not learn
    to use. Without it the work-item and cloud-cost tabs once sat undocumented while the
    feature catalogue pointed at them.

    Both languages are read, and must have the same number of tab rows, which catches a
    tab added in one language only.
    """
    counts = {}
    for name, page_head in SETTINGS_PAGE_COLUMNS:
        path = os.path.join(GUIDE, "ref", name)
        if not os.path.exists(path):
            f.error(f"ref/{name}: missing (it holds the settings tab table)")
            continue
        rows = settings_tab_rows(path, page_head)
        if not rows:
            f.error(
                f"ref/{name}: cannot read the personal settings tab table"
                f" (no table with a '{page_head}' column)"
            )
            continue
        counts[name] = len(rows)
        for tab, page in rows:
            if "](../user/" not in page:
                f.error(
                    f"ref/{name}: tab '{tab}' does not point at a page under user/"
                    f" in its '{page_head}' column ({page or 'empty'})"
                )
    if len(counts) == 2 and len(set(counts.values())) != 1:
        f.error(
            "ref/settings.md: number of settings tab rows differs from the translation"
            f" (en={counts.get('settings.md')} / ja={counts.get('settings.ja.md')})"
        )


# Member rows of the feature catalogue whose Details column need not point at user/
# (feature name -> reason). State the reason explicitly, and before adding one confirm
# that the reader really can reach the procedure: a row exempted while pointing nowhere
# near `user/` is exactly the shape in which the work-item inbox stayed green without a
# single chapter.
FEATURES_EXEMPT: dict[str, str] = {}

# The Details column heading (locale -> (file name, heading word, word meaning member)).
# All three are matched against the documents, so they stay in the document's language.
FEATURES_FILES = (
    ("features.ja.md", "詳細", "メンバー"),
    ("features.md", "Details", "member"),
)


def check_features(f: Findings) -> None:
    """Do member rows of the feature catalogue point at a task page on the user/ shelf?

    `ref/features` declares itself an index of what exists and who can use it, with how
    to do it living behind the link. A row whose Details column only points at a
    capability table (`agents.md` / `repos.md`) is therefore a dead end for the reader —
    the work-item inbox row pointed only at `repos.md` (which provider surfaces what)
    while use/ had no chapter about the feature at all, and the catalogue still looked
    complete.

    Only member rows are checked. Admin and operator rows have a different reader and
    lead into `admin/`, `operate/` and `ref/`. A table with no Details column (personal
    settings) is out of scope because its section preamble points at the shelf instead —
    it drops out automatically by having no Details heading.

    Both languages are checked. `check_ref_parity` only looks at the shape of the ✓
    marks, so a destination that is stale in one language alone is not caught there.
    """
    for name, details_head, member in FEATURES_FILES:
        path = os.path.join(GUIDE, "ref", name)
        if not os.path.exists(path):
            continue
        header: list[str] = []
        for line in read(path).splitlines():
            s = line.strip()
            if not s.startswith("|") or set(s) <= set("|-: "):
                continue
            cells = [c.strip() for c in s.strip("|").split("|")]
            if details_head in cells:  # the table's header row
                header = cells
                continue
            if not header or len(cells) != len(header):
                continue
            who = cells[header.index(details_head) - 2] if len(header) > 2 else ""
            if not who.startswith(member):
                continue
            feature = cells[0]
            if feature in FEATURES_EXEMPT:
                continue
            details = cells[header.index(details_head)]
            if "../user/" not in details:
                f.error(
                    f"guide/ref/{name}: Details of '{feature}' does not point at"
                    f" user/ ({details or 'empty'})"
                    " — a member row must point at exactly one task page that explains how"
                )


SITE = "https://agent-fleet.org/docs/"
SHIPPED_DOCS = "/usr/local/share/agent-fleet/docs"
# The path stops at anything a guide path cannot hold, so `<page>` in a template and the
# punctuation after a URL in prose are not read as part of it.
SITE_URL_RE = re.compile(
    re.escape(SITE.rstrip("/")) + r"(?P<path>/[A-Za-z0-9._~/-]*)?(?:#(?P<anchor>[^\s`'\"<>)\]]*))?"
)

# Where an agent, a member or an operator reads a site URL into the guide: the policy and the
# topic notes, the assistant's knowledge, and Go strings (error text, log lines, MCP results).
SITE_URL_ROOTS = (
    ("workspace/workspace-notes.md", ()),
    ("workspace/notes", (".md",)),
    ("workspace/agent/knowledge", (".md",)),
    ("workspace/agent", (".go",)),
    ("control-plane", (".go",)),
)


def site_url(page: str, anchor: str = "") -> str:
    """The site URL of a guide page given relative to guide/ (`user/a.md`, `ref/cli/README.ja.md`).

    The site's routes (ADR 0131 §2): `X.md` is `/docs/X/`, `X.ja.md` is `/docs/ja/X/`, and a
    `README.md` is its directory's index.
    """
    page = page.replace(os.sep, "/")
    ja = page.endswith(".ja.md")
    stem = page[: -len(".ja.md")] if ja else (page[: -len(".md")] if page.endswith(".md") else page)
    if stem == "README" or stem.endswith("/README"):
        stem = stem[: -len("README")]
    stem = stem.strip("/")
    url = SITE + ("ja/" if ja else "") + (stem + "/" if stem else "")
    return url + (f"#{anchor}" if anchor else "")


def site_heading_ids(path: str) -> set[str]:
    """The heading ids a guide page has on the site, which are not quite `heading_slugs`.

    The site's converter lifts the first H1 into the page title (rendered with the fixed id
    `_top`), and its slug pass (`console-slug.mjs` in k-k1/agent-fleet-site) gives the
    Console's slug to each remaining heading in order, suffixing a repeat `-1`, `-2`, … the
    way github-slugger does. A set of plain slugs would reject `#example-1` for a second
    `## Example`, and accept the H1's slug, which the site does not have.
    """
    ids, seen, title_dropped = {"_top"}, {}, False
    for m in HEADING_RE.finditer(strip_fenced_blocks(read(path))):
        if not title_dropped and len(m.group(1)) == 1:
            title_dropped = True
            continue
        base = console_slug(heading_text(m.group(2)))
        n = seen.get(base, 0)
        seen[base] = n + 1
        ids.add(f"{base}-{n}" if n else base)
    return ids


def site_page(path: str) -> tuple[list[str], str | None]:
    """The guide/ files a URL path after /docs can be (`/user/a/` -> user/a.md or
    user/a/README.md), or an error when the URL is not in the site's form."""
    if not path.endswith("/"):
        return [], "write it with the trailing slash the site serves pages at"
    route = path.strip("/")
    ja = route == "ja" or route.startswith("ja/")
    if ja:
        route = route[len("ja"):].strip("/")
    segments = route.split("/") if route else []
    if any(s in ("README", "readme", "", ".", "..") or s.endswith(".md") for s in segments):
        return [], "a route has no .md and no README; a README is served at its directory"
    ext = ".ja.md" if ja else ".md"
    if not route:
        return ["README" + ext], None
    return [route + ext, route + "/README" + ext], None


def check_site_urls(f: Findings) -> None:
    """Does every site URL into the guide name a page, and a heading, that exist?

    The policy, the topic notes, the assistant's knowledge and Go strings send agents and
    people to `https://agent-fleet.org/docs/` (ADR 0132 decision 4). No link checker
    follows those: the site's own validator only sees the site, so a page that is renamed
    or a heading that is reworded leaves every one of them on a 404 nobody notices. The
    URL is mapped back to `guide/` by the site's route rule and the anchor checked with
    the Console's slug rule (the site uses the same one, ADR 0131 §2). A URL whose page
    or section is only in `guide/_redirects.tsv` still works through the redirect, but it
    is an old path, so it fails with the new one, as `check_redirects` does for paths.
    """
    redirects = os.path.join(GUIDE, "_redirects.tsv")
    moved: dict[tuple[str, str], str] = {}
    if os.path.exists(redirects):
        # check_redirects reports a malformed row; here it is only skipped.
        for _, old, new in load_redirects(Findings(), redirects):
            old_page, _, old_anchor = old.partition("#")
            new_page, _, new_anchor = new.partition("#")
            moved[(old_page, old_anchor)] = (new_page, new_anchor)
            moved[(counterpart(old_page), old_anchor)] = (counterpart(new_page), new_anchor)
    candidates = []
    for rel_root, exts in SITE_URL_ROOTS:
        base = os.path.join(ROOT, rel_root)
        if os.path.isfile(base):
            candidates.append(base)
            continue
        for dirpath, dirnames, filenames in os.walk(base):
            # testdata holds goldens generated from the Go text that is scanned here.
            dirnames[:] = [d for d in dirnames if d not in ("node_modules", "testdata")]
            candidates += [os.path.join(dirpath, n) for n in filenames
                           if n.endswith(exts) and not n.endswith("_test.go")]
    for path in sorted(set(candidates)):
        body = read(path)
        if SITE.rstrip("/") not in body:
            continue
        for m in SITE_URL_RE.finditer(body):
            where = f"{rel(path)}:{body.count(chr(10), 0, m.start()) + 1}"
            url = m.group(0)
            # Prose punctuation after a URL is not part of it.
            url = url.rstrip(".,;:")
            raw_path = m.group("path") or ""
            if m.group("anchor") is None:
                raw_path = raw_path.rstrip(".,;:")
            anchor = urllib.parse.unquote((m.group("anchor") or "").rstrip(".,;:"))
            pages, why = site_page(raw_path)
            if why:
                f.error(f"{where}: {url}: {why}")
                continue
            page = next((p for p in pages if os.path.isfile(os.path.join(GUIDE, p))), None)
            if page is None:
                # A section row wins over the row of its whole page.
                new = next((moved[(p, anchor)] for p in pages if anchor and (p, anchor) in moved), None)
                new = new or next((moved[(p, "")] for p in pages if (p, "") in moved), None)
                if new:
                    f.error(f"{where}: {url}: moved to {site_url(new[0], new[1] or anchor)}"
                            " (guide/_redirects.tsv); point at the new page")
                else:
                    f.error(f"{where}: {url}: no such page in guide/ (looked for "
                            + " or ".join(pages) + ")")
                continue
            if anchor and anchor not in site_heading_ids(os.path.join(GUIDE, page)):
                new = moved.get((page, anchor))
                if new:
                    f.error(f"{where}: {url}: moved to {site_url(new[0], new[1])}"
                            " (guide/_redirects.tsv); point at the new section")
                else:
                    f.error(f"{where}: {url}: guide/{page} has no heading with the id '{anchor}'")


def check_notes(f: Findings) -> None:
    """Does the operating policy shipped to every container name the guide only by site URL?

    `workspace/workspace-notes.md` is baked into the image and read by every agent at
    startup. If it is left behind when the tree is rearranged, one stale spot misdirects
    every session in every container at once — and since readers simply follow the
    instructions, nobody notices anything is wrong (the P4 shelf rearrangement left
    `dev/93-…` behind).

    One rule: if it names a shelf, it must be a `guide/` shelf. That is the only tree
    shipped into containers; `docs/` (for developers) is in nobody's container.

    There used to be a rule that pointing at a shelf which is not guaranteed required a
    "may be absent" caveat in the same paragraph, because the mount was per-role and a
    member received only use/ and ref/. Role-scoped distribution was dropped (ADR 0064),
    so there is no room and no need to escape via a caveat: a shelf can either be pointed
    at or not, and what cannot be pointed at gets rewritten.

    A guide page is named by its site URL (ADR 0132 decision 4; `check_site_urls` resolves
    it), never by its path in the container: the shipped copy is a fallback for when the
    site cannot be reached, and it may be removed. So a backticked `shelf/page.md` is an
    error, and so is `/usr/local/share/agent-fleet/docs` with a page after it. The bare
    directory may be named in one paragraph per file, the fallback line; a second
    paragraph is how the grep instructions creep back.
    """
    notes = os.path.join(ROOT, "workspace", "workspace-notes.md")
    if not os.path.exists(notes):
        return
    notes_dir = os.path.join(ROOT, "workspace", "notes")
    shelves = LIVING + RETIRED_SHELVES + ("decisions", "log")
    ref_re = re.compile(
        # The task pages sit in subdirectories (user/integrations/aws-sso.md, ref/cli/af-aws-exec.md),
        # so a path may go deeper than the shelf. Quoted or not, and with or without the
        # repository's `guide/` or `docs/` in front: an agent follows any of them. A path
        # that continues another one (`af/user/x.md`, the shipped directory, a URL) starts
        # after a character that cannot begin a page path, and is not this pattern's.
        r"(?<![A-Za-z0-9_./~$-])(?:guide/|docs/)?(" + "|".join(shelves)
        + r")/((?:[A-Za-z0-9._-]+/)*[A-Za-z0-9._-]+\.md)(?![A-Za-z0-9_/-])"
    )
    # The always-loaded policy is short; the procedures live in topic files under
    # `workspace/notes/`, shipped next to it as `/usr/local/share/agent-fleet/notes/`. The
    # policy names them either by that absolute path or as `notes/<file>.md`; both forms
    # must resolve, and every topic file must be reachable from the policy — an unnamed
    # topic file is dead weight in the image and, worse, a rule nobody will ever read.
    topic_re = re.compile(
        r"`(?:/usr/local/share/agent-fleet/)?notes/([A-Za-z0-9._-]+\.md)`"
    )
    topics_shipped = (
        sorted(n for n in os.listdir(notes_dir) if n.endswith(".md"))
        if os.path.isdir(notes_dir)
        else []
    )
    topics_named: set[str] = set()
    shipped_docs_re = re.compile(re.escape(SHIPPED_DOCS) + r"(/[^\s`'\")\]]*)?")

    def paragraphs(path: str) -> list[tuple[int, str]]:
        # Search within a paragraph, not a line: searching by line fails on nothing more
        # than a wrap, and "write it on the same line" is a formatting constraint, not a
        # semantic one.
        blocks: list[tuple[int, str]] = []  # (first line number, paragraph)
        start, buf = 1, []
        for i, line in enumerate(read(path).splitlines(), 1):
            if line.strip():
                if not buf:
                    start = i
                buf.append(line)
            elif buf:
                blocks.append((start, "\n".join(buf)))
                buf = []
        if buf:
            blocks.append((start, "\n".join(buf)))
        return blocks

    # The topic files are read by the same agents, so they obey the same shelf rule.
    shipped = [("workspace-notes.md", notes)] + [
        (f"notes/{n}", os.path.join(notes_dir, n)) for n in topics_shipped
    ]
    for label, path in shipped:
        fallback_at = 0
        for lineno, block in paragraphs(path):
            for m in shipped_docs_re.finditer(block):
                page = (m.group(1) or "").rstrip(".,;:").strip("/")
                if page:
                    f.error(
                        f"{label}:{lineno}: names a guide page by its path in the container"
                        f" -> {SHIPPED_DOCS}/{page} (give {site_url(page)} instead; the shipped"
                        " copy is only the fallback)"
                    )
                elif fallback_at:
                    f.error(
                        f"{label}:{lineno}: names the shipped guide again (first at line"
                        f" {fallback_at}); only the one fallback line may, every other"
                        " pointer is a site URL"
                    )
                else:
                    fallback_at = lineno
            for m in topic_re.finditer(block):
                fname = m.group(1)
                if label == "workspace-notes.md":
                    topics_named.add(fname)
                if fname not in topics_shipped:
                    f.error(
                        f"{label}:{lineno}: points at a topic file that is not in the"
                        f" image -> notes/{fname} (add workspace/notes/{fname} or fix the"
                        " name; every agent follows this pointer)"
                    )
            for m in ref_re.finditer(block):
                name, fname = m.group(1), m.group(2)
                if name in RETIRED_SHELVES:
                    f.error(
                        f"{label}:{lineno}: points at a shelf the guide no longer has"
                        f" -> {name}/{fname} (its pages moved; guide/_redirects.tsv"
                        " names where)"
                    )
                    continue
                if name not in GUIDE_SHELVES:
                    f.error(
                        f"{label}:{lineno}: points at a shelf that is not shipped"
                        f" -> {name}/{fname}"
                        " (only guide/ is in the container; point at a guide/ shelf)"
                    )
                    continue
                f.error(
                    f"{label}:{lineno}: names a guide page by its path -> {name}/{fname}"
                    f" (give the site URL instead: {site_url(f'{name}/{fname}')})"
                )
    for n in topics_shipped:
        if n not in topics_named:
            f.error(
                f"notes/{n}: shipped but never named in workspace-notes.md"
                " (the policy's index is the only way an agent learns it exists)"
            )
        # The same file is registered verbatim as `af-<stem>/SKILL.md` under each CLI's user
        # skills root (workspace/agent/internal/fleetskills), so its frontmatter is what the
        # CLIs parse: the name has to be the directory name, the description is the only
        # part in context at start (claude caps it at 1,536 characters and drops longer
        # ones), and `user-invocable: false` keeps a reference text out of the user's
        # slash menu and the Console picker while the model can still open it.
        stem = n[: -len(".md")]
        text = read(os.path.join(notes_dir, n))
        m = re.match(r"---\n(.*?)\n---\n", text, re.S)
        if not m:
            f.error(f"notes/{n}: no frontmatter (needs name / description / user-invocable)")
            continue
        # Require a small JSON-compatible YAML subset instead of pretending to parse
        # arbitrary YAML. This keeps CI dependency-free and rejects broken quotes,
        # escapes and duplicate keys before a CLI silently drops a skill.
        fm = {}
        try:
            for line in m.group(1).splitlines():
                k, sep, v = line.partition(":")
                k, v = k.strip(), v.strip()
                if not sep or k not in ("name", "description", "user-invocable") or k in fm:
                    raise ValueError("unexpected or duplicate field")
                if k == "description":
                    v = json.loads(v)
                    if not isinstance(v, str):
                        raise ValueError("description must be a double-quoted string")
                elif not re.fullmatch(r"[a-z0-9-]+", v):
                    raise ValueError("name and user-invocable must be plain scalars")
                fm[k] = v
        except ValueError as err:
            f.error(f"notes/{n}: invalid frontmatter: {err}")
            continue
        if fm.get("name") != f"af-{stem}":
            f.error(f"notes/{n}: frontmatter name must be af-{stem}, got {fm.get('name')!r}")
        desc = fm.get("description", "")
        if not desc:
            f.error(f"notes/{n}: frontmatter description is empty")
        elif len(desc) > 1536:
            f.error(f"notes/{n}: description is {len(desc)} chars; claude drops skills over 1,536")
        if fm.get("user-invocable") != "false":
            f.error(f"notes/{n}: frontmatter must say user-invocable: false (reference text, not a command)")


def _mcp_catalogue():
    """scripts/mcp_catalogue.py, which owns the rules; loaded by path, as its name is not a
    package import from every working directory."""
    import importlib.util

    path = os.path.join(os.path.dirname(os.path.abspath(__file__)), "mcp_catalogue.py")
    spec = importlib.util.spec_from_file_location("mcp_catalogue", path)
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


def check_mcp(f: Findings) -> None:
    """Does the MCP tool catalogue (guide/ref/mcp/) match the servers' golden tool lists?

    The page is generated from the two golden tools/list files and the description file
    scripts/mcp-catalogue/tools.tsv. A tool a server advertises without a description row,
    a row for a tool no server has, and a page not regenerated since either changed are all
    errors: a hand-kept tool list is exactly what drifted before the catalogue was generated.
    """
    cat = _mcp_catalogue()
    for p in cat.naming_problems(ROOT):
        f.error(f"mcp: {p}")
    probs = cat.problems(ROOT)
    for p in probs:
        f.error(f"mcp: {p}")
    if probs:
        return
    try:
        stale = cat.stale_pages(ROOT)
    except cat.CatalogueError as e:
        f.error(f"mcp: {e}")
        return
    for rel in stale:
        f.error(f"mcp: {rel} is stale against the goldens and {cat.TOOLS_TSV}; run python3 {cat.GENERATOR}")


def _workspace_image():
    """scripts/workspace_image.py, which owns the rules; loaded by path like _mcp_catalogue."""
    import importlib.util

    path = os.path.join(os.path.dirname(os.path.abspath(__file__)), "workspace_image.py")
    spec = importlib.util.spec_from_file_location("workspace_image", path)
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


def check_image(f: Findings) -> None:
    """Does "What's in the workspace" (guide/ref/workspace-image) match workspace/Dockerfile?

    The page is generated from the Dockerfile's version pins and scripts/workspace-image/tools.tsv.
    A tool the Dockerfile puts in /usr/local/bin or pins with an ARG *_VERSION but no row
    describes, a row whose version source the Dockerfile no longer has, and a page not
    regenerated since either changed are all errors.
    """
    img = _workspace_image()
    probs = img.problems(ROOT)
    for p in probs:
        f.error(f"image: {p}")
    if probs:
        return
    try:
        stale = img.stale_pages(ROOT)
    except img.ImageError as e:
        f.error(f"image: {e}")
        return
    for rel in stale:
        f.error(f"image: {rel} is stale against {img.DOCKERFILE} and {img.TOOLS_TSV}; run python3 {img.GENERATOR}")


def check_ref_parity(f: Findings) -> None:
    """ref/ tables must have their ✓ marks in the same places in English and Japanese.

    The lang check confirms a translation exists, but that alone does not stop a
    translation whose content has drifted. A capability table that is stale on one side
    does the same harm as having two tables.
    """
    refdir = os.path.join(GUIDE, "ref")
    if not os.path.isdir(refdir):
        return
    for name in sorted(os.listdir(refdir)):
        if not name.endswith(".md") or name.endswith(".ja.md"):
            continue
        ja = os.path.join(refdir, name[: -len(".md")] + ".ja.md")
        if not os.path.exists(ja):
            continue  # the lang check reports this separately
        en_shape = table_mark_shape(os.path.join(refdir, name))
        ja_shape = table_mark_shape(ja)
        if len(en_shape) != len(ja_shape):
            f.error(
                f"ref/{name}: table row count differs from the translation"
                f" (en={len(en_shape)} / ja={len(ja_shape)})"
            )
            continue
        for i, (a, b) in enumerate(zip(en_shape, ja_shape)):
            if a != b:
                f.error(
                    f"ref/{name}: row {i + 1} has ✓ marks in different places from the"
                    f" translation (en={''.join(a)} / ja={''.join(b)})"
                )
                break


def check_ref(f: Findings) -> None:
    agents = os.path.join(GUIDE, "ref", "agents.md")
    if os.path.exists(agents):
        cols = {c.strip("`*") for c in table_columns(agents)}
        missing = source_kinds() - cols
        if missing:
            f.error(
                "ref/agents.md: kinds present in code are missing from the table -> "
                + ", ".join(sorted(missing))
            )
    # Rows expressed by Caps() must match the implementation 1:1 (exact match, not ⊇ —
    # marking a capability ✓ that is not set is the worst kind of lie).
    if os.path.exists(agents):
        caps = source_caps()
        kinds = source_kinds()
        mapped = {field for _, field, _ in CAPS_ROWS}
        for field in source_caps_fields():
            if field not in mapped and field not in CAPS_UNMAPPED:
                f.error(
                    f"agents.Caps: field {field} is neither mapped to a row of"
                    " ref/agents.md (CAPS_ROWS) nor excused (CAPS_UNMAPPED)"
                )
        for row, field, negated in CAPS_ROWS:
            marked = table_check_marks(agents, row)
            if marked is None:
                f.error(f"ref/agents.md: row not found -> '{row}'")
                continue
            has = {k for k, fields in caps.items() if field in fields}
            want = (kinds - has) if negated else has
            if marked != want:
                name = f"not {field}" if negated else field
                f.error(
                    f"ref/agents.md: '{row}' disagrees with {name} in the"
                    f" implementation (table={sorted(marked)} / code={sorted(want)})"
                )
        for row, source in DERIVED_ROWS:
            marked = table_check_marks(agents, row)
            if marked is None:
                f.error(f"ref/agents.md: row not found -> '{row}'")
                continue
            want = source()
            if not want:
                f.error(
                    f"ref/agents.md: '{row}' cannot be checked: {source.__name__}() found"
                    " nothing in the code (the source moved or its shape changed)"
                )
            elif marked != want:
                f.error(
                    f"ref/agents.md: '{row}' disagrees with the implementation"
                    f" (table={sorted(marked)} / code={sorted(want)})"
                )

    # The Console labels are the source of truth for the settings tabs. Each language is
    # matched against the labels of its own locale, so a new screen cannot end up
    # silently undocumented.
    for locale, name in (("en", "settings.md"), ("ja", "settings.ja.md")):
        path = os.path.join(GUIDE, "ref", name)
        if not os.path.exists(path):
            continue
        tabs, problems = source_setting_tabs(locale)
        for problem in problems:
            f.error(problem)
        if not tabs:
            f.error(
                f"console/src/lib/i18n/locales/{locale}/: no settings tab labels"
                f" ('set.tab_*' / 'tenant.tab_*') could be read, so ref/{name} cannot be"
                " checked (the catalogue moved or its key format changed)"
            )
            continue
        rows = table_first_column(path)
        missing = sorted({v for v in tabs.values()} - rows)
        if missing:
            f.error(
                f"ref/{name}: settings tabs present in the Console are missing from the"
                " table -> " + ", ".join(missing)
            )

    # Loop over both languages. While only the English version was checked, breaking the
    # table in `.ja.md` still passed. (The settings tab check ten lines above always
    # looped; this only brings the two into the same shape.)
    for name in ("deploy-targets.md", "deploy-targets.ja.md"):
        targets = os.path.join(GUIDE, "ref", name)
        if not os.path.exists(targets):
            continue
        rows = {c.strip("`*") for c in table_first_column(targets)}
        for group in source_runtime_groups():
            if not (group & rows):
                f.error(
                    f"ref/{name}: a form present in code is missing from the table -> "
                    + "|".join(sorted(group))
                )


# --- helpers ------------------------------------------------------------------

FENCE_RE = re.compile(r"```.*?```", re.S)
INLINE_RE = re.compile(r"`[^`\n]*`")
FENCE_OPEN_RE = re.compile(r" {0,3}(`{3,}|~{3,})(.*)")


def strip_fenced_blocks(body: str, *, quoted: bool = False) -> str:
    """Blank out CommonMark fenced code blocks line by line (``` or ~~~, closed by a
    run of the same character at least as long; an unclosed fence runs to the end)."""
    out: list[str] = []
    fence = ""
    fence_depth = 0
    for line in body.splitlines(keepends=True):
        text = line.rstrip("\r\n")
        prefix = STYLE_QUOTE_PREFIX_RE.match(text) if quoted else None
        depth = prefix.group().count(">") if prefix else 0
        content = text[prefix.end():] if prefix else text
        # A fenced block inside a quote ends with its container. Quotes inside the
        # fence are literal code, so only its own depth can close the fence.
        if depth < fence_depth:
            fence, fence_depth = "", 0
        if not fence:
            m = FENCE_OPEN_RE.fullmatch(content)
            # A backtick fence's info string cannot contain a backtick; such a line is
            # an inline code span, not a fence.
            if m and not (m.group(1)[0] == "`" and "`" in m.group(2)):
                fence = m.group(1)
                fence_depth = depth
                out.append("\n")
            else:
                out.append(line)
            continue
        if depth == fence_depth and re.fullmatch(
            r" {0,3}" + re.escape(fence[0]) + "{%d,}[ \t]*" % len(fence), content
        ):
            fence, fence_depth = "", 0
        out.append("\n")
    return "".join(out)


def strip_code(body: str) -> str:
    """The vocabulary check ignores code blocks and inline code.

    Even reader-facing prose sometimes quotes a real config file or a list of env
    variables. What is forbidden is using implementation vocabulary in the running text,
    so anything explicitly marked as code is out of scope.
    """
    return INLINE_RE.sub("", FENCE_RE.sub("", body))


RELEASE_NOTES = os.path.join(ROOT, "deploy", "release", "notes")
CODE_SPAN_RE = re.compile(r"(`+)(?!`)((?:(?!\n[ \t]*\n).)*?[^`])\1(?!`)", re.S)
# A run of two or more: `***` opens or closes a bold too, and two bolds written back to
# back (`。****次`) make one run of four, which GitHub leaves as text.
STRONG_RE = re.compile(r"(?<!\*)\*\*+(?!\*)")
LIST_ITEM_RE = re.compile(r"[ \t]*(?:[-*+]|\d+\.)[ \t]")
TABLE_ROW_RE = re.compile(r"[ \t]*\|")


def md_blocks(text: str) -> list[tuple[int, int]]:
    """(start, end) spans in which emphasis pairs: paragraphs, list items, and each
    cell of a table row, since GFM parses table cells apart."""
    spans: list[tuple[int, int]] = []
    start = None
    pos = 0
    for line in text.splitlines(keepends=True):
        end = pos + len(line)
        if TABLE_ROW_RE.match(line):
            if start is not None:
                spans.append((start, pos))
                start = None
            cell = pos
            for m in re.finditer(r"(?<!\\)\|", line):
                spans.append((cell, pos + m.start()))
                cell = pos + m.end()
            spans.append((cell, end))
        elif not line.strip():
            if start is not None:
                spans.append((start, pos))
                start = None
        elif LIST_ITEM_RE.match(line) or start is None:
            if start is not None:
                spans.append((start, pos))
            start = pos
        pos = end
    if start is not None:
        spans.append((start, pos))
    return spans


def _md_punct(c: str) -> bool:
    # cmark-gfm's rule, which GitHub renders with: ASCII punctuation plus the Unicode P*
    # categories. Symbols such as ＋ ＝ › ★ are not punctuation there.
    return (c.isascii() and not c.isalnum() and not c.isspace()) or unicodedata.category(
        c
    ).startswith("P")


_TABLE_SEP = re.compile(r"^\s*\|?\s*:?-{3,}")
_TABLE_CELL_SEP = re.compile(r"(?<!\\)\|")
_TABLE_DASHES = re.compile(r":?-+:?")
# A single kana can end a noun (e.g. 影響の広がり or 値は一つ). Require a recognizable
# predicate ending before classifying a punctuation-free cell as plain style.
_TABLE_PLAIN_END = re.compile(
    r"(?:である|する|できる|ない|かった|した|[一-鿿][ぁ-ゖ]*[うくすぬむぶぐる]"
    r"|[一-鿿](?<![一二三四五六七八九十幾])[ぁ-ゖ]*つ)$"
)


def table_cells(line: str) -> list[str]:
    cells = _TABLE_CELL_SEP.split(line.strip())
    if len(cells) < 2:
        return []
    if not cells[0]:
        cells = cells[1:]
    if not cells[-1]:
        cells = cells[:-1]
    return [cell.strip() for cell in cells]


def check_mixed_table_styles(src: str, body: str, f: Findings) -> None:
    header = []
    start = 0
    plain = polite = 0
    for line, raw in enumerate(style_source(body).splitlines() + [""], 1):
        cells = table_cells(raw)
        if cells and header and len(header) == len(cells) and all(_TABLE_DASHES.fullmatch(c) for c in cells):
            start = line - 1
            plain = polite = 0
        elif start and cells:
            for cell in cells:
                for part in re.split(r"<br\s*/?>", cell, flags=re.I):
                    for sentence in style_text(part).split("。"):
                        ending = sentence_ending(sentence)
                        if POLITE_END_RE.search(ending):
                            polite = polite or line
                        elif _TABLE_PLAIN_END.search(ending):
                            plain = plain or line
        elif start:
            if plain and polite:
                f.error(f"{src}:{start}: mixed plain and polite table styles "
                        f"(plain at line {plain}, polite at line {polite}) (CONVENTIONS §11)")
            start = 0
        header = cells


def check_tables(files: list[str], f: Findings) -> None:
    """Is a table cut in two by a blank line?

    A blank line ends a GFM table, so the rows after it render as one paragraph of pipes,
    on GitHub, in the Console and on the docs site alike. A blank line between two rows is
    therefore always a mistake, unless what follows is a new table with its own separator
    row. The shipped runbooks are read as part of the guide, so they are checked too.
    """
    runbooks = [os.path.join(ROOT, p) for p in CLOSURE_EXEMPT if os.path.isfile(os.path.join(ROOT, p))]
    for path in sorted(set(files + runbooks)):
        with open(path, encoding="utf-8") as fh:
            body = fh.read()
        lines = body.splitlines()
        src = rel(path)
        if tree(src) == "guide" and is_ja(src) and src != "guide/ref/glossary.ja.md":
            check_mixed_table_styles(src, body, f)
        fence = False
        for i, line in enumerate(lines):
            if line.lstrip().startswith("```"):
                fence = not fence
            if fence or line.strip() or not 0 < i < len(lines) - 1:
                continue
            prev, nxt = lines[i - 1].lstrip(), lines[i + 1].lstrip()
            new_table = i + 2 < len(lines) and _TABLE_SEP.match(lines[i + 2])
            if prev.startswith("|") and nxt.startswith("|") and not new_table:
                f.errors.append(
                    f"{rel(path)}:{i + 1}: blank line inside a table; the rows after it render "
                    "as plain text with pipes. Remove the blank line"
                )


# Pages written to the task-page rules (docs/CONVENTIONS.md §12), relative to guide/.
# A directory ends with "/". The old chapters are not listed: they cite ADRs freely and
# are replaced page by page.
TASK_PAGES = (
    "user/", "ref/cli/", "ref/aws-profiles.", "ref/aws-ssm.", "ref/bedrock-route.", "ref/console-ui.",
    "ref/deploy-decisions.",
    "admin/overview.", "admin/members/", "admin/access/", "admin/defaults/", "admin/resources/",
    "admin/audit.", "admin/usage.", "admin/mcp-distribute.", "admin/memory-outside.", "admin/watch-sources.",
    "operate/overview.", "operate/choose.", "operate/install.", "operate/install-decisions.",
    "operate/run/",
    "operate/signin/", "operate/diagnose/", "operate/secure/",
    "operate/keys/", "operate/aws-ecs/",
    "operate/engines/",
    "operate/compose/", "operate/native/", "operate/wsl.", "operate/aws-ec2-single.",
    "operate/kubernetes/",
)

# What a reader of a task page has no use for: why it was decided, when it was measured,
# which issue changed it. Those stay in docs/; the page states the rule as it is now.
_HISTORY = (
    (re.compile(r"\bADR[ -]?\d{4}\b"), "an ADR number"),
    (re.compile(r"docs/(?:log|decisions)\b"), "a path into docs/"),
    (re.compile(r"(?<![\w/(#-])#\d{3,}\b"), "an issue number"),
    (re.compile(r"\b20\d\d-\d\d-\d\d\b"), "a date"),
)


def check_history(files: list[str], f: Findings) -> None:
    """Does a task page talk about its own history?

    A task page tells the reader what to do and what happens now. An ADR number, a
    journal path, an issue number or the date something was measured sends them after a
    story they did not ask for, and goes stale. Code blocks and inline code are skipped:
    an example may show a date.
    """
    for path in files:
        r = os.path.relpath(path, GUIDE).replace(os.sep, "/")
        if r.startswith("..") or not any(r.startswith(t) for t in TASK_PAGES):
            continue
        with open(path, encoding="utf-8") as fh:
            lines = fh.read().splitlines()
        fence = False
        for i, line in enumerate(lines, 1):
            if line.lstrip().startswith("```"):
                fence = not fence
                continue
            if fence:
                continue
            if line.startswith("# "):
                title = line[2:].strip()
                if re.search(r"社内|自社|御社|\bin-house\b|\byour company", title):
                    f.errors.append(f"{rel(path)}:{i}: the title carries a preamble ({title}); name the task only "
                                    "(CONVENTIONS §12)")
                if re.search(r"[）)]$", title):
                    f.errors.append(f"{rel(path)}:{i}: the title ends in a parenthesis ({title}); put the tool's "
                                    "name in the verb phrase (CONVENTIONS §12)")
            text = re.sub(r"`[^`]*`", "", line)
            for pat, what in _HISTORY:
                m = pat.search(text)
                if m:
                    f.errors.append(
                        f"{rel(path)}:{i}: {what} ({m.group(0)}) on a task page. State the rule as it is "
                        "now and leave the history in docs/ (CONVENTIONS §12)"
                    )


REDIRECTS = os.path.join(GUIDE, "_redirects.tsv")

# Where a path into guide/ is written outside guide/ itself. All of these are read by
# someone who follows the path literally: the policy and topic notes by every agent, the
# Go error text and the Console by users, the runbooks by operators. docs/decisions,
# docs/log and the published release notes are frozen records and keep the path they
# were written with.
REDIRECT_POINTER_ROOTS = (
    ("workspace/workspace-notes.md", ()),
    ("workspace/notes", (".md",)),
    ("workspace/agent", (".go", ".md", ".tsv")),
    ("control-plane", (".go",)),
    ("console/src", (".ts", ".tsx")),
    ("deploy", (".md",)),
    ("docs/build", (".md",)),
)


def load_redirects(f: Findings, path: str = "") -> list[tuple[int, str, str]]:
    """Read guide/_redirects.tsv as (line number, old, new), both relative to guide/.

    A row names the English page; the Japanese counterpart (`X.ja.md`) is redirected the
    same way without a row of its own, so the two languages cannot drift apart.
    """
    path = path or REDIRECTS
    if not os.path.exists(path):
        return []
    rows = []
    with open(path, encoding="utf-8") as fh:
        for n, line in enumerate(fh, 1):
            line = line.rstrip("\n")
            if not line.strip() or line.startswith("#"):
                continue
            cols = line.split("\t")
            if len(cols) != 2 or not all(cols):
                f.errors.append(f"guide/_redirects.tsv:{n}: want two tab-separated columns, old and new")
                continue
            rows.append((n, cols[0], cols[1]))
    return rows


def check_redirects(files: list[str], f: Findings) -> None:
    """Does every moved page leave a working redirect, and does nothing still use the old path?

    Pages move when the guide is rewritten into task pages (ADR 0131). An old path lives
    on in places no link checker follows: the policy and topic notes every agent reads,
    Go error text, Console strings, runbooks, and readers' bookmarks. The redirect map
    keeps the bookmarks working (the docs site turns it into HTTP redirects), and this
    check turns every other leftover into an error that names the new path, so moving a
    page cannot silently strand a pointer.

    A row is `old<TAB>new`. `old` is a page that no longer exists, or `page.md#anchor`
    for a section that moved out of a page that still does. `new` must exist, with its
    anchor if it has one, and must not itself be redirected (no chains).
    """
    rows = load_redirects(f)
    if not rows:
        return
    olds = {old for _, old, _ in rows}
    pairs = []
    for n, old, new in rows:
        where = f"guide/_redirects.tsv:{n}"
        for path in (old, new):
            if not path.split("#")[0].endswith(".md") or path.endswith(".ja.md") or ".." in path:
                f.errors.append(f"{where}: '{path}' must be an English .md page relative to guide/")
        if sum(o == old for _, o, _ in rows) > 1:
            f.errors.append(f"{where}: '{old}' is redirected more than once")
        old_page, _, old_anchor = old.partition("#")
        new_page, _, new_anchor = new.partition("#")
        for lang_old, lang_new in ((old_page, new_page), (counterpart(old_page), counterpart(new_page))):
            if not old_anchor and os.path.exists(os.path.join(GUIDE, lang_old)):
                f.errors.append(f"{where}: guide/{lang_old} still exists; a page that moved is removed")
            target = os.path.join(GUIDE, lang_new)
            if not os.path.exists(target):
                f.errors.append(f"{where}: guide/{lang_new} does not exist")
            elif new_anchor and lang_new == new_page and new_anchor not in heading_slugs(target):
                f.errors.append(f"{where}: guide/{new_page} has no heading with the id '{new_anchor}'")
        if new in olds or new_page in olds:
            f.errors.append(f"{where}: '{new}' is itself redirected; point at the final page")
        for lang_old, lang_new in ((old, new), (counterpart(old_page) + old[len(old_page):],
                                                counterpart(new_page) + new[len(new_page):])):
            # A path ends at a character that cannot continue it; `#` stays in, so that
            # a page-level row does not also fire on `page.md#anchor` of a section row.
            pairs.append((re.compile(r"(?<![A-Za-z0-9_./-])(?:guide/)?" + re.escape(lang_old)
                                     + (r"(?![A-Za-z0-9_.-])" if old_anchor else r"(?![A-Za-z0-9_.#-])")),
                          lang_old, lang_new))

    # Code also names a page without its extension: the Console's guideLinkProps("user/preview/browser-pane")
    # turns it into a site URL itself. That form is only matched as a whole string literal in code, where a
    # page path cannot be mistaken for prose; it may carry an anchor ("user/preview/browser-pane#section").
    bare = []
    for _, old, new in rows:
        if "#" in old:
            continue
        old_bare, new_bare = old[: -len(".md")], new.partition("#")[0][: -len(".md")]
        bare.append((re.compile(r"(?<=[\"'`])(?:guide/)?" + re.escape(old_bare) + r"(?=[\"'`#])"),
                     old_bare, new_bare))

    candidates = list(files)
    for rel_root, exts in REDIRECT_POINTER_ROOTS:
        base = os.path.join(ROOT, rel_root)
        if os.path.isfile(base):
            candidates.append(base)
            continue
        for dirpath, dirnames, filenames in os.walk(base):
            # testdata holds goldens generated from the Go text that is scanned here;
            # regenerating them follows from fixing the source.
            dirnames[:] = [d for d in dirnames if d not in ("node_modules", "testdata")]
            candidates += [os.path.join(dirpath, n) for n in filenames if n.endswith(exts)]
    # Markdown links are relative (`terminal.md`, `../files/terminal.md`), so they
    # are resolved against the linking file and compared as guide-relative paths.
    moved = {}
    for _, old, new in rows:
        old_page, _, old_anchor = old.partition("#")
        new_page, _, new_anchor = new.partition("#")
        moved[(old_page, old_anchor)] = new
        moved[(counterpart(old_page), old_anchor)] = counterpart(new_page) + (f"#{new_anchor}" if new_anchor else "")
    frozen = (os.path.join(DOCS, "decisions") + os.sep, os.path.join(DOCS, "log") + os.sep,
              os.path.join(ROOT, "deploy", "release", "notes") + os.sep)
    for path in sorted(set(candidates)):
        if path.startswith(frozen) or path == REDIRECTS:
            continue
        body = read(path)
        reported: set[int] = set()  # lines already reported, so a link is not reported again as text
        if path.endswith(".md"):
            for m in LINK_RE.finditer(body):
                target = m.group(2)
                if target.startswith(("http://", "https://", "mailto:", "#", "/")):
                    continue
                page, _, anchor = target.partition("#")
                resolved = os.path.normpath(os.path.join(os.path.dirname(path), page))
                if not resolved.startswith(GUIDE + os.sep):
                    continue
                key = os.path.relpath(resolved, GUIDE).replace(os.sep, "/")
                new = moved.get((key, anchor))
                if not new and moved.get((key, "")):
                    # The whole page moved, so its headings moved with it.
                    new = moved[(key, "")] + (f"#{anchor}" if anchor else "")
                if new:
                    line = body.count("\n", 0, m.start()) + 1
                    reported.add(line)
                    f.errors.append(f"{rel(path)}:{line}: link to '{key}{'#' + anchor if anchor else ''}' "
                                    f"moved to '{new}' (guide/_redirects.tsv)")
        code = path.endswith((".go", ".ts", ".tsx"))
        for rx, old, new in pairs + (bare if code else []):
            if old.split("#")[0].rsplit("/", 1)[-1] not in body:
                continue
            for m in rx.finditer(body):
                line = body.count("\n", 0, m.start()) + 1
                if line in reported:
                    continue
                reported.add(line)
                f.errors.append(f"{rel(path)}:{line}: '{old}' moved to '{new}' (guide/_redirects.tsv); "
                                "point at the new path")


# A literal page id handed to console/src/lib/guideDocs.ts, with its optional anchor: a string
# used in both languages, or `{ en: "…", ja: "…" }` (either order) when the translated
# headings differ. The object is captured whole and its fields read by CONSOLE_GUIDE_FIELD_RE.
_Q = r"[\"'`]"
CONSOLE_GUIDE_CALL_RE = re.compile(
    r"\b(?:openGuidePage|guideLinkProps|guideUrl)\(\s*" + _Q + r"([^\"'`]+)" + _Q
    + r"(?:\s*,\s*(?:" + _Q + r"([^\"'`]*)" + _Q + r"|(\{[^{}]*\})))?"
)
CONSOLE_GUIDE_FIELD_RE = re.compile(r"[\"']?\b(en|ja)[\"']?\s*:\s*" + _Q + r"([^\"'`]*)" + _Q)


# A guide page written into a Console string as a file path ("guide/admin/x.md", "user/y.ja.md"):
# the reader has no such file, so a string names the page and the component links it.
# The edges are ASCII-only on purpose: Python's \w includes CJK, and a Japanese string glues a
# path straight onto its text ("参照guide/README.ja.md").
CONSOLE_GUIDE_PATH_RE = re.compile(
    r"(?<![A-Za-z0-9_./-])(?:guide/[A-Za-z0-9_./-]*?|(?:user|admin|ref|operate)/[A-Za-z0-9_./-]+?)\.md(?![A-Za-z0-9_])"
)


def check_console_guide(f: Findings) -> None:
    """Does every guide page the Console links to exist in guide/, with its anchor, in both languages?

    The Console opens the guide on the docs site (`lib/guideDocs.ts`), so a page id that
    names no page is a 404 that no link checker follows and no test notices. A page id is the
    path under guide/ without extension; the anchor is a heading id under the Console's slug
    rule, which the site also uses. Test files are skipped: their ids are fixtures.

    The i18n catalogues must not name a guide page by file path either: the guide opens on
    the site, so such a string sends the reader to a file they cannot open. Give the page's
    title in the string and link it with guideLinkProps instead.
    """
    locales = os.path.join(ROOT, "console", "src", "lib", "i18n", "locales")
    for dirpath, dirnames, filenames in os.walk(os.path.join(ROOT, "console", "src")):
        dirnames[:] = [d for d in dirnames if d != "node_modules"]
        for name in sorted(filenames):
            if not name.endswith((".ts", ".tsx")) or ".test." in name:
                continue
            path = os.path.join(dirpath, name)
            body = read(path)
            if path.startswith(locales + os.sep):
                for m in CONSOLE_GUIDE_PATH_RE.finditer(body):
                    line = body.count("\n", 0, m.start()) + 1
                    f.errors.append(f"{os.path.relpath(path, ROOT)}:{line}: '{m.group(0)}' names a guide page as a "
                                    "file; name the page and link it with guideLinkProps (lib/guideDocs.ts)")
            for m in CONSOLE_GUIDE_CALL_RE.finditer(body):
                line = body.count("\n", 0, m.start()) + 1
                where = f"{os.path.relpath(path, ROOT)}:{line}"
                page, _, inline = m.group(1).partition("#")
                both = m.group(2) if m.group(2) is not None else inline
                per_lang = {}
                if m.group(3) is not None:
                    per_lang = dict(CONSOLE_GUIDE_FIELD_RE.findall(m.group(3)))
                    if set(per_lang) != {"en", "ja"}:
                        f.errors.append(f"{where}: the anchor object must give both en and ja as string literals")
                for lang, anchor in (("en", per_lang.get("en", both)), ("ja", per_lang.get("ja", both))):
                    rel_page = f"{page}.md" if lang == "en" else f"{page}.ja.md"
                    target = os.path.join(GUIDE, rel_page)
                    if not os.path.isfile(target):
                        f.errors.append(f"{where}: guide page '{page}' has no guide/{rel_page}")
                    elif anchor and anchor not in heading_slugs(target):
                        f.errors.append(
                            f"{where}: guide/{rel_page} has no heading with the id '{anchor}'"
                            + ("; pass { en, ja } when the languages' headings differ" if anchor == both else "")
                        )


# Kana attached to the preceding bold text. A separate Latin word, number or
# Japanese label still needs its normal spacing.
BOLD_TRAILING_SPACE_RE = re.compile(
    r"[ \t]+(?!(?:もし|のちほど|とにかく))"
    r"(?:を|が|の|に|で|へ|と|は|も|や|から|まで|より|なら|だけ|"
    r"する|し(?:ます|た|て|ない)|され|でき|ください|です)"
)


def check_emphasis(files: list[str], f: Findings) -> None:
    """Does every `**` render as bold on GitHub, rather than as raw asterisks?

    GitHub renders with plain CommonMark: the release notes (the dist repository's
    Release bodies) and every page of guide/ and docs/ read on github.com. There a `**`
    next to punctuation counts only when its other side is whitespace or punctuation,
    and the full-width brackets and stops of Japanese (「」（）、。) are all punctuation,
    while Japanese has no spaces to save it. So `用の**「推論エンジン」**の画面` shows the
    raw asterisks on GitHub, while the Console, which retries such runs
    (console/src/features/viewer/markdown.ts), renders it bold: nobody who only reads the guide in
    the Console sees it. 0.21.0 and 0.23.0 were published that way, and over 800 such
    runs had piled up in guide/ and docs/. Keep the bracket outside the bold
    (`「**推論エンジン**」の`), the stop too (`**…しない**。`), or put a space on the
    outer side. Symbols such as ＋ ＝ › are not punctuation in cmark-gfm, so
    `（…）**＋` does not close either.

    Within each paragraph, list item or table cell (code removed), runs are paired the
    way CommonMark pairs them: a right-flanking run closes the nearest open one, a
    left-flanking run opens, and a run that does neither, or an opener left unclosed,
    shows as raw asterisks. Runs of two or more `*` are checked; single `*` and `_` are not.
    """
    def bad(path: str, body: str, start: int, block: str, i: int, what: str) -> None:
        line = body.count("\n", 0, start + i) + 1
        f.errors.append(
            f"{rel(path)}:{line}: this ** {what} on GitHub, which shows it as-is "
            f"(…{block[max(0, i - 8):i + 10].strip()}…); keep punctuation such as "
            "「」（）。 outside the bold, or put a space on the outer side"
        )

    notes = []
    if os.path.isdir(RELEASE_NOTES):
        notes = [
            os.path.join(RELEASE_NOTES, n)
            for n in sorted(os.listdir(RELEASE_NOTES))
            if n.endswith(".md")
        ]
    for path in files + notes:
        src = rel(path)
        ja_guide = tree(src) == "guide" and is_ja(src)
        body = read(path)
        if ja_guide:
            body = style_source(body)
        else:
            body = FENCE_RE.sub(lambda m: re.sub(r"[^\n]", " ", m.group()), body)
        # A code span is masked but keeps its backticks: the delimiter next to it sees a
        # backtick, which is punctuation. Spans may wrap onto the next line.
        body = CODE_SPAN_RE.sub(
            lambda m: m.group(1) + re.sub(r"[^\n]", "x", m.group(2)) + m.group(1), body
        )
        body = re.sub(r"\\[*_`\\]", "xx", body)  # an escaped character is text
        for start, block_end in md_blocks(body):
            block = body[start:block_end]
            quotes = list(STYLE_LITERAL_RE.finditer(block)) if ja_guide else []
            openers: list[int] = []
            for m in STRONG_RE.finditer(block):
                i = m.start()
                j = m.end()
                before = block[i - 1] if i > 0 else " "
                after = block[j] if j < len(block) else " "
                left = not after.isspace() and (
                    not _md_punct(after) or before.isspace() or _md_punct(before)
                )
                right = not before.isspace() and (
                    not _md_punct(before) or after.isspace() or _md_punct(after)
                )
                if right and openers:
                    openers.pop()
                    if (ja_guide and (before.isalnum() or before == "ー")
                            and BOLD_TRAILING_SPACE_RE.match(block, j)
                            and not any(q.start() < i < q.end() for q in quotes)):
                        line = body.count("\n", 0, start + i) + 1
                        f.error(f"{src}:{line}: unnecessary space after bold before Japanese "
                                "text (CONVENTIONS §11)")
                elif left:
                    openers.append(i)
                else:
                    bad(path, body, start, block, i, "neither opens nor closes bold")
            for i in openers:
                bad(path, body, start, block, i, "is never closed")


# --- UI labels ----------------------------------------------------------------
# A label the guide tells the reader to click must exist in the Console of the same
# language. A rename in locales/en leaves the English chapter naming a button that is
# gone while the Japanese twin is still right, and nothing else notices.
#
# Only a bold span that is also *quoted* counts as a label: "**Stop**" in English,
# 「**停止する**」 in Japanese. Bold alone is mostly emphasis (measured over the tree
# when this was written: 5182 bold spans, 891 absent from the catalogue and nearly all
# of them emphasis, against 522 quoted spans with 3 non-labels), so widening the rule
# would bury a real stale label under noise.
LOCALES = os.path.join(ROOT, "console", "src", "lib", "i18n", "locales")
# Deliberate non-labels (an example message to type, not a button), one
# `<repo path>: <text>` per line.
LABEL_ALLOWLIST = os.path.join(ROOT, "scripts", "docs-label-allowlist.txt")
# A span that stands for a value the Console fills in: an ellipsis, <x> / ‹x›, a
# {placeholder}, a stand-in letter or a number.
LABEL_WILD_RE = re.compile(r"…|\.\.\.|‹[^›]*›|<[^>]*>|\{[^}]*\}|\b[NXM]\b|\d+")
# One bold span can name a path or several labels: "Settings → Agents", "Slides / Source".
# The coarse separators are tried first so a comma inside one sentence-long label survives.
LABEL_SPLITS = (
    re.compile(r"\s*(?:→|›|＞|>|\s/\s|／)\s*"),
    re.compile(r"\s*(?:、|,)\s*"),
)
LABEL_QUOTED_RE = re.compile(r"\"([^\"]+)\"|“([^”]+)”|「([^」]+)」|『([^』]+)』")
# A leading "+" / "＋" is the icon drawn beside the label, not part of it.
LABEL_ICON_RE = re.compile(r"^[+＋]\s*")
LABEL_MIN_LITERAL = 2
LABEL_MIN_PATTERN = 5
# A quote that stops short of the whole label must be at least this long ("For" starts
# a hundred labels and says nothing about any of them).
LABEL_MIN_CUT = 4
LABEL_QUOTES = "\"“”「」『』‘’'"
# A span may wrap onto the next line but never over a blank one.
BOLD_RE = re.compile(r"\*\*((?:[^*\n]|\n(?!\s*\n))+?)\*\*")


def label_norm(text: str) -> str:
    text = re.sub(r"\s+", " ", text.replace("\u00a0", " ")).strip()
    return text.strip(":：。. ")


def label_literal(text: str) -> int:
    """How many characters of `text` are fixed once placeholders and spacing are gone.

    A value that is nothing but a placeholder ("{count}") or a guide span of "N" would
    match every label, so neither is allowed to stand in for one. A catalogue value needs
    more than a guide span (LABEL_MIN_PATTERN): "from {name}" would otherwise accept any
    sentence that starts with "From".
    """
    fixed = re.sub(r"[\W_]", "", LABEL_WILD_RE.sub("", text))
    return sum(2 if ord(c) > 0x2E7F else 1 for c in fixed)  # a CJK character says more


def label_regex(text: str) -> re.Pattern[str]:
    """`text` with each placeholder replaced by "anything", the rest literal."""
    out: list[str] = []
    last = 0
    for m in LABEL_WILD_RE.finditer(text):
        out += [re.escape(text[last : m.start()]), ".+?"]
        last = m.end()
    out.append(re.escape(text[last:]))
    return re.compile("".join(out), re.I)


class LabelCatalogue:
    """Every string a locale's catalogue can show, normalised for comparison.

    Reads each string literal of the domain files rather than only `"key": "value"`
    pairs, so a value split over lines, a ternary or a comment never hides a label. A
    literal that is a key is in the set too; no guide label equals a dotted key.
    """

    def __init__(self, locale: str) -> None:
        folder = os.path.join(LOCALES, locale)
        values: set[str] = set()
        if os.path.isdir(folder):
            for name in sorted(os.listdir(folder)):
                if name.endswith(".ts") and not name.endswith(".test.ts"):
                    for kind, value, _ in ts_tokens(read(os.path.join(folder, name))):
                        if kind == "str" and value:
                            values.add(label_norm(value).casefold())
        values.discard("")
        self.sorted = sorted(values)
        # A value with placeholders matches the concrete text the guide quotes
        # ("Fast-forward from {ref}" vs "Fast-forward from origin/develop").
        self.patterns = [
            label_regex(v) for v in self.sorted if "{" in v and label_pattern_ok(v)
        ]

    def knows(self, text: str) -> bool:
        """Is `text` a catalogue value, the leading part of one, or one with its
        placeholders filled in? The guide often quotes only the start of a long label,
        but never cuts a word in half: "Credential" is not "Credentials"."""
        t = label_norm(text)
        if not t:
            return True
        # A trailing ellipsis in the guide says "and then more", so it is not part of the cut.
        low = t.rstrip("…. ").rstrip(":： ").casefold() or t.casefold()
        i = bisect.bisect_left(self.sorted, low)
        while i < len(self.sorted) and self.sorted[i].startswith(low):
            full = len(self.sorted[i]) == len(low)
            if label_cut_ok(self.sorted[i], len(low)) and (full or label_literal(low) >= LABEL_MIN_CUT):
                return True
            i += 1
        if LABEL_WILD_RE.search(t) and label_literal(t) >= LABEL_MIN_LITERAL:
            rx = label_regex(t)
            for v in self.sorted:
                m = rx.match(v)
                if m and label_cut_ok(v, m.end()):
                    return True
        return any(rx.fullmatch(t) for rx in self.patterns)


def label_cut_ok(value: str, end: int) -> bool:
    """May a quote stop at `end` in `value`? Not between two letters or digits (Japanese
    characters count as letters, so a cut inside a word fails there too)."""
    return end >= len(value) or not (value[end - 1].isalnum() and value[end].isalnum())


def label_pattern_ok(value: str) -> bool:
    """May a catalogue value with placeholders stand in for the concrete text a guide quotes?

    Only if it fixes enough: a Latin value needs two words besides its placeholders, or
    "Delete {name}" and "From {name}" would accept any "Delete ..." / "From ...".
    """
    if label_literal(value) < LABEL_MIN_PATTERN:
        return False
    fixed = LABEL_WILD_RE.sub(" ", value)
    if re.search(r"[^\x00-\u2e7f]", fixed):
        return True
    return len(re.findall(r"[A-Za-z0-9]+", fixed)) >= 2


def span_labels(text: str) -> list[str]:
    """The labels a bold span names. A span wrapped in quotes names whatever sits inside
    its quote pairs; anything else is one label as written."""
    if text[:1] in LABEL_QUOTES and text[-1:] in LABEL_QUOTES:
        found = [next(g for g in m.groups() if g) for m in LABEL_QUOTED_RE.finditer(text)]
        if found:
            return found
    return [text.strip(LABEL_QUOTES)]


def known_label(cat: LabelCatalogue, text: str) -> bool:
    """`text` as a whole, or every piece of it once split at path arrows and slashes and
    then at commas. A shape with nothing fixed in it ("+N", "≈$X") is not a name."""
    text = LABEL_ICON_RE.sub("", text.strip(LABEL_QUOTES + " "))
    if label_literal(text) < LABEL_MIN_LITERAL or cat.knows(text):
        return True
    for split in LABEL_SPLITS:
        pieces = [x for x in split.split(text) if x.strip()]
        if len(pieces) > 1 and all(known_label(cat, x) for x in pieces):
            return True
    return False


def label_allowlist() -> set[tuple[str, str]]:
    out: set[tuple[str, str]] = set()
    if not os.path.exists(LABEL_ALLOWLIST):
        return out
    for line in read(LABEL_ALLOWLIST).splitlines():
        line = line.strip()
        if line and not line.startswith("#") and ": " in line:
            path, text = line.split(": ", 1)
            out.add((path.strip(), label_norm(text)))
    return out


def bold_labels(body: str) -> list[tuple[int, str]]:
    """(line, text) of each quoted bold span outside code and front matter."""
    body = FM_RE.sub(lambda m: re.sub(r"[^\n]", "", m.group(0)), body, count=1)
    body = strip_fenced_blocks(body)
    body = CODE_SPAN_RE.sub(lambda m: re.sub(r"[^\n]", " ", m.group(0)), body)
    out: list[tuple[int, str]] = []
    for m in BOLD_RE.finditer(body):
        # A wrapped line is a space in English and nothing between two Japanese characters.
        text = re.sub(r"(?<=[^\x00-\u2e7f])\s*\n\s*(?=[^\x00-\u2e7f])", "", m.group(1))
        text = re.sub(r"\s+", " ", text).strip()
        before = body[m.start() - 1 : m.start()]
        after = body[m.end() : m.end() + 1]
        wrapped = text[:1] in "\"“" and text[-1:] in "\"”"
        outside = (before, after) in (("「", "」"), ("\"", "\""), ("“", "”"), ("『", "』"))
        if wrapped or outside:
            out.append((body.count("\n", 0, m.start()) + 1, text))
    return out


def check_labels(files: list[str], f: Findings) -> None:
    """Does every quoted bold label in guide/user and guide/admin exist in the Console?

    English files are read against locales/en and `.ja.md` against locales/ja. An
    unreadable catalogue is an error, never a skip: a check that read nothing finds
    nothing, which looks the same as a clean tree.
    """
    cats: dict[bool, LabelCatalogue] = {}
    allow = label_allowlist()
    for ja in (False, True):
        cats[ja] = LabelCatalogue("ja" if ja else "en")
        if not cats[ja].sorted:
            f.error(f"console/src/lib/i18n/locales/{'ja' if ja else 'en'}: no strings could be read")
            return
    for path in files:
        src = rel(path)
        if shelf(src) not in READER_FACING:
            continue
        cat = cats[is_ja(src)]
        for line, text in bold_labels(read(path)):
            if (src, label_norm(text.strip(LABEL_QUOTES))) in allow:
                continue  # an exempt example, not a screen string
            if all(known_label(cat, label) for label in span_labels(text)):
                continue
            f.error(
                f"{src}:{line}: bold label {text!r} is not in the Console's "
                f"{'ja' if is_ja(src) else 'en'} catalogue (renamed? fix the guide;"
                " not a label? list it in scripts/docs-label-allowlist.txt)"
            )


# A chapter this long is hard to hold in one read. A warning, not an error, and never
# promoted by --strict: two settings/troubleshooting chapters are knowingly over, and
# splitting a chapter is an editorial decision no gate should force.
CHAPTER_LINE_BUDGET = 600
BULLET_CHAR_BUDGET = 250


def check_size(files: list[str], f: Findings) -> None:
    for path in files:
        src = rel(path)
        if tree(src) != "guide":
            continue
        if is_ja(src):
            for line, text, item in style_blocks(read(path)):
                if item and (length := len(style_text(text))) > BULLET_CHAR_BUDGET:
                    f.error(f"{src}:{line}: {length}-character list item exceeds the "
                            f"{BULLET_CHAR_BUDGET}-character budget (CONVENTIONS §11)")
        if shelf(src) not in LIVING or is_shelf_readme(src):
            continue
        n = read(path).count("\n")
        if n > CHAPTER_LINE_BUDGET:
            f.warn(f"{src}: {n} lines exceeds the {CHAPTER_LINE_BUDGET}-line chapter budget")


_cache: dict[str, str] = {}


def read(path: str) -> str:
    if path not in _cache:
        with open(path, encoding="utf-8") as fh:
            _cache[path] = fh.read()
    return _cache[path]


def main() -> int:
    ap = argparse.ArgumentParser(description=__doc__)
    ap.add_argument(
        "--strict", action="store_true", help="enforce legacy vocabulary rules on every applicable guide page"
    )
    ap.add_argument(
        "--only",
        default="",
        help=(
            "comma-separated check names "
            "(links,anchors,closure,chapters,index,lang,header,vocab,polite,frozen,"
            "ref,mcp,image,settings,features,knowledge,notes,site,tables,redirects,console-guide,emphasis,labels,history,size)"
        ),
    )
    args = ap.parse_args()

    want = set(filter(None, args.only.split(",")))
    run = lambda name: not want or name in want  # noqa: E731

    files = all_docs()
    root = root_docs()
    f = Findings()
    if run("links"):
        check_links(files + root, f)
    if run("anchors"):
        check_anchors(files + root, f)
    if run("closure"):
        check_closure(files, f)
    if run("chapters"):
        check_chapters(files, f)
    if run("index"):
        check_index(files, f)
    if run("lang"):
        check_lang(files, f)
    if run("header"):
        check_header(files, f, args.strict)
    if run("vocab"):
        check_vocab(files, f, args.strict)
    if run("polite"):
        check_polite(files, f)
    if run("frozen"):
        check_frozen(files, f)
    if run("ref"):
        check_ref(f)
        check_ref_parity(f)
        check_deploy_decisions(f)
    if run("mcp"):
        check_mcp(f)
    if run("image"):
        check_image(f)
    if run("settings"):
        check_settings(f)
    if run("features"):
        check_features(f)
    if run("knowledge"):
        check_knowledge(f)
    if run("notes"):
        check_notes(f)
    if run("site"):
        check_site_urls(f)
    if run("tables"):
        check_tables(files + root, f)
    if run("redirects"):
        check_redirects(files + root, f)
    if run("console-guide"):
        check_console_guide(f)
    if run("emphasis"):
        check_emphasis(files, f)
    if run("labels"):
        check_labels(files, f)
    if run("history"):
        check_history(files, f)
    if run("size"):
        check_size(files, f)

    for w in f.warns:
        print(f"warn: {w}")
    for e in f.errors:
        print(f"ERROR: {e}")
    print(
        f"\ndocs-check: {len(files) + len(root)} files, "
        f"{len(f.errors)} error(s), {len(f.warns)} warning(s)"
    )
    return 1 if f.errors else 0


if __name__ == "__main__":
    sys.exit(main())
