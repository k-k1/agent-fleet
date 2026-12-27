# Writing conventions

English | [日本語](CONVENTIONS.ja.md)

These rules apply to every file on every shelf. `scripts/docs-check.py` enforces the
mechanical parts; run it before you push.

```
python3 scripts/docs-check.py           # what CI runs
python3 scripts/docs-check.py --strict  # also enforce legacy vocabulary rules on guide pages; size warnings stay warnings
```

## 1. One lifetime per file

This is the rule the previous layout lost, and the reason it collapsed. Three kinds of
text age at different speeds, and **they must never share a file**:

| Lifetime | Where it goes |
|---|---|
| Changes whenever the code changes — specs, procedures, capability tables | the shelves under `guide/`, and `docs/build/` |
| Never changes again — a decision, a measurement, an incident, a retired option | `docs/decisions/`, or the frozen `docs/log/` |
| Changes daily — what is running right now | nowhere in the repository. It is public, that state is stale within days, and the deployment itself is the answer |
| Open until someone closes it — follow-ups, residual work, unverified acceptance, the plan ahead | GitHub issues (§10) |

A file that mixes them cannot be reviewed for staleness, because there is no way to
tell which sentences are supposed to still be true. If you catch yourself appending a
"round 7" section to a living document, you are writing a journal: put the durable
conclusion in the living document and the journal in a decision record.

## 2. Shelves are cut by reader, not by genre

A document's home is decided by *who reads it*, never by what kind of document it is.
A genre-cut shelf cannot be shipped to anybody. There are three readers (ADR 0064):

| Reader | Where | Answers | Shipped |
|---|---|---|---|
| Someone deciding whether to try it | root `README.md` / `README.ja.md` | What is this, and do I want it? | GitHub only |
| Someone using it — member, tenant admin, deployment admin | `guide/` | How do I do this? | **into every container** |
| Someone changing the code | `docs/` | How does it work, and why is it like this? | **to nobody** |

**The directory boundary is the distribution boundary.** `guide/` is the only tree that
goes into a container, and it is not cut by role — everyone receives the same thing.

So the rule is one-way:

> **Never link from `guide/` into `docs/`. The other direction is free.**

`docs/` does not exist in the reader's container, so a link into it **resolves in the
repository and breaks in the reader's hands** — the worst kind of breakage, because it
passes every check that only looks at the repository. Saying "the design is covered in
the developer documentation" in prose is correct; making it clickable is not.
`check_closure` enforces this.

## 3. Required front matter

Every file under `guide/` and `docs/build/` starts like this:

```markdown
---
audience: "who this is for, in one clause"
source_of_truth: "what is authoritative if this file disagrees with it"
---

# Title

English | [日本語](title.ja.md)
```

**Always double-quote the values** — a `source_of_truth` value contains colons and
commas.

There is no `updated` field: `git log` already records when a page changed, and a
hand-kept month went stale on a dozen chapters. `check_header` leaves a stray `updated:`
alone, but nothing reads it.

This is information for the writer and for CI, not something the reader came for, so it
does not belong in prose. The Console splits front matter off and renders it as a
metadata panel (`splitYamlFrontMatter`), so it is **demoted out of the body without
being lost**.

`source_of_truth` is what makes staleness survivable. For `docs/build/` it is usually
the code; for `guide/operate/` it is usually a script in `deploy/`; for `guide/user/`
it is the Console itself. State it, so a reader who finds a contradiction knows which
side to believe.

- **Only `source_of_truth` may be inherited from the shelf README.** Where every page of
  a shelf would carry the identical sentence (on `guide/user/` and `guide/admin/` it is
  the Console itself), repeating it page after page carries nothing for the reader.
  State it once in the shelf README and omit it from the pages.
- **A shelf whose values differ cannot omit it.** All ten files in `guide/ref/` say
  something different ("this table is authoritative"; "the screen column is the Console,
  the implementation column is the code"), and that is real information.
- **Do not add a `> Audience: …` block quote underneath.** It restates `audience`. If a
  chapter has one genuinely useful sentence there, write it as the opening of the body,
  not as a quote.

### Search keywords (optional)

A task page that readers look for by a word its prose does not carry (the Japanese
reader types 「ワークツリー」, the page says "worktree") may add one more line:

```markdown
search_keywords: "worktree, working copy, parallel work"
```

- One double-quoted line, comma-separated, in the page's own language: the `.ja.md` twin
  lists the words a Japanese reader types (katakana forms included).
- The site's Starlight conversion emits the value as a hidden element with
  `data-pagefind-weight="7"`, so the page ranks for those words without its prose
  changing (measured in `docs/log/138-docs-search-japanese-compounds.md`).
- Use it for the answer word of a page that ranks too low; do not tag every page. Words
  the title or the first paragraph already carry add nothing.
- `check_header` rejects an unquoted, empty, duplicated or indented value, and any backslash. Nothing in the Console reads it:
  it shows up in the metadata panel like any other key.

## 4. Vocabulary per shelf

- **`guide/user/` and `guide/admin/` speak in screen names only.** The words the
  reader sees in the Console are the correct words. Environment variable names,
  internal kind identifiers, API paths and source file paths are not allowed in prose —
  quote them in a code block if you genuinely must show one. Checked by CI.
- **A label the reader is told to click is written bold and quoted** — `**"Stop"**` in
  English, `「**停止する**」` in Japanese — and must exist in the Console's catalogue of the
  same language (`console/src/lib/i18n/locales/`). Bold without quotes is emphasis and
  is not checked. A quoted bold that is deliberately not a label (a message to type, text
  the Control Plane prints) goes in `scripts/docs-label-allowlist.txt`. Checked by CI
  (`check_labels`).
- **A chapter longer than 600 lines draws a warning** (`CHAPTER_LINE_BUDGET`); it never
  fails the build. Split it when a natural seam exists.
- **`guide/operate/` may use commands, paths and variables** — its reader is at a shell.
- **`guide/ref/` is the screen-term-to-implementation-term table itself**, so both
  vocabularies appear there.
- **`docs/build/` writes in wire contracts and responsibilities**: which process owns
  what, and what the externally visible contract is. **Never cite line numbers**; they
  rot within a week. Point at a grep-able anchor instead — an endpoint path, an env
  name, an error code string — or at the code map.

### Words to avoid on the reader-facing shelves

`driver`, `runtime`, `TUI`, `PTY`, `tmux`, `pane` as an implementation term, `kind` —
these describe how it is built, not what the reader sees. Use them in
`docs/build/`, and in a user-facing document only when the reader has
explicitly asked how the machinery works.

The same rule applies to agents talking to people: say "execution method" and
"Managed", not "driver"; say "session", not "tmux session".

### Writing conventions

- On-screen names are written **Repositories**, **Files**, **Sessions**.
- Session kinds are written `claude`, `codex`, `opencode`, `shell`, `ssm`.
- The product or the speaker may be written Claude, Codex.
- A button is written "Clone"; a command is written `git clone`.
- An **icon** is picture-only, a **status display** is a coloured state, and a **badge**
  is a small count or pane number.
- **The guide describes current behaviour only.** No release status ("fixed in X", "not yet
  released") and no untested hedge ("not yet verified", "untested", "has not been confirmed"). A reader
  cannot act on either, and the sentence is never removed when the work is done. Open work is
  an issue, and a pending live check follows section 10; if a cell or a lever is untested, leave it out
  or state what is known. `scripts/docs-check.py` (`check_vocab`) rejects the common phrasings;
  product terms such as the self-declared app name "(unverified)" are not covered by this rule.

## 5. Bilingual

English is canonical (`X.md`); Japanese lives beside it (`X.ja.md`). Both are updated
in the same change — a shelf with a stale translation is worse than one with none.

- The line right after the H1 is the language switcher, and it is the **only** link
  allowed to cross languages.
- Every other internal link stays inside its language: `.ja.md` files link to
  `.ja.md`. Links into the Japanese-only area (`log/`) point at the same target from
  both languages.
- `decisions/` is bilingual too, on the same terms. An ADR is append-only and
  immutable, so translating one is a translation and not a rewrite: never change the
  wording of a decision, a measurement or a discarded option to make it read better.
- Quote the Console's own strings for UI labels: `console/src/lib/i18n/locales/en/`
  for English, `ja/` for Japanese (one file per domain). Inventing a translation for a button creates a
  term the reader cannot find on screen.

## 6. Say it once, in `guide/ref/`

Capability facts — which agent supports what, which provider supports what, which
deployment target supports what, which role may do what — live in `guide/ref/` and
nowhere else. Other shelves link to the table. Two copies of a matrix means one of them
is already wrong.

It is also that the same question arrives from readers with different stakes. "Does
cursor support plan mode?" comes from the member choosing an agent, from the
administrator deciding what to offer, and from the developer adding an eighth kind. Keep
a copy of the answer on each shelf and **they will drift, and the reader cannot tell
which one is stale.**

`guide/ref/` tables whose axes exist in the code are checked against it: the agent columns
must cover the `Kind*` constants in `workspace/agent/internal/session/session.go`, and
the deployment rows must cover the profiles `NewFactory` accepts in
`control-plane/internal/runtime/runtime.go`. CI compares; it does not generate, so you
keep control of the wording.

**The same applies to a fact no `ref/` table holds.** A fact written in two chapters
drifts into two different wrong answers, and nothing checks it. The engine gateway
token's scope was written in three chapters and was wrong in all three, differently.
So put it where its own question lives, and link from the others: a boundary in
`docs/build/07`, an outward contract in `08`, a responsibility in `03`. A chapter that
needs the fact but does not own it writes the context its own reader needs and links
that section — **it does not restate the fact**, not even word for word. A quotation is
still a second copy, it does not follow the original when that is corrected, and the two
language files cannot quote the same sentence anyway. If a value really has to appear
twice, say in both places that it does, and name the other one.

## 6a. Three ways a true sentence goes wrong

These are the mistakes this tree actually accumulated, each found more than once.

**A number carries what kind of number it is.** A decision record holds measurements,
list-price estimates and thresholds that were never met, often in one paragraph, and the
reader who quotes only the conclusion loses which is which. So say it: "measured on the
production deployment", "estimated from list price × assumed hours", "a condition the
move went ahead without meeting". A start time quoted as current fact turned out to have
been corrected twice by later measurements in the same record.

**Never generalise a contract from the kinds you happened to read.** "Every managed kind
speaks the runtime's session API" and "the conversation always lives in the CLI's native
store" were both written from claude, codex and opencode, and both break on an
in-process kind and on one whose native log is not stable — **for different reasons
each**, which is why one counter-example does not clear the claim. A sentence about
every kind is checked against every registered kind: the `Kind*` constants, each one's
`Driver` and `Capabilities`. Starting with the kind least like the others finds the
mistake soonest, but it does not finish the check.

**Do not claim a list is complete unless something checks it.** An exhaustive list is
true on the day it is written and silently wrong afterwards — and **inverting it is
still a claim about everything**: "reads are not counted" reads as a rule, and the
preview routes count a `GET`. So either say "for example", or invert it *and* keep the
hedge: what the code shows, bounded ("as a rule … for example … these are not a
complete list"). A negative claim about the absence of something ("this is not backed
up") is worth stating flatly, and then only bounded to where you looked: "the templates
declare no backup", not "there is no backup".

## 7. Never link into `docs/log/`

`docs/log/` is a frozen archive. A living document that links there is saying "the real
answer is in the journal", which is how the previous layout ended up with the spec
buried in a 3,400-line work log. Copy the fact you need into the living document and
cite the measurement in place. CI rejects such links.

## 8. Definition of done for a feature

A change that users can see is not finished until:

1. `guide/ref/features.md` has its row.
2. The shelf for the affected reader has its section.
3. If the change settled a question that could plausibly be reopened,
   `docs/decisions/` has the record — including what was rejected and why.

## 9. What each shelf is responsible for

Do not write "what belongs on this shelf" *into a document the reader sees* — that is an
instruction to the writer, not guidance for the reader. **It goes here.**

### `guide/user/` — someone running agents from the Console

- **Write**: one task per page (§12), its steps in the order the reader will actually do
  them; what a screen, badge or menu means; what to try when something looks wrong, and how to tell "still
  working" from "stuck".
- **Do not write**: capability facts (only `guide/ref/` has them); anything the reader
  cannot see on screen (env names, internal identifiers, API paths, source paths);
  administration (`guide/admin/`); installing and keeping a deployment alive
  (`guide/operate/`).
- **Update trigger**: a change to a screen, a flow or a default that the reader would
  notice. **If a feature ships and this shelf says nothing about it, the feature is not
  done** (§8).

### `guide/admin/` — a tenant administrator

- **Write**: how to run members, limits, the audit log and team-wide integrations.
- **Do not write**: settings that span tenants — those belong to the deployment admin.
- **Update trigger**: changes to the tenant settings screens and to permissions.

### `guide/operate/` — whoever installs and keeps a deployment alive

- **Write**: what each step decides, and why it is decided that way.
- **Do not write**: the commands themselves — the runbooks under `deploy/` are
  authoritative and this shelf does not copy them.
- **Update trigger**: a change under `deploy/` that changes what a step means.

### `guide/ref/` — the capability tables everyone consults

- **Write**: the tables for features, agents, repository kinds, deployment targets,
  roles, settings and limits.
- **Do not write**: how to do something (that is the link target's job); an explanation
  of how the tables stay true (§6).
- **Update trigger**: a capability appearing or disappearing. Tables whose axes exist in
  the code are cross-checked by CI.

### `docs/build/` — someone changing the code

- **Write**: wire contracts, responsibilities, data flow, the shape of an extension.
- **Do not write**: user-facing procedures (`guide/`); dated work records (`docs/log/`).
- **Update trigger**: a contract changing.

## 10. Open work is an issue, not a sentence

A decision record and a journal are frozen, so "still to do" written in one of them can
never be marked done — it stays in the prose forever and nobody can list what is still
open. **Anything that is waiting for someone to do it is a GitHub issue.** That covers a
phase that was not built, a finding set aside for another PR, an acceptance run on real
hardware that has not happened, and a residual that a review left.

- **Write issues in English.** The repository is public; the title and the first
  paragraph must make sense to someone who has never read the journal.
- **The issue is short; the evidence stays in the repository.** Link the ADR section or
  the `docs/log/` section that holds the measurements instead of copying them. (Issues
  may link into `log/`; §7 only binds the living shelves.)
- **The record points at the issue, once.** An ADR lists its follow-ups on one line —
  `Follow-ups: #123, #124` — under the Status line; a journal closes its residual list
  with the issue numbers. Adding that line is not a rewrite of a frozen file.
- **Label it when you file it** (`gh issue create --label …`). Pick one type —
  `bug`, `enhancement` or `documentation` — and one priority: `priority: high` for data
  integrity, user-facing regressions or operational risk, `priority: medium` for planned
  work after those, `priority: low` for deferred work. Add `follow-up` for something a
  merged change left behind. `needs-live-run` goes on the PR whose change still needs a
  run on a deployment, and on an issue only in the case kept open below. The issue forms under `.github/ISSUE_TEMPLATE/` set the
  type for issues filed on github.com; `gh issue create` does not use them, and neither
  sets a priority.
- **`needs-live-run` is off by default.** Add it only when something left unverified depends
  on what the tests can only fake:
  - a real agent CLI's screens, events or files;
  - an external service (GitHub, GitLab, Teams, an identity provider);
  - deployment, upgrade, the installer or other infrastructure;
  - or a failure that would lose data, leak information or lock someone out, however rare.

  Otherwise do not add it: a display-only change is checked in headless Chromium before the
  PR; our own logic, database or API is covered by tests; so are timing and other edge
  cases; a trivial change needs neither. A check nobody can arrange (a real usage limit,
  several quiet days) gets no label either. Code that drives an external command such as
  `git` is tested against the real command, not left to a live run.
  - `## Live check` opens with one line saying why the tests cannot settle it, and lists
    only the steps they do not cover. No such line, no label.
  - **The label expires.** Remove it once the change has been in a release for four weeks
    with no failure reported. A check guarding against data loss, a leak or a lock-out does
    not expire, and neither does one whose run failed.
- **Two labels say why an issue is not ready to build.** Each is removed the moment its
  condition ends, so the label always matches the state.
  - `needs-decision`: it cannot be built until the owner decides or an ADR is written.
    The first line of the body (or a pinned comment) states the decision as one question
    with its options. When it is decided, remove the label and write the decision into
    the issue.
  - `blocked`: it waits on something outside the issue — a date, an upstream release,
    another issue. The first line of the body reads `Waiting on: <what>, <when / #N>`.
    Remove the label when the wait ends.
- **Close an issue with a three-line comment**, so the reason survives the closed state:
  the evidence (PR, commit or live-check comment), why it is closed, and what would
  reopen it. Reopening is always fine. The reason is one of:
  - *Completed*: every acceptance item is built, merged and covered by tests. A live check
    that is still owed does not keep the issue open: the last PR says `Closes #N`, carries
    `needs-live-run`, and its `## Live check` section is the one place that check is
    tracked — the sandbox pass before a release runs it from there. An issue left open for
    the same check is a second copy nobody clears (measured: the 2026-11-28 inventory found
    38 such issues, and the verify-in-a-Workspace class had not moved in two days). A failed
    check reopens the issue, or files a `bug` that links the PR.
  - The exception: a check that meets the `needs-live-run` rule above but needs something
    the release's sandbox pass does not have — real hardware, an outside account or
    organisation, a specific host. That one stays as an open issue labelled `needs-live-run`, names what it needs,
    and closes only by the run itself, never on tests plus "not seen live".
  - *Not planned* (`gh issue close N --reason "not planned"`): the premise is gone
    (feature retired, superseded by #N, the CLI or version moved on, measured as no
    longer relevant), or the issue has been idle for 4+ weeks and is not on the current
    roadmap. Name the evidence; age alone is enough only for the second kind, and never
    for an issue labelled `blocked`, `needs-decision` or `needs-live-run`, or one whose
    problem is still real (an open bug, unbuilt planned work). Those are closed only
    after the owner approves them in an inventory pass.
  - *Duplicate / superseded*: point at the issue that carries the work.
- **Umbrella issues do not linger half done.** When part of one is finished and the rest
  is concrete, file the rest as a new `follow-up` issue and close the parent with a
  pointer. An ongoing "keep lowering X" issue (a ceiling, a test time) stays open with
  its target stated in the body.
- **A PR says `Refs #N` only while implementation is left** (a part of a series, a
  finding set aside), not because a live check is owed. When such a PR is merged, its
  author comments on the issue with what remains to build, so the issue body plus its last
  comment always say what is left.
- **Take inventory periodically.** A pass classifies every open issue (done / verify
  here / verify on a deployment / verify unavailable / partial / ready / needs-decision /
  obsolete / waiting) and is recorded as one tracking issue with a table. The
  classifications are proposals until the owner approves the closes.
- **Code comments do not cite issues.** A comment carries the reason, not the history
  (see `AGENTS.md`).
- **An issue is published the moment it is filed**, and it bypasses the secret and
  forbidden-token scans the repository runs. Write it as carefully as a public commit:
  no hostnames of real deployments, account IDs, tokens or customer names.

## 11. Style, terminology, and notation (UI text and the guide)

This section defines the writing style, terminology, and notation for the user guide
(`guide/**/*.{md,ja.md}`) and the Console UI catalogues (`console/src/lib/i18n/locales/{en,ja}/`).
All guide pages should read like standard, neutral OSS technical documentation (comparable to
Kubernetes, Docker, GitHub Docs, or Cloudflare Docs): clear, objective, concise, and predictable.

### Terminology alignment (Japanese UI, glossary, and guide)

Screen terms live in the "Screen" column of `guide/ref/glossary.md` / `guide/ref/glossary.ja.md`.
Both the Japanese UI catalogue (`console/src/lib/i18n/locales/ja/`) and the Japanese guide follow
the standard terminology below (rolled out across the UI and guide under #5839):

| Avoid | Standard term | Notes |
|---|---|---|
| 既定 | デフォルト | e.g. デフォルトではオフ、デフォルト設定、デフォルトリージョン |
| 配備 / 配備管理者 / 配備形態 | デプロイメント / デプロイメント管理者 / デプロイ形態 | Verb stays デプロイする |
| 掃除 | クリーンアップ | e.g. ホームのクリーンアップ. Keep ごみ箱 as-is |
| 作業コピー (when referring to a Git worktree) | ワークツリー (first mention / emphasis: Git ワークツリー) | Use リポジトリ or 作業ディレクトリ for checkouts in general; reserve 作業コピー for Subversion or literal VCS working-copy contexts. Unify mixed `worktree` / ワークツリー prose to ワークツリー |
| 畳む | 折りたたむ | — |
| サインイン方式 / 資格情報の扱い / モデルのルート (UI mismatches) | サインイン方法 / 認証情報の扱い / モデル経路 | Align Console UI labels with guide prose so glossary exceptions are unnecessary |

Keep 実行方式 and ごみ箱 as-is.

### Japanese prose, tone, and vocabulary

- **Neutral, objective technical writing in です・ます調.** Avoid essayist, opinionated, or
  conversational phrasing (`〜で決まり`, `最初に 20 分かけて選んでください`, `〜しても大丈夫`)
  and casual question headings (`〜は戻せる？`). State facts, procedures, constraints, and
  trade-offs plainly.
- **Omit second-person あなた by default.** Drop the subject when it is obvious from context.
  When roles must be distinguished, name the role (`ユーザー`, `メンバー`, `テナント管理者`,
  `デプロイメント管理者`).
- **Use words Japanese engineers actually use.** Prefer standard technical katakana loanwords
  and kanji compounds over forced native-Japanese paraphrases or archaic wording (target ~30–35%
  kanji rather than overly hiragana-heavy prose). `docs-check.py` (vocab) enforces `SLANG_BANNED`
  (ツール not 道具, インスタンス not 箱, S3 Bucket not バケツ, etc.). Also avoid second-wave
  informal/archaic phrasing:

| Avoid | Prefer |
|---|---|
| 断る / 断られる | 拒否する / 拒否される / エラーになる / 利用できない |
| 要る / 要らない | 必要（です） / 不要（です） |
| 訊く / たずねる | 問い合わせる / 確認する / 入力を求める |
| 引き受ける (for constraints / trade-offs) | 許容する / 前提とする / 考慮する (keep where domain-specific, e.g. IAM AssumeRole) |
| 持ち物 / 持ち主 | 所有者 / オーナー |
| 命令を取り下げる / ひとりでに / 面倒を見る | 命令を無効化する / 自動で / 管理する・監視する |
| 大もと / 天井 / 窓 / 代償 | ルート（親） / 上限 / ウィンドウ（期間） / 影響・トレードオフ |
| 帯 / 印 / 枠 / 欄 / 役 | バー（領域） / バッジ・アイコン / 上限・スロット / フィールド・項目 / 役割 |
| 見かた / 分けかた / 付けかた / しかた | 確認方法 / 構成方法 / 命名規則 / 方法・手順 |
| ふだん / たいてい / わざと / いっしょに | 通常 / 多くの場合 / 意図的に / 同時に |
| 非テーブル UI 要素を指す「行」（リポジトリの行、セッション行等） | 項目 / 対象リポジトリ / 対象セッション / 対象プロファイル / エントリ（テーブル行のみ「行」） |
| 過度な「の」連鎖（リリースのバンドル、データのディレクトリ等） | 複合名詞（リリースバンドル、データディレクトリ、公開パッケージ） |

- **ログイン and サインイン are verbs.** Write 「ログインしていないとき」「ほかのプロファイルでログインしていれば」, not
  「ログインが無いとき」「ログインを持つ」「ログインを使い回す」. Natural noun uses stay
  (「ログインが切れる」「ログインを承認する」), as do UI labels such as 「専用のサインイン」.
- **Kana.** Write すでに and ない in hiragana, not 既に / 無い.
- **Standard headings and table headers.** Avoid vague endings such as `〜もの`, `〜こと`, `〜とき`,
  `〜かた`, or literal `What you do` / `What happens` translations:
  - Role-split tables (only where used): `ユーザーの操作` / `エージェントの動作` (not `あなたがやること` / `エージェントがやること`)
  - Parameter / option tables: `設定値` or `入力内容` (not `入れるもの`), `選択肢` (not `選ぶもの`), `動作` or `処理内容` (not `起きること` / `することは`), `前提条件` (not `用意するもの`)
  - Section headings: unify `困ったとき` / `うまくいかないとき` to `トラブルシューティング`; use `注意事項` or `補足` instead of `知っておくこと`

### Japanese punctuation, formatting, and UI notation

- **Guide prose and full-sentence lists use です・ます調 with trailing `。`.** Every full sentence
  in the Japanese guide — including list items that end with a predicate — uses the polite form
  (`読みます。`, `ありません。`, `必要です。`) and ends with `。`. Noun-phrase fragments without a
  predicate omit `。`. Do not mix full sentences and fragments within the same list. Short forms
  stay where the text is not prose: badges, headings, checklist items (`- [ ]`), the short
  description after `：` in a link list, bold lead-in labels (`**秘密は表示しない。** …`), and
  quoted text (「…」, code). `docs-check.py` (polite) checks prose and polite list items; exceptions
  require a reason in `POLITE_EXEMPT`.
- **Consistent style per table.** Within a single table, use either short noun-phrase fragments
  (no `。`) or full polite sentences (`です・ます。`) consistently; never mix plain (`〜する`) and
  polite (`〜します`) forms across rows of the same table.
- **Half-width space and bold emphasis.** Put a space between Latin letters and Japanese, and
  between digits and Japanese (`Git ホスティング`, `{n} 人`, `30 日`). Do **not** put an
  unnecessary space after a bold span ending in kanji, kana, or alphanumerics before a particle or
  verb (`**保存**を`, not `**保存** を`; `**取得**します`, not `**取得** します`). When bold
  touches punctuation (`「」`, `（）`, `)` in links), keep punctuation outside bold (`[**リファレンス**](...)で`,
  `「**設定**」の`) so CommonMark renders cleanly without stray spaces (`docs-check.py` `check_emphasis`).
- **Commas over chained middle dots.** Use `、` for lists of three or more items
  (`質問、許可、プラン`); reserve `・` for short pairs or tightly bound compounds (`起動・停止`).
- **Keep list items concise.** Aim for ≤ 150–200 characters per bullet item. Split dense
  multi-condition explanations into subsections (`###`), tables, callouts (`> [!NOTE]`,
  `> [!WARNING]`), or `guide/ref/` without dropping any facts.
- **Ellipsis and spelling variants.** "…" goes only on in-progress displays (`保存中…`) and on
  buttons that open a dialog. Everywhere else use the majority form (`送信`,
  `セッションを削除`, `API トークン`).
- **Button form.** Buttons use the noun form only (`削除`, `停止`, `再開`). The する form
  (`削除する`) is allowed only on a confirmation dialog's execute button.
- **Boilerplate becomes sentences.** Rewrite noun-ended fixed phrases as sentences
  ("デフォルト OFF。" → "デフォルトではオフです。", "1〜10・デフォルト 3。" → "1〜10 の範囲で指定します。デフォルトは 3 です。",
  "0 = 無制限" → "0 を指定すると無制限になります。"). Do not join sentences with "＝" or "—";
  split them or use a connective.
- **Exception: badges, table cells and input placeholders** keep the short form
  ("要ログイン", "（任意）", "商用可"). A label's "0 = …" uses a half-width `=`.
  Placeholders are unified as "空欄: デプロイメントのデフォルト（1h）".

### English prose and formatting

- **Neutral OSS technical English.** Write crisp, objective, direct technical English. Avoid
  literary, British-essayist, or opinionated phrasing (e.g. "spend twenty minutes on it first",
  "no contest", "cannot earn back its floor", "Clear up", "Where the kernel has withdrawn the
  instruction").
- **Standard headings and table headers.** Use concise, predictable labels (`User action` /
  `Agent action`, `Value`, `Options`, `Behavior`, `Prerequisites`, `Troubleshooting`, `Notes`)
  instead of conversational clauses (`What you decide`, `What happens at it`, `What reaches the
  parent`, `Have it start a child`).
- **Consistent trailing periods.** Full-sentence list items and table cells end with `.`; short
  noun-phrase fragments omit `.`. Do not mix within a list or table.
- **Concise blocks synchronized with Japanese.** Break long prose paragraphs and monolithic list
  items into subsections, tables, or callouts, keeping the section and table structure aligned
  with the paired `.ja.md` page.

Apply these rules in the PR that edits the text for another reason. A notation-only change
ships separately for labels and for sentences.

## 12. Task pages and screenshots

The guide uses short task-focused pages for the public docs site (ADR 0131, amended 2026-12-05).
The page map in `k-k1/agent-fleet-site` (`docs/research/page-map.ja.md`) assigns sections of
`guide/` and of the shipped runbooks to pages. Every guide page follows the rules below.

### One page, one task

- **One feature per page**, even when the page is short. Do not merge small pages to save navigation.
- **The title is what the reader wants to do**, as a verb phrase for task pages ("Use AWS SSO" /
  「AWS SSO を使う」, "Log in to EC2 with SSM" / 「SSM で EC2 にログインする」), not "AWS" and not
  a list of features. No preamble in it either (not 「社内の別のホストに…」) and no trailing
  parenthesis (not 「…（SSM）」): put the tool's name in the verb phrase.
  `docs-check.py --only history` refuses both on the `TASK_PAGES`.
- **The lead** is one or two sentences stating what the reader can do or learn on the page.
- **Page structure (flexible per page type — ADR 0131 addendum 2026-12-05)**:
  - Use a two-column role-split table (`## Overview` / `## 全体像` with `User action` / `Agent action`
    or `ユーザーの操作` / `エージェントの動作`) **only** on pages where user-vs-agent responsibility
    is central to understanding the feature (such as AWS SSO, child sessions, or memo auto-run).
  - On all other pages (deployment selection, installation, operations, configuration, concepts,
    reference, troubleshooting), omit the forced two-column table and use standard OSS sections as
    applicable: **Overview** (lead), **Prerequisites**, **Setup / Configuration** (with screenshots),
    **Usage**, **Security / Best practices**, **Troubleshooting** (by symptom), **Related**.
- **Leave out** preamble ("your company's…"), how secrets are handled (that is one cross-cutting page,
  "How credentials are handled"), spec edge cases (they go to `guide/ref/`) and design reasons (they
  stay in `docs/decisions/`).
- **No history.** No ADR numbers, links or paths into `docs/`, issue numbers, or the date and version
  something was measured with. The reader wants the rule as it is now; when a fact rests on one
  observation, say so in words ("observed in testing") without the story.
  `docs-check.py --only history` enforces this on the pages listed in its `TASK_PAGES`.
- **Exit statuses are numbers with their name**: "exits with status 4", 「終了コード 4 で終わります」,
  not "exits with 4" or 「4 で終わります」.
- **Material for contributors is not published.** A procedure that only someone changing Agent Fleet
  runs, such as verifying a template on real infrastructure, belongs in `docs/`, even when it sits
  in a runbook today.
- UI labels are quoted from the catalogues (§4, §5).
- **Short blocks, not long prose.** A paragraph over about four lines or a bullet item over ~150–200
  Japanese characters becomes a subsection, a list, a table, a callout, or numbered steps. Show
  output with an example block (a `--list` with its rows) rather than describing its columns.
- **Natural in both languages.** Neither language should read as a stiff translation or an informal
  blog post; both follow the OSS style rules in §11 while keeping facts, sections, and tables in sync.

### Screenshots

- Take them with `console/scripts/shots/`: the real Console bundle against fictional fixtures, so they can be retaken
  every release and never show a tenant, an address or a real account ID. Scenes for the guide are marked
  `guide: true`.
- Light theme.
- **Crop to the component and the control that opens it**: a popover with its badge, a toast, a dialog. The whole bar
  or pane around it is noise.

### How a page is produced

1. Collect the facts from the locale catalogues, the components, the existing guide and the code.
2. Take the screenshots.
3. Write the Japanese page to the rules above.
4. A different model fact-checks the page against the sources; fix what it finds.
5. Put it on a docs-site preview; the user reads it there and comments once. Agree the flow with the user first
   only for a page whose structure is in question (a new kind of page, or a split that changes other pages).
6. Write English from the English catalogues, check the two languages against each other (same headings, table rows
   and list items), and land both in one change, with the old section's pointer and redirect (below). English stays
   canonical (§5).

### Moving a page

A page that moves, or a section that moves out of a page, gets a row in `guide/_redirects.tsv` in the same change:
`old<TAB>new`, both English and relative to `guide/`. The Japanese page follows its row. Then run
`python3 scripts/docs-check.py --only redirects`. It lists every link, policy note, topic note, Go string, Console
string and runbook that still uses the old path, with the new path to put there. Fix them in the same change. Frozen
records (`docs/decisions/`, `docs/log/`, published release notes) keep the old path.

## 13. Field explanations in Console forms

A form field's label and its control are all that is inline by default. Under the field:

- **Static explanation** (true whatever the value or state: what the field means, units,
  `0 = no limit`, a format) goes behind an ⓘ next to the label, using the shared
  `console/src/ui/FieldLabel.tsx`. The ⓘ is a real button (keyboard reachable, toggles on
  Enter / Space, Escape closes) and the text is wired with `aria-describedby`. Do not
  hand-roll a `ui-field-hint` under a label for this.
- **State notices stay inline**: anything that reports the current state or the reason
  something is blocked or invalid (a validation error, "no repositories", "turned off by the
  administrator", a warning) is shown next to the field, not behind ⓘ.
- **An option's meaning** (radio / segmented options) stays on the option.
- Placeholders are short examples, not sentences.
- Warnings are never hidden behind ⓘ, even in administrator-facing settings.
