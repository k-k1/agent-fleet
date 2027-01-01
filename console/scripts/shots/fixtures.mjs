// Demo fixtures for the README screenshot harness.
//
// Everything here is FICTIONAL — invented repos, sessions, commits and a scripted
// conversation. Nothing is read from a real fleet, so the published screenshots can
// never leak a tenant name, an address, a private repo or an agent's usage numbers.
//
// The shapes are the real wire contracts:
//   - Session         → console/src/types/session.ts
//   - Repo            → console/src/features/repos/store.ts
//   - Turn / Part     → workspace/agent/internal/transcript/transcript.go
//   - GraphCommit     → console/src/features/scm/gitgraph.ts
// Keep them in sync when those contracts move; a drifted fixture renders an empty
// pane rather than failing loudly.

import { createHash } from "node:crypto";
import fs from "node:fs";

const L = (locale, ja, en) => (locale === "ja" ? ja : en);

// Clock the fixtures hang off. Real "now", so relative labels ("22 minutes ago", "2 months ago")
// read correctly against the machine capturing the shots — a frozen clock would make
// every commit look months old.
export const NOW = new Date();
const ago = (min) => new Date(NOW.getTime() - min * 60_000).toISOString();

export const USER = { email: "demo@example.com", user: "demo" };

export function repos(locale) {
  return [
    { name: "webshop", path: "/home/dev/repos/webshop", branch: "main", dirty: true, ahead: 2, provider: "github", remote: "github.com", remotePath: "acme/webshop" },
    {
      name: "webshop@checkout-validation",
      path: "/home/dev/repos/webshop@checkout-validation",
      branch: "feat/checkout-validation",
      dirty: true,
      provider: "github",
      remote: "github.com",
      remotePath: "acme/webshop",
      worktree: true,
      parent: "webshop",
      createdAt: ago(180),
      integration: { targetBranch: "main", targetUnique: 2, worktreeUnique: 3, relation: "diverged" },
    },
    { name: "payments-api", path: "/home/dev/repos/payments-api", branch: "main", provider: "bitbucket", remote: "bitbucket.org", remotePath: "acme/payments-api" },
    { name: "platform-infra", path: "/home/dev/repos/platform-infra", branch: "main", dirty: false, behind: 1, provider: "github", remote: "github.com", remotePath: "acme/platform-infra" },
    { name: "design-assets", path: "/home/dev/repos/design-assets", vcs: "svn", revision: "1482", url: "https://svn.example.com/design/trunk" },
  ];
}

export function sessions(locale) {
  return [
    {
      // Bound to the image studio (ADR 0100): the wand in the row, and the studio pane's
      // left column embeds its mirror.
      name: "swnd7qa",
      kind: "claude",
      driver: "tui",
      title: L(locale, "港の夕暮れのイラスト", "Harbour at dusk"),
      repo: "picture-book",
      dir: "~/repos/picture-book",
      path: "/home/dev/repos/picture-book",
      state: "idle",
      alive: true,
      model: "claude-opus-5-6",
      worktree: true,
      createdAt: ago(20),
      studio: STUDIO_ID,
      initialPromptState: "delivered",
      // The model that answered. Without it the card shows the launch choice, labelled "(selected)".
      lastAnswerModel: "claude-opus-5-6",
    },
    {
      name: "sk4rq2f",
      kind: "claude",
      driver: "tui",
      title: L(locale, "チェックアウトの入力検証", "Checkout input validation"),
      repo: "webshop@checkout-validation",
      dir: "~/repos/webshop@checkout-validation",
      path: "/home/dev/repos/webshop@checkout-validation",
      state: "working",
      alive: true,
      model: "claude-opus-5-6",
      branch: "feat/checkout-validation",
      worktree: true,
      createdAt: ago(46),
      // What the overview card reads off the transcript's tail (ADR 0078 decisions 12 and 13):
      // one line of the newest utterance, folded and capped to 120 runes by the Agent, and one
      // token-spend figure per recent reply for the card's trend. claude only — the other kinds
      // below carry neither, which is what the card renders as "no such row".
      lastSay: L(
        locale,
        "空のカートと合計 0 円の 2 件を弾くところまで通りました。次は API 側の検証に移ります。",
        "Empty carts and zero totals are both rejected now. Moving on to the API-side checks.",
      ),
      tokenSpends: [4200, 1800, 9100, 3400, 2600, 11800, 5200, 3100, 7400, 2200],
      context: { read: 168000, create: 9400, fresh: 2100, model: "claude-opus-5-6" },
    },
    {
      name: "sc9lm3d",
      kind: "codex",
      driver: "managed",
      title: L(locale, "返金 API の契約整理", "Refund API contract"),
      repo: "payments-api",
      dir: "~/repos/payments-api",
      path: "/home/dev/repos/payments-api",
      state: "question",
      alive: true,
      model: "gpt-6-luna",
      branch: "main",
      createdAt: ago(21),
      lastAnswerModel: "gpt-6-luna",
    },
    {
      name: "scu7bx1",
      kind: "cursor",
      driver: "managed",
      title: L(locale, "カート UI の余白調整", "Cart UI spacing pass"),
      repo: "webshop",
      dir: "~/repos/webshop",
      path: "/home/dev/repos/webshop",
      state: "idle",
      alive: true,
      model: "grok-4.7-medium",
      branch: "main",
      createdAt: ago(12),
    },
    {
      name: "sq3hn7v",
      kind: "copilot",
      driver: "managed",
      title: L(locale, "Terraform の lint 追従", "Terraform lint follow-up"),
      repo: "platform-infra",
      dir: "~/repos/platform-infra",
      path: "/home/dev/repos/platform-infra",
      state: "working",
      alive: true,
      branch: "main",
      createdAt: ago(8),
    },
    {
      name: "sh2vt8p",
      kind: "shell",
      title: L(locale, "ビルド確認", "Build check"),
      repo: "webshop",
      dir: "~/repos/webshop",
      path: "/home/dev/repos/webshop",
      state: "",
      alive: true,
      createdAt: ago(33),
    },
    {
      name: "so5nw6k",
      kind: "opencode",
      driver: "managed",
      title: L(locale, "在庫同期バッチの調査", "Stock sync batch triage"),
      repo: "payments-api",
      dir: "~/repos/payments-api",
      path: "/home/dev/repos/payments-api",
      state: "",
      alive: false,
      resumable: true,
      branch: "main",
      createdAt: ago(320),
    },
  ];
}

// The Active view's guide shot (SHOT_ACTIVE_GUIDE): the default sessions plus a session in a
// space and sessions from two auto-run queues, so the view shows ordinary headings followed
// by the folded queue headings.
export function sessionsActiveGuide(locale) {
  return [
    ...sessions(locale),
    {
      name: "ss7nq3d",
      kind: "claude",
      driver: "tui",
      title: L(locale, "旅行プランのメモ", "Trip planning notes"),
      repo: "",
      dir: "~/spaces/trip-notes",
      path: "/home/dev/spaces/trip-notes",
      space: "trip-notes",
      state: "working",
      alive: true,
      model: "claude-opus-5-6",
      lastAnswerModel: "claude-opus-5-6",
      createdAt: ago(12),
    },
    {
      name: "sq4mt9c",
      kind: "claude",
      driver: "managed",
      title: L(locale, "依存パッケージの更新", "Dependency updates"),
      repo: "webshop",
      dir: "~/repos/webshop",
      path: "/home/dev/repos/webshop",
      state: "working",
      alive: true,
      model: "claude-sonnet-5-6",
      origin: "queue",
      queueCategoryId: "shot-active-deps",
      createdAt: ago(9),
    },
    {
      name: "sq7pd6f",
      kind: "codex",
      title: L(locale, "回帰テスト", "Regression tests"),
      repo: "webshop",
      state: "working",
      alive: true,
      origin: "queue",
      queueCategoryId: "shot-active-tests",
      createdAt: ago(7),
    },
  ];
}

export function queuesActiveGuide(locale) {
  return { tenantEnabled: true, queues: [
    { categoryId: "shot-active-deps", repo: "webshop", category: L(locale, "依存更新", "Deps"), categoryPosition: 0 },
    { categoryId: "shot-active-tests", repo: "webshop", category: L(locale, "テスト", "Tests"), categoryPosition: 1 },
  ] };
}

export function spacesActiveGuide(locale) {
  return [{ folder: "trip-notes", name: L(locale, "旅行プラン", "Trip planning"), dir: "~/spaces/trip-notes", createdAt: ago(300) }];
}

// The sessions guide's budget page (SHOT_SESSIONS_GUIDE): the stopped opencode session was
// stopped by a $5.00 budget it went past, so its menu offers "raise budget & resume".
export function sessionsBudgetStopped(locale) {
  return sessions(locale).map((s) =>
    s.name === "so5nw6k" ? { ...s, spendCapUsd: 5, spendCapHitAt: ago(40) } : s,
  );
}

export function sessionSpendGuide(name) {
  return { name, spendCapUsd: 5, spendCapHitAt: ago(40), hardFactor: 2, spendUsd: 5.18, priced: true, children: [], childrenUsd: 0 };
}

// ---- the scripted mirror conversation (claude session sk4rq2f) --------------------

const DIFF_OLD = `export function validateCart(cart: Cart): Result {
  if (cart.items.length === 0) return err("cart_empty");
  return ok();
}`;

const DIFF_NEW = `export function validateCart(cart: Cart): Result {
  if (cart.items.length === 0) return err("cart_empty");
  const total = cart.items.reduce((n, i) => n + i.price * i.qty, 0);
  if (total <= 0) return err("cart_total_zero");
  return ok();
}`;

export function turns(locale) {
  const ja = locale === "ja";
  const t = [
    {
      role: "user",
      idx: 12,
      ts: ago(46),
      text: ja
        ? "チェックアウトで合計金額が 0 円のときに決済に進めてしまう。原因を調べて直して。"
        : "Checkout lets an order with a zero total through to payment. Find the cause and fix it.",
      parts: [
        {
          kind: "text",
          text: ja
            ? "チェックアウトで合計金額が 0 円のときに決済に進めてしまう。原因を調べて直して。"
            : "Checkout lets an order with a zero total through to payment. Find the cause and fix it.",
        },
      ],
    },
    {
      role: "assistant",
      idx: 13,
      ts: ago(45),
      model: "claude-opus-5-6",
      inTok: 18420,
      outTok: 640,
      cacheRead: 96210,
      text: "",
      parts: [
        {
          kind: "text",
          text: ja
            ? "カート検証の入口から見ます。"
            : "Starting from the cart-validation entry point.",
        },
        { kind: "tool", tool: "Grep", info: "validateCart  ·  src/", output: "src/checkout/validate.ts:4\nsrc/checkout/index.ts:22\nsrc/api/orders.ts:58" },
        { kind: "tool", tool: "Read", info: "src/checkout/validate.ts", output: ja ? "42 行を読み込みました" : "read 42 lines" },
        {
          kind: "text",
          text: ja
            ? "`validateCart` は**空カート**だけを弾いていて、合計金額を見ていません。100% 割引クーポンが乗ると 0 円のまま通過します。\n\n合計のチェックを足します。"
            : "`validateCart` only rejects an **empty** cart — it never looks at the total. A zero-quantity line or a 100%-off coupon slips through with a total of 0.\n\nAdding a total check.",
        },
        {
          kind: "tool",
          tool: "Edit",
          info: "src/checkout/validate.ts",
          file: "webshop@checkout-validation/src/checkout/validate.ts",
          edits: [{ old: DIFF_OLD, new: DIFF_NEW }],
        },
        { kind: "tool", tool: "Bash", info: "npm test -- checkout", output: "PASS  src/checkout/validate.test.ts\n  ✓ rejects an empty cart (3 ms)\n  ✓ rejects a zero total (1 ms)\n\nTests: 2 passed, 2 total" },
        {
          kind: "text",
          text: ja
            ? "`validate.ts` に合計金額のガードを追加し、回帰テストを 1 本足しました。テストは緑です。"
            : "Added a total-amount guard in `validate.ts` plus one regression test. Tests are green.",
        },
      ],
    },
    {
      role: "user",
      idx: 21,
      ts: ago(6),
      text: ja ? "エラーはユーザーにどう見せる？" : "How should the error surface to the user?",
      parts: [{ kind: "text", text: ja ? "エラーはユーザーにどう見せる？" : "How should the error surface to the user?" }],
    },
  ];
  return t;
}

// The question the agent is asking RIGHT NOW. Served as `pendingQuestions` (+ the prose
// that preceded it as `pendingText`), which is what makes the mirror render the live,
// answerable card — a question inside a past turn is always shown resolved.
export function pendingQuestions(locale) {
  const ja = locale === "ja";
  return [
    {
      header: ja ? "表示方法" : "Surface",
      question: ja ? "合計 0 円のエラーはどこに出しますか？" : "Where should the zero-total error appear?",
      options: [
        {
          label: ja ? "カート画面にインライン表示" : "Inline on the cart page",
          description: ja
            ? "決済へ進む前に気づける。既存のバリデーション表示に相乗りできる。"
            : "The shopper sees it before payment; reuses the existing validation banner.",
        },
        {
          label: ja ? "決済ボタンを無効化" : "Disable the pay button",
          description: ja
            ? "誤操作は防げるが理由が伝わらない。理由の tooltip が別途必要。"
            : "Prevents the mistake but explains nothing — needs a separate tooltip.",
        },
        {
          label: ja ? "サーバ側 400 のみ" : "Server-side 400 only",
          description: ja
            ? "API 経由の注文も守れるが、UI の体験は変わらない。"
            : "Also covers API orders, but the UI experience is unchanged.",
        },
      ],
    },
  ];
}

export function pendingText(locale) {
  return locale === "ja"
    ? "見せ方で影響範囲が変わるので、方針を決めさせてください。"
    : "The blast radius depends on where it surfaces — let's pick the approach first.";
}

export function tasks(locale) {
  const ja = locale === "ja";
  return [
    { id: "t1", subject: ja ? "合計金額のガードを追加" : "Add the total-amount guard", status: "completed" },
    { id: "t2", subject: ja ? "回帰テストを書く" : "Write a regression test", status: "completed" },
    {
      id: "t3",
      subject: ja ? "エラー表示を UI に配線" : "Wire the error into the UI",
      activeForm: ja ? "エラー表示を UI に配線中" : "Wiring the error into the UI",
      status: "in_progress",
    },
  ];
}

// ---- commit graph (webshop) ------------------------------------------------------

// A short sha padded to a plausible 40-hex object id (zero-padding would show up in
// the commit-detail header, which prints the first 10 characters).
export const fullSha = (short) => (short + "9f3ac1d7e05b6482ca71d0e9b3f45a8c76d21e0f").slice(0, 40);

/** The commit the SCM scene opens next to the graph. */
export const DETAIL_SHA = fullSha("5c1b9f4");

export function graph(locale) {
  const ja = locale === "ja";
  const c = (sha, parents, author, min, subject, refs = []) => ({
    sha: fullSha(sha),
    short: sha.slice(0, 7),
    parents: parents.map(fullSha),
    author,
    date: ago(min),
    subject,
    refs,
    inBranch: true,
  });
  return {
    current: "main",
    // Two merged side branches so the lane layout actually shows a graph, not a line.
    commits: [
      c("a91f4c2", ["7d3e08b", "5c1b9f4"], "Rin Takada", 22, "Merge branch 'feat/cart-badge'", [
        { name: "main", type: "head" },
        { name: "origin/main", type: "remote" },
      ]),
      c("5c1b9f4", ["4b2ce71"], "Rin Takada", 35, ja ? "カートバッジの件数を購読で更新" : "Update the cart badge from a subscription"),
      c("4b2ce71", ["2f60ad1"], "Rin Takada", 74, ja ? "カート件数のフックを切り出し" : "Extract the cart-count hook"),
      c("7d3e08b", ["2f60ad1"], "Kai Morgan", 96, ja ? "決済フォームのラベルを i18n 化" : "Localize the payment form labels"),
      c("2f60ad1", ["9b47e5c"], "Kai Morgan", 240, ja ? "在庫 API のリトライを指数バックオフに" : "Back off exponentially on stock API retries", [{ name: "v2.4.0", type: "tag" }]),
      c("9b47e5c", ["c30d81a", "61ad0f8"], "Rin Takada", 1450, "Merge branch 'fix/shipping-tax'"),
      c("61ad0f8", ["c30d81a"], "Sora Nishida", 1620, ja ? "配送料の計算を税抜きベースに統一" : "Compute shipping on the pre-tax subtotal"),
      c("c30d81a", ["e58a2b7"], "Sora Nishida", 2880, ja ? "注文確定のメール送信を非同期化" : "Send the order confirmation mail asynchronously"),
      c("e58a2b7", ["7c1de40"], "Kai Morgan", 4310, ja ? "商品検索のインデックスを追加" : "Add the product search index"),
      c("7c1de40", ["44b91f0"], "Kai Morgan", 5900, ja ? "カート永続化を localStorage から API へ" : "Move cart persistence from localStorage to the API"),
      c("44b91f0", [], "Sora Nishida", 7200, ja ? "初期コミット" : "Initial commit"),
    ],
  };
}

// A canned PTY screen so a terminal pane renders like a real one (the harness has no
// tmux). Plain ANSI; xterm paints it exactly as a live attach would.
export function ptyScreen(locale) {
  const ja = locale === "ja";
  const g = "\x1b[32m", d = "\x1b[90m", b = "\x1b[1m", y = "\x1b[33m", r = "\x1b[0m", c = "\x1b[36m";
  return [
    `${d}dev@webshop${r}:${c}~/repos/webshop${r}$ npm run build`,
    "",
    `${d}> webshop@2.4.0 build${r}`,
    `${d}> vite build${r}`,
    "",
    `vite v6.0.7 ${g}building for production...${r}`,
    `${g}✓${r} 412 modules transformed.`,
    `dist/index.html                   ${y}0.62 kB${r} │ gzip:  0.36 kB`,
    `dist/assets/index-C8xq21Za.css   ${y}18.44 kB${r} │ gzip:  4.10 kB`,
    `dist/assets/index-DkP9v3Rt.js   ${y}214.87 kB${r} │ gzip: 68.92 kB`,
    `${g}✓ built in 3.41s${r}`,
    "",
    `${d}dev@webshop${r}:${c}~/repos/webshop${r}$ git status --short`,
    ` ${y}M${r} src/checkout/validate.ts`,
    ` ${y}M${r} src/checkout/validate.test.ts`,
    ` ${y}M${r} src/cart/CartSummary.tsx`,
    `${y}??${r} docs/checkout-validation.md`,
    "",
    `${d}dev@webshop${r}:${c}~/repos/webshop${r}$ npm test -- checkout`,
    "",
    `${g}PASS${r} src/checkout/validate.test.ts`,
    `  ${g}✓${r} ${ja ? "空カートを弾く" : "rejects an empty cart"} ${d}(3 ms)${r}`,
    `  ${g}✓${r} ${ja ? "合計 0 円を弾く" : "rejects a zero total"} ${d}(1 ms)${r}`,
    "",
    `Test Suites: ${g}1 passed${r}, 1 total`,
    `Tests:       ${g}2 passed${r}, 2 total`,
    `Time:        1.284 s`,
    "",
    `${d}dev@webshop${r}:${c}~/repos/webshop${r}$ ${b}${r}\x1b[?25h`,
  ].join("\r\n");
}

// ---- the remaining endpoints the shell polls ---------------------------------------

// The plan the agent is waiting to have approved (SHOT_PLAN, the guide's plan page). Served as
// `pendingPlan` with status "plan", which is what draws the live approval card.
export function pendingPlan(locale) {
  return locale === "ja"
    ? "# 合計 0 円の注文をカートで止める\n\nカート画面で合計が 0 円になったら、決済へ進む前にエラーを出す。\n\n1. `validateCart` に合計 0 円の検査を足す\n2. 既存のバリデーション表示にメッセージを出す\n3. 単体テストを足す\n"
    : "# Stop zero-total orders at the cart\n\nWhen the cart total is zero, show an error before checkout starts.\n\n1. Add a zero-total check to `validateCart`\n2. Show the message in the existing validation banner\n3. Add unit tests\n";
}

export function messages(locale, session) {
  if (session === "swnd7qa") {
    return { name: session, messages: studioTurns(locale), cursor: 4, status: "idle", alive: true, reset: true, firstLine: 0, hasMore: false, jsonlLines: 4, jsonlMtime: ago(1) };
  }
  if (session !== "sk4rq2f") return { name: session, messages: [], cursor: 0, status: "", alive: true, reset: true };
  return {
    name: session,
    messages: turns(locale),
    cursor: 23,
    status: "question",
    alive: true,
    reset: true,
    firstLine: 0,
    hasMore: false,
    mode: "Default",
    tasks: tasks(locale),
    files: sessionFiles(),
    pendingQuestions: pendingQuestions(locale),
    pendingText: pendingText(locale),
    jsonlLines: 23,
    jsonlMtime: ago(5),
  };
}

export function scmStatus(locale, repo) {
  const r = repos(locale).find((x) => x.name === repo);
  return { branch: r?.branch || "main", ahead: r?.ahead || 0, behind: r?.behind || 0 };
}

// Changed-files strip (docs/log/68): the files the session's agent edited, as the Agent aggregates
// them. Deliberately overlaps `changes()` above only in part — the point of the strip is
// that the transcript's list and the working tree's list are DIFFERENT sets:
//   validate.ts / messages.ts  … edited and still dirty (staged / unstaged)
//   checkout-validation.md     … edited and still untracked
//   PriceLine.tsx              … edited, then committed → no working-tree diff left
//   legacy/round.ts            … deleted by the agent
export function sessionFiles() {
  const at = (m) => ago(m);
  return [
    { path: "repos/webshop@checkout-validation/src/checkout/messages.ts", repo: "webshop@checkout-validation",
      rel: "src/checkout/messages.ts", verb: "edit", added: 18, removed: 4, count: 3, lastIdx: 21, lastTs: at(2) },
    { path: "repos/webshop@checkout-validation/src/checkout/validate.ts", repo: "webshop@checkout-validation",
      rel: "src/checkout/validate.ts", verb: "edit", added: 42, removed: 9, count: 5, lastIdx: 17, lastTs: at(6) },
    { path: "repos/webshop@checkout-validation/docs/checkout-validation.md", repo: "webshop@checkout-validation",
      rel: "docs/checkout-validation.md", verb: "add", added: 61, removed: 0, count: 1, lastIdx: 14, lastTs: at(11) },
    { path: "repos/webshop@checkout-validation/src/cart/PriceLine.tsx", repo: "webshop@checkout-validation",
      rel: "src/cart/PriceLine.tsx", verb: "edit", added: 7, removed: 7, count: 2, lastIdx: 9, lastTs: at(24) },
    { path: "repos/webshop@checkout-validation/src/legacy/round.ts", repo: "webshop@checkout-validation",
      rel: "src/legacy/round.ts", verb: "delete", count: 1, lastIdx: 8, lastTs: at(26), sidechain: true },
  ];
}

// The "committed" part of the changed-files strip (docs/log/68 P2): PriceLine.tsx was edited and
// then committed. Nothing is left in the working tree, but that is not the same as having been
// reverted, and telling the two apart is the point of this list.
export function committedFiles() {
  return { committed: ["src/cart/PriceLine.tsx", "src/cart/useCartCount.ts"] };
}

export function changes(locale, repo) {
  // index/worktree carry the two-column git status codes the view renders.
  return {
    changes: [
      { path: "src/checkout/validate.ts", index: "M", worktree: "" },
      { path: "src/checkout/validate.test.ts", index: "M", worktree: "" },
      { path: "src/checkout/messages.ts", index: "", worktree: "M" },
      { path: "src/cart/CartSummary.tsx", index: "", worktree: "M" },
      { path: "docs/checkout-validation.md", index: "", worktree: "?", untracked: true },
    ],
  };
}

// The left rail's Changes view (FilesChanges) asks ONE cross-repo endpoint instead of
// per-repo status, so its entries carry the working copy and a home-relative path.
export function fsChanges(locale) {
  const of = (repo) =>
    changes(locale, repo).changes.map((c) => ({ ...c, repo, path: `repos/${repo}/${c.path}` }));
  return {
    changes: [
      ...of("webshop@checkout-validation"),
      { path: "repos/payments-api/src/refund/handler.go", repo: "payments-api", index: "", worktree: "M" },
      { path: "repos/payments-api/src/refund/legacy.go", repo: "payments-api", index: "D", worktree: "" },
    ],
  };
}

// One commit's detail, as the commit pane renders it (GitDiff.CommitData): the header
// fields plus a real unified diff, which the view splits into per-file foldable blocks.
const SHOW_DIFF = `diff --git a/src/cart/CartBadge.tsx b/src/cart/CartBadge.tsx
index 2f1a9c4..8b7e0d3 100644
--- a/src/cart/CartBadge.tsx
+++ b/src/cart/CartBadge.tsx
@@ -1,20 +1,22 @@
-import { useEffect, useState } from "react";
-import { fetchCart } from "../api/cart";
+import { useCartCount } from "./useCartCount";

 export function CartBadge() {
-  const [count, setCount] = useState(0);
-
-  // Polled every 5s: drifts from the real cart between
-  // ticks, and keeps firing on an unwatched tab.
-  useEffect(() => {
-    const t = setInterval(() => {
-      void fetchCart().then((c) => setCount(c.items.length));
-    }, 5000);
-    return () => clearInterval(t);
-  }, []);
+  // Driven by the cart store's subscription, so the badge
+  // updates on the same tick the cart itself does.
+  const count = useCartCount();

   if (count === 0) return null;
   return (
-    <span className="cart-badge">{count}</span>
+    <span className="cart-badge" aria-label={\`\${count} items in cart\`}>
+      {count > 99 ? "99+" : count}
+    </span>
   );
 }
diff --git a/src/cart/CartBadge.test.tsx b/src/cart/CartBadge.test.tsx
index 71c0ab2..d95f118 100644
--- a/src/cart/CartBadge.test.tsx
+++ b/src/cart/CartBadge.test.tsx
@@ -12,4 +12,10 @@ it("hides itself on an empty cart", () => {
   render(<CartBadge />);
   expect(screen.queryByLabelText(/items in cart/)).toBeNull();
 });
+
+it("caps the label at 99+", () => {
+  cart.set(Array.from({ length: 120 }, item));
+  render(<CartBadge />);
+  expect(screen.getByLabelText("120 items in cart").textContent).toBe("99+");
+});
`;

export function show(locale, sha) {
  return {
    sha,
    short: (sha || "").slice(0, 7),
    subject: locale === "ja" ? "カートバッジの件数を購読で更新" : "Update the cart badge from a subscription",
    body:
      locale === "ja"
        ? "5 秒ポーリングをストアの購読に置き換え。バックグラウンドタブでの無駄な取得もなくなる。"
        : "Replace the 5s poll with a store subscription; also stops the pointless fetches on a background tab.",
    author: "Rin Takada",
    email: "rin@example.com",
    date: ago(35),
    diff: SHOW_DIFF,
  };
}

export function diff(locale, p) {
  return { path: p, diff: "" };
}

export function fsList(locale, p) {
  return { path: p, entries: [] };
}

// The Files section's tree (GET fs/tree — ProjectFiles). Only "repos" is
// populated: its depth-0 entries ARE the working copies, which is the level the
// rail marks with each copy's icon and a worktree's branch. Deeper folders answer
// empty, enough for a shot of the section itself.
// A repo's folder layout, served for any path under repos/<repo>. The launch dialog's
// working-directory picker browses this, so an empty answer here would make the field look
// broken in a shot / a harness run rather than merely unpopulated.
const REPO_TREE = {
  "": ["console", "docs", "server"],
  console: ["public", "src"],
  "console/src": ["features", "lib", "ui"],
  server: ["cmd", "internal"],
};

// Files next to those folders, so a Files section opened on docs/ lists what the "files" scene has
// open. The launch dialog's picker keeps only the folders, so it is unaffected.
const REPO_FILES = {
  docs: ["architecture.drawio", "checkout-flow.md", "runbook.md"],
};

export function fsTree(locale, p) {
  if (p === "repos") return { path: p, entries: repos(locale).map((r) => ({ name: r.name, type: "dir" })) };
  const m = /^repos\/[^/]+\/?(.*)$/.exec(p);
  const names = m ? REPO_TREE[m[1]] || [] : [];
  const files = m ? REPO_FILES[m[1]] || [] : [];
  return {
    path: p,
    entries: [...names.map((name) => ({ name, type: "dir" })), ...files.map((name) => ({ name, type: "file", size: 2048 }))],
  };
}

// The raw bytes of a fictional file, or null for a path the stub does not know. Served by
// fs/download: the draw.io viewer reads the diagram from there, not from fs/file.
export function fileBytes(locale, p) {
  const f = FILES[p];
  return f ? f(locale) : null;
}

// Known paths answer the fictional files of the "files" scene (FILES, further down); any other
// path keeps answering an empty file, as before.
export function fsFile(locale, p) {
  const f = FILES[p];
  if (!f) return { path: p, content: "" };
  const content = f(locale);
  // The file pages of the user guide (SHOT_FILES_GUIDE) show the editing controls, which the
  // Console offers only when the revision is the content's real digest. Other runs keep the
  // placeholder, so their viewer shots stay read-only as they always were.
  const revision = process.env.SHOT_FILES_GUIDE ? `sha256:${createHash("sha256").update(content, "utf8").digest("hex")}` : "demo-1";
  return { path: p, content, size: Buffer.byteLength(content), editable: true, revision };
}

// Image generation (ADR 0081). The pane's whole surface comes from two routes, so the
// stub answers both: the widened status (families, knobs, the Agent's sampler/scheduler
// allow-lists, LoRAs with their trigger words) and a queue mid-run — one group of 40 with a
// picture in flight, plus a finished trial, which is the state the screen is designed for.
export function imagegenStatus(locale) {
  const ja = locale === "ja";
  return {
    enabled: true,
    ready: true,
    provider: "comfy",
    ops: ["generate", "edit", "inpaint"],
    providers: [
      {
        id: "comfy",
        service: "ComfyUI",
        seed: true,
        negative: true,
        strength: true,
        // Engine-level, per provider — not on the status root (workspace/agent's
        // providerStatus).
        samplers: ["euler", "euler_ancestral", "dpmpp_2m", "dpmpp_2m_sde", "res_multistep"],
        schedulers: ["normal", "karras", "sgm_uniform", "simple"],
        typical_ms: 31_000,
        wake_ms: 300_000,
        lora_weight_max: 2,
        negative_always: "watermark, signature",
        models: [
          {
            id: "demo-illustration-xl",
            // ADR 0090: what a member is shown instead of the id. The id stays the value the
            // generation names — the fixture carries both so the shot proves which is drawn.
            label: "Demo Illustration XL v2",
            description: ja ? "イラスト向けの SDXL 系" : "An SDXL-family illustration checkpoint",
            family: "sdxl",
            warm: true,
            sizes: ["1024x1024", "1152x896", "896x1152", "1216x832", "832x1216"],
            params: { steps: 28, cfg: 6, sampler: "dpmpp_2m", scheduler: "karras" },
            negative: "worst quality, low quality",
            knobs: ["steps", "cfg", "sampler", "scheduler", "negative"],
            // ADR 0100 decision 7: the family's facts, from the Agent's family table.
            dialect: "tags",
            quality_prefixes: ["masterpiece, best quality", "score_9, score_8_up, score_7_up"],
            steps_range: [20, 40],
            cfg_range: [5, 9],
            trial_steps: 10,
            license_name: "Example Model License",
            license_url: "https://example.com/license",
            source_url: "https://example.com/model",
          },
          {
            id: "demo-sentences",
            label: "Demo Sentence Model",
            description: ja ? "文章で指示する系統" : "Prompted in sentences",
            family: "flux1",
            sizes: ["1024x1024", "1216x832"],
            // #1035: flux1 reads guidance instead of cfg.
            params: { steps: 20, sampler: "euler", scheduler: "simple", guidance: 3.5 },
            knobs: ["steps", "guidance", "sampler", "scheduler"],
            guidance_range: [2, 5],
            dialect: "sentences",
            quality_prefixes: [],
            steps_range: [16, 32],
            trial_steps: 8,
          },
        ],
        loras: [
          {
            name: "add-detail",
            baseModel: "sdxl",
            trained_words: ["add_detail"],
            weight: 0.8,
            description: ja ? "描き込みを増やす" : "More detail",
          },
          { name: "neon-city", baseModel: "sdxl", trained_words: ["neon_glow", "night city"] },
        ],
      },
    ],
  };
}

export function imagegenJobs(locale) {
  const iso = (secAgo) => new Date(NOW.getTime() - secAgo * 1000).toISOString();
  const file = (n, seed) => ({ path: `generated/console/image-17579${n}-1.png`, name: `image-17579${n}-1.png`, seed });
  const done = (n, seed) => ({
    id: `j${n}`,
    group: "g1",
    studio: STUDIO_ID,
    state: "done",
    label: locale === "ja" ? "cfg 振り" : "cfg sweep",
    model: "demo-illustration-xl",
    family: "sdxl",
    seed,
    size: "1216x832",
    typical_ms: 31_000,
    elapsed_ms: 29_400,
    started_at: iso(60 * n),
    finished_at: iso(60 * n - 30),
    files: [file(n, seed)],
  });
  return {
    paused: false,
    queued: 27,
    queue_max: 200,
    trial_pending: 0,
    trial_max: 3,
    wake_ms: 300_000,
    groups: [
      {
        id: "g1",
        label: locale === "ja" ? "cfg 振り" : "cfg sweep",
        state: "running",
        done: 12,
        failed: 0,
        total: 40,
        running: "j13",
        eta_ms: 9 * 60_000,
      },
    ],
    jobs: [
      {
        id: "t1",
        studio: STUDIO_ID,
        state: "done",
        trial: true,
        model: "demo-illustration-xl",
        family: "sdxl",
        seed: 815_723_004,
        size: "1216x832",
        elapsed_ms: 11_800,
        started_at: iso(400),
        finished_at: iso(388),
        warnings: [],
        files: [{ path: "generated/console/trial/image-1757900000-1.png", name: "image-1757900000-1.png", seed: 815_723_004 }],
      },
      {
        id: "j13",
        group: "g1",
        studio: STUDIO_ID,
        state: "running",
        label: locale === "ja" ? "cfg 振り" : "cfg sweep",
        model: "demo-illustration-xl",
        family: "sdxl",
        seed: 815_723_016,
        size: "1216x832",
        typical_ms: 31_000,
        // No elapsed_ms while it runs: the Console subtracts started_at (lane A's ETag rule).
        started_at: iso(18),
      },
      { id: "j14", group: "g1", studio: STUDIO_ID, state: "queued", position: 1, label: locale === "ja" ? "cfg 振り" : "cfg sweep" },
      { id: "j15", group: "g1", studio: STUDIO_ID, state: "queued", position: 2, label: locale === "ja" ? "cfg 振り" : "cfg sweep" },
      // Pressed in the other studio, and one a session made with generate_image: the studio pane
      // folds both under "other studios and sessions" (ADR 0100 decision 10, revision 10).
      { id: "k1", group: "g2", studio: OTHER_STUDIO_ID, state: "queued", position: 3, label: locale === "ja" ? "表紙" : "Cover", model: "demo-illustration-xl" },
      { id: "s1", state: "done", model: "demo-illustration-xl", started_at: iso(900), finished_at: iso(880), files: [file(99, 1)] },
      done(12, 815_723_015),
      done(11, 815_723_014),
      done(10, 815_723_013),
    ],
  };
}

export function imagegenProps(locale, p) {
  return {
    source: "sidecar",
    model: "demo-illustration-xl",
    family: "sdxl",
    seed: 815_723_015,
    size: "1216x832",
    // Nested, the same shape the request carries them in.
    params: { steps: 28, cfg: 6, sampler: "dpmpp_2m", scheduler: "karras" },
    loras: [{ name: "add-detail", weight: 0.8 }],
    prompt: "harbour at dusk, fishing boats, masterpiece, best quality",
    negative: "worst quality, low quality, watermark, signature",
    provider: "comfy",
    job: "j12",
    elapsed_ms: 29_400,
  };
}

export function conversations(locale) {
  const ja = locale === "ja";
  const ms = (min) => NOW.getTime() - min * 60_000;
  return [
    {
      id: "c-ops-1",
      slug: "a3k9m2t",
      agent: "claude",
      assistant_id: "operator",
      title: ja ? "フリート運用の相談" : "Fleet operations",
      model: "claude-sonnet-5-6",
      created_at: ms(600),
      updated_at: ms(14),
      message_count: 12,
    },
    {
      id: "c-rel-1",
      slug: "a7f2q5x",
      agent: "codex",
      assistant_id: "general",
      title: ja ? "リリースノートの下書き" : "Release notes draft",
      model: "gpt-6-luna",
      created_at: ms(2600),
      updated_at: ms(210),
      message_count: 6,
    },
  ];
}

// One conversation with its message bodies (GET /api/chat/conversations/{id}) — what a
// chat pane renders. Unknown ids fall back to the first thread so a stray pane in a
// seeded layout still shows a chat instead of "not found".
export function conversation(locale, id) {
  const ja = locale === "ja";
  const meta = conversations(locale).find((c) => c.id === id) || conversations(locale)[0];
  const ms = (min) => NOW.getTime() - min * 60_000;
  return {
    ...meta,
    tools: "af_write",
    // Work plan (docs/log/33 stage 5): the header looks different for a conversation with a plan
    // and one without, so the default thread carries one — the chip is filled in and the panel
    // body is visible.
    plan_updated_at: ms(14),
    plan: ja
      ? "## 制約\n- gradle 同時実行は最大2本（5GiB/8core の共有コンテナ）\n- 各レーンは push まで。統合ブランチへのマージは統括セッションが行う\n\n## 前提\n- 統合ブランチ = `feature/APP-1175`（develop 起点）\n- シード済みテスト29件のうち2件は未実装のため意図的に fail\n\n## これからやること\n- Wave 1: Lane A を起こす\n- Wave 2: Lane 1 / Lane 2 を並列（Lane A マージ後）"
      : "## Constraints\n- At most 2 concurrent gradle runs (shared 5GiB/8-core container)\n- Lanes stop at push; the integration merge is done by this session\n\n## Given\n- Integration branch = `feature/APP-1175` (cut from develop)\n- 2 of the 29 seeded tests fail on purpose (feature not implemented yet)\n\n## Next up\n- Wave 1: start Lane A\n- Wave 2: Lane 1 / Lane 2 in parallel (after Lane A merges)",
    messages: [
      {
        role: "user",
        content: ja ? "今動いているセッションを教えて。" : "Which sessions are running right now?",
        ts: ms(20),
      },
      {
        role: "assistant",
        agent: meta.agent,
        model: meta.model,
        content: ja
          ? "3 件が稼働中です。うち 1 件（`webshop` のテスト修正）は入力待ちで止まっています。"
          : "Three are running. One of them (test fixes on `webshop`) is waiting for your input.",
        ts: ms(19),
      },
    ],
  };
}

export function assistants(locale) {
  const ja = locale === "ja";
  return [
    {
      id: "operator",
      name: ja ? "フリートオペレーター" : "Fleet operator",
      icon: "rocket",
      builtin: true,
      agent: "claude",
      model: "claude-sonnet-5-6",
      description: ja ? "セッションの起動・操作・引き継ぎを代行します。" : "Starts, steers and hands over sessions for you.",
      tools: {},
    },
    {
      id: "general",
      name: ja ? "アシスタント" : "Assistant",
      icon: "comment-discussion",
      builtin: true,
      agent: "claude",
      model: "claude-sonnet-5-6",
      tools: {},
    },
  ];
}

// Work items (docs/log/80). All invented — no real issue or account appears here.
// `state` is the normalised vocabulary (open / in_progress / done); `key` is "owner/name#n"
// (GitHub) or "PROJ-123" (Jira).
//
// The shape follows real data (docs/log/80 §80.18). With a three-item stub, tests and rendering
// were green while the real thing was unusable: neither the weight of 41 rows nor every row
// carrying the same assignee shows up in three items. Hence the Jira side is deliberately one
// assignee, several projects, more than 40 items.
// Head-commit check summaries for the pull-request rows (console/src/features/workitems/read.ts
// WorkItemChecks). An empty state means "the provider reported none", which must not read as green.
const CI_GREEN = { state: "success", total: 7, failed: 0, pending: 0 };
const CI_RED = { state: "failure", total: 8, failed: 1, pending: 0 };
const CI_RUNNING = { state: "pending", total: 5, failed: 0, pending: 2 };

export function workItems(locale) {
  const ja = locale === "ja";
  const it = (id, key, title, over = {}) => ({
    id,
    queryId: "wq1",
    provider: "github",
    kind: "issue",
    key,
    title,
    state: "open",
    url: "https://github.com/" + key.split("#")[0] + "/issues/" + key.split("#")[1],
    assignee: "demo",
    labels: [],
    repo: key.split("#")[0],
    updatedAt: ago(90),
    ...over,
  });
  // One Jira row. It has no repo and usually no labels either, so the meta line reduces to the
  // assignee alone — the shape that made all 41 rows on the real thing print the same one word.
  const jira = (n, key, title, over = {}) => ({
    id: "wj" + n,
    queryId: "wq2",
    provider: "jira",
    kind: "issue",
    key,
    title,
    state: "open",
    url: "https://demo.atlassian.net/browse/" + key,
    assignee: "Rin Aoyagi",
    labels: [],
    repo: "",
    updatedAt: ago(120 * n + 40),
    ...over,
  });
  const JIRA_TITLES = ja
    ? [
        "[LABO] OpenAI Chat の応答が途中で切れる", "月次バッチの再実行で二重計上になる",
        "SSO 連携後にプロフィール画像が消える", "検索結果のページングが 2 ページ目で崩れる",
        "iOS の共有シートから添付できない", "請求書 PDF の桁区切りがロケール依存",
        "通知メールの差出人名が英語のまま", "在庫同期の遅延を監視に載せる",
        "管理画面のCSV書き出しがタイムアウトする", "退会後もリマインダが届く",
        "audit ログに操作者が入っていない", "権限テンプレートの複製ができない",
        "画面幅 1280 でサイドバーが重なる", "ダークモードでグラフの凡例が読めない",
        "住所の全角数字を正規化する", "決済リトライの上限を設定可能にする",
        "Webhook の再送がべき等でない", "セッション期限の警告を出す",
        "帳票のフォント埋め込みを見直す", "タイムゾーンをユーザー設定にする",
      ]
    : [
        "[LABO] OpenAI chat replies get truncated", "Monthly batch double-counts on re-run",
        "Avatar disappears after SSO linking", "Search paging breaks on page two",
        "Cannot attach from the iOS share sheet", "Invoice PDF digit grouping is locale-bound",
        "Notification sender name stays English", "Put stock-sync lag on the dashboard",
        "Admin CSV export times out", "Reminders still sent after account closure",
        "Audit log is missing the actor", "Permission templates cannot be duplicated",
        "Sidebar overlaps at 1280px", "Chart legend unreadable in dark mode",
        "Normalise full-width digits in addresses", "Make the payment retry cap configurable",
        "Webhook redelivery is not idempotent", "Warn before the session expires",
        "Revisit font embedding in reports", "Make the timezone a user setting",
      ];
  const PROJECTS = ["G3M", "RCS", "AAC", "NIS", "LINE"];
  // One Bitbucket row. For a PR awaiting review the assignee field holds the author, so it
  // differs per row; a query listing one's own PRs would make every row identical and
  // uniformMeta would drop it. Bitbucket PRs have no labels, so labels are always empty
  // (docs/log/80 §80.19.4).
  const bb = (n, key, title, author, over = {}) => ({
    id: "wb" + n,
    queryId: "wq3",
    provider: "bitbucket",
    kind: "pr",
    key,
    title,
    state: "open",
    url: "https://bitbucket.org/" + key.split("#")[0] + "/pull-requests/" + key.split("#")[1],
    assignee: author,
    labels: [],
    repo: key.split("#")[0],
    updatedAt: ago(60 * n + 20),
    ...over,
  });
  const bbRows = ja
    ? [
        bb(1, "acme/ledger#204", "締め処理のロックを行単位にする", "Sora Ueda", { checks: CI_GREEN, commentCount: 3 }),
        bb(2, "acme/ledger#201", "仕訳インポートの重複検知", "Kenta Mori", { state: "in_progress", checks: CI_RUNNING, commentCount: 7 }),
        bb(3, "acme/gateway#88", "レート制限のヘッダを返す", "Mika Ito", { updatedAt: ago(60 * 24 * 5) }),
      ]
    : [
        bb(1, "acme/ledger#204", "Lock the closing run per row", "Sora Ueda", { checks: CI_GREEN, commentCount: 3 }),
        bb(2, "acme/ledger#201", "Detect duplicate journal imports", "Kenta Mori", { state: "in_progress", checks: CI_RUNNING, commentCount: 7 }),
        bb(3, "acme/gateway#88", "Return the rate limit headers", "Mika Ito", { updatedAt: ago(60 * 24 * 5) }),
      ];
  // 38 items = 5 projects mixed, same assignee on every row. With the 3 GitHub ones, 41 in all.
  const jiraRows = Array.from({ length: 38 }, (_, i) =>
    jira(i + 1, `${PROJECTS[i % PROJECTS.length]}-${50 + i * 17}`, JIRA_TITLES[i % JIRA_TITLES.length], {
      state: i % 9 === 4 ? "in_progress" : "open",
    }),
  );
  return {
    items: [
      it("wi1", "demo/webshop#312", ja ? "クーポン併用時に税額がずれる" : "Tax is off when coupons stack", {
        labels: ["bug", "checkout"],
        updatedAt: ago(35),
        // Unread on the rail: capture.mjs seeds a baseline with fewer comments, so the count grew
        // (new-activity dot, bold title).
        commentCount: 5,
      }),
      it("wi2", "demo/webshop#308", ja ? "住所フォームの郵便番号補完" : "Autofill the postcode in the address form", {
        state: "in_progress",
        kind: "pr",
        labels: ["ui"],
        updatedAt: ago(150),
        // The row the features-page still opens (workItemDetail): a red CI and a conflict are the
        // two marks that make a PR worth opening before starting a review on it.
        checks: CI_RED,
        mergeable: "conflict",
        commentCount: 4,
      }),
      // The pull request the features-page still opens (workItemDetail): green CI, no conflict,
      // so the detail panel offers Merge.
      it("wi4", "demo/webshop#315", ja ? "注文履歴の並び順を安定させる" : "Keep the order history sort stable", {
        state: "in_progress",
        kind: "pr",
        labels: ["bug"],
        updatedAt: ago(70),
        checks: CI_GREEN,
        mergeable: "clean",
        commentCount: 2,
      }),
      // Keep one row with no labels. While the CP emitted a nil slice (null in JSON), this shape
      // turned the whole Console blank (docs/log/80 §80.17.5). Do not remove it.
      it("wi3", "demo/payments-api#77", ja ? "返金の冪等キーを再設計する" : "Redesign the refund idempotency key", {
        labels: null,
        updatedAt: ago(400),
        commentCount: 0,
      }),
      ...jiraRows,
      ...bbRows,
    ],
    queries: [
      {
        id: "wq1",
        provider: "github",
        label: ja ? "自分の未完了" : "Assigned to me",
        query: "assignee:@me is:open",
        repoHint: "",
        enabled: true,
        position: 0,
        fetchedAt: ago(6),
        lastError: "",
      },
      {
        id: "wq2",
        provider: "jira",
        label: ja ? "自分の課題" : "My issues",
        query: "assignee = currentUser() AND statusCategory != Done",
        repoHint: "",
        enabled: true,
        position: 1,
        fetchedAt: ago(6),
        lastError: "",
      },
      {
        id: "wq3",
        provider: "bitbucket",
        label: ja ? "レビュー待ち" : "Waiting on my review",
        query: 'acme/ledger reviewers.uuid="@me"',
        repoHint: "",
        enabled: true,
        position: 2,
        fetchedAt: ago(6),
        lastError: "",
      },
    ],
    // Exactly one item started, so the rail's "started" badge appears in the picture.
    sessions: [
      { id: "wl1", provider: "github", itemKey: "demo/webshop#312", sessionName: "sk4rq2f", repo: "webshop", branch: "feature/issue-312", createdAt: ago(30) },
    ],
    fetchedAt: ago(6),
    running: true,
  };
}

export function memos(locale) {
  const ja = locale === "ja";
  const m = (id, repo, category, body, pos) => ({
    id,
    repo,
    category,
    kind: "text",
    body,
    refPath: "",
    position: pos,
    createdAt: ago(pos * 30 + 40),
    sentAt: "",
  });
  return [
    m("m1", "webshop", ja ? "決済" : "Checkout", ja ? "クーポン併用時の税計算を確認する" : "Check tax when coupons stack", 1),
    m("m2", "webshop", ja ? "決済" : "Checkout", ja ? "0 円注文のログを Sentry に出す" : "Log zero-total orders to Sentry", 2),
    m("m3", "payments-api", "", ja ? "返金の冪等キーを再設計" : "Redesign the refund idempotency key", 3),
  ];
}

export function memoCategories(locale) {
  const ja = locale === "ja";
  return [
    { id: "k1", repo: "webshop", name: ja ? "決済" : "Checkout", position: 1 },
    { id: "k2", repo: "payments-api", name: ja ? "返金" : "Refunds", position: 2 },
  ];
}

export function schedules(locale) {
  const ja = locale === "ja";
  const at = (min) => new Date(NOW.getTime() + min * 60_000).toISOString();
  return [
    {
      id: "sch-1",
      spec_kind: "cron",
      spec: "0 9 * * 1-5",
      spec_label: ja ? "平日 9:00" : "Weekdays at 9:00",
      tz: "Asia/Tokyo",
      session_mode: "new",
      agent_kind: "claude",
      repo: "webshop",
      prompt: ja ? "昨日の変更をレビューして要点を報告して" : "Review yesterday's changes and report the highlights",
      enabled: true,
      next_run: at(1399),
      last_run: ago(41),
      last_status: "fired",
    },
    {
      id: "sch-2",
      spec_kind: "interval",
      spec: "21600",
      spec_label: ja ? "6 時間ごと" : "Every 6 hours",
      tz: "Asia/Tokyo",
      session_mode: "reuse",
      agent_kind: "codex",
      repo: "payments-api",
      prompt: ja ? "依存パッケージの脆弱性を確認" : "Check dependency advisories",
      enabled: true,
      next_run: at(154),
      last_run: ago(206),
      last_status: "fired",
    },
  ];
}

export function usage(locale) {
  return [];
}

export function stats() {
  return { cpu: 0.18, memUsed: 2147483648, memLimit: 10737418240 };
}

// ---- usage ledger (GET /api/usage/series) ------------------------------------------
// The Console asks for three series per view (the selected axis over time, feature ×
// model, kind × model), so this answers any (by, split, bucket) combination from one
// weight table. Wire shape: workspace/agent/internal/usagesvc/usage_series.go ↔ features/usage/api.ts.

// Relative weight of each value on each axis. Numbers are invented but ordered the way
// a real week looks: session work dwarfs everything, claude/opus carry most of it.
const USAGE_WEIGHTS = {
  feature: {
    session: 0.72,
    "assistant.chat": 0.13,
    compact: 0.06,
    "suggest.session": 0.04,
    "title.session": 0.03,
    "assistant.autoturn": 0.02,
  },
  kind: { claude: 0.61, codex: 0.22, cursor: 0.1, opencode: 0.07 },
  model: {
    "claude-opus-5-6": 0.44,
    "claude-sonnet-5-6": 0.19,
    "gpt-6-luna": 0.22,
    "grok-4.7-medium": 0.1,
    "opencode/nemotron-3-ultra-free": 0.05,
  },
  origin: { user: 0.78, schedule: 0.13, operator: 0.07, handoff: 0.02 },
  trigger: { user: 0.74, schedule: 0.13, auto: 0.08, operator: 0.05 },
};

// Which models each feature / agent actually used, so the "× model" matrices are not a
// dense grid of every combination (a real one is sparse).
const USAGE_PAIRS = {
  feature: {
    session: ["claude-opus-5-6", "gpt-6-luna", "grok-4.7-medium", "opencode/nemotron-3-ultra-free"],
    "assistant.chat": ["claude-sonnet-5-6", "gpt-6-luna"],
    compact: ["claude-sonnet-5-6"],
    "suggest.session": ["claude-sonnet-5-6"],
    "title.session": ["claude-sonnet-5-6"],
    "assistant.autoturn": ["claude-sonnet-5-6"],
  },
  kind: {
    claude: ["claude-opus-5-6", "claude-sonnet-5-6"],
    codex: ["gpt-6-luna"],
    cursor: ["grok-4.7-medium"],
    opencode: ["opencode/nemotron-3-ultra-free"],
  },
};

const WEEK_SPEND = 41_800_000; // total spend across the default 7-day window

// A deterministic 0.6–1.4 shape per bucket so the stacked chart has a weekday rhythm
// instead of flat bars (no Math.random — a re-run must not reshuffle the picture).
const bucketShape = (i, n) => 0.62 + 0.78 * Math.abs(Math.sin((i + 1) * 1.7)) * (i === n - 1 ? 0.55 : 1);

function agg(spend, calls) {
  const inTok = Math.round(spend * 0.34);
  const ccreate = Math.round(spend * 0.11);
  return {
    spend: Math.round(spend),
    in: inTok,
    out: Math.round(spend - inTok - ccreate),
    cread: Math.round(spend * 4.6), // cache reads dominate and are excluded from spend
    ccreate,
    calls: Math.max(1, Math.round(calls)),
    cost_usd: Math.round(spend * 0.0000042 * 10000) / 10000,
  };
}

const addAgg = (a, b) => ({
  spend: a.spend + b.spend,
  in: a.in + b.in,
  out: a.out + b.out,
  cread: a.cread + b.cread,
  ccreate: a.ccreate + b.ccreate,
  calls: a.calls + b.calls,
  cost_usd: Math.round((a.cost_usd + b.cost_usd) * 10000) / 10000,
});

const EMPTY_AGG = { spend: 0, in: 0, out: 0, cread: 0, ccreate: 0, calls: 0, cost_usd: 0 };

export function usageSeries(locale, q) {
  const by = q.get("by") || "feature";
  const split = q.get("split") || "";
  const bucket = q.get("bucket") === "hour" ? "hour" : "day";
  const to = q.get("to") ? new Date(q.get("to")) : NOW;
  const from = q.get("from") ? new Date(q.get("from")) : new Date(to.getTime() - 7 * 86400_000);
  const stepMs = bucket === "hour" ? 3600_000 : 86400_000;
  const n = Math.max(1, Math.min(48, Math.round((to - from) / stepMs)));
  const weights = USAGE_WEIGHTS[by] || USAGE_WEIGHTS.feature;
  // Scale to the requested window so a 24h view isn't shown a week's worth of tokens.
  const windowSpend = (WEEK_SPEND * (to - from)) / (7 * 86400_000);

  const shapes = Array.from({ length: n }, (_, i) => bucketShape(i, n));
  const shapeSum = shapes.reduce((a, b) => a + b, 0);

  // Bucket starts run backwards from the newest one, aligned to a LOCAL day/hour
  // boundary: the chart labels buckets in local time, so aligning to UTC would leave
  // the newest bucket short of "to" and the chart would end with dead space.
  const newest = new Date(to.getTime());
  if (bucket === "day") newest.setHours(0, 0, 0, 0);
  else newest.setMinutes(0, 0, 0);

  const buckets = [];
  let totals = { ...EMPTY_AGG };
  for (let i = 0; i < n; i++) {
    const t = new Date(newest.getTime() - (n - 1 - i) * stepMs);
    const bSpend = (windowSpend * shapes[i]) / shapeSum;
    const series = {};
    for (const [key, w] of Object.entries(weights)) {
      const a = agg(bSpend * w, (bSpend * w) / 26_000);
      series[key] = a;
      totals = addAgg(totals, a);
    }
    buckets.push({ t: t.toISOString(), series });
  }

  const resp = {
    from: from.toISOString(),
    to: to.toISOString(),
    bucket,
    by,
    buckets,
    totals,
    coverage: {
      claude: { tokens: "exact", model: "reported" },
      codex: { tokens: "exact", model: "reported" },
      cursor: { tokens: "none", model: "requested" },
      opencode: { tokens: "partial", model: "reported" },
    },
    unmeasured_calls: 37,
  };

  if (split) {
    resp.split = split;
    resp.matrix = {};
    const pairs = USAGE_PAIRS[by];
    for (const [key, w] of Object.entries(weights)) {
      const models = (pairs && pairs[key]) || Object.keys(USAGE_WEIGHTS.model);
      const rowSpend = windowSpend * w;
      // Split the row across its models by their own weights, renormalized to the row.
      const norm = models.reduce((s, m) => s + (USAGE_WEIGHTS.model[m] || 0.05), 0);
      resp.matrix[key] = {};
      for (const m of models) {
        const share = (USAGE_WEIGHTS.model[m] || 0.05) / norm;
        resp.matrix[key][m] = agg(rowSpend * share, (rowSpend * share) / 26_000);
      }
    }
  }
  return resp;
}

// rtk effect (GET /api/agents/rtk/gain) — the container-side savings history the usage
// tab's rtk card reads (schema is rtk's own `gain --all` JSON, passed through by the
// Agent verbatim: daily/weekly/monthly buckets + a lifetime summary, each with
// commands / in / out / savings% / exec-time). Fictional but plausible: ~46% average
// compression, a weekday-ish hump plus one spike so every granularity has a shape.
export function rtkGain() {
  // One bucket at `frac` (0..1 across the window) with weight w. Derived fields keep
  // the same arithmetic the card displays (saved = input - output, pct = saved/input).
  const bucket = (w, pctJitter) => {
    const saved = Math.round(38_000 * w);
    const pct = Math.min(96, Math.max(18, 46 + pctJitter));
    const input = Math.round(saved / (pct / 100));
    const commands = Math.max(3, Math.round(saved / 520));
    return {
      commands,
      input_tokens: input,
      output_tokens: input - saved,
      saved_tokens: saved,
      savings_pct: pct,
      total_time_ms: commands * 1400,
      avg_time_ms: 1400,
    };
  };
  const daily = Array.from({ length: 30 }, (_, i) => {
    const w = 0.5 + 0.5 * Math.sin((i / 29) * Math.PI) + (i === 21 ? 1.4 : 0);
    const t = new Date(NOW.getTime() - (29 - i) * 86400_000);
    return { date: t.toISOString().slice(0, 10), ...bucket(w, Math.round(18 * Math.sin(i * 2.3))) };
  });
  const weekly = Array.from({ length: 12 }, (_, i) => {
    const start = new Date(NOW.getTime() - (11 - i) * 7 * 86400_000);
    const end = new Date(start.getTime() + 6 * 86400_000);
    return {
      week_start: start.toISOString().slice(0, 10),
      week_end: end.toISOString().slice(0, 10),
      ...bucket(3.5 + 2.4 * Math.abs(Math.sin((i + 1) * 1.3)), Math.round(12 * Math.sin(i * 1.7))),
    };
  });
  const monthly = Array.from({ length: 6 }, (_, i) => {
    const t = new Date(NOW.getFullYear(), NOW.getMonth() - (5 - i), 1);
    const m = `${t.getFullYear()}-${String(t.getMonth() + 1).padStart(2, "0")}`;
    return { month: m, ...bucket(9 + 7 * Math.abs(Math.sin((i + 2) * 1.1)), Math.round(8 * Math.sin(i))) };
  });
  const saved = monthly.reduce((s, d) => s + d.saved_tokens, 0);
  const input = Math.round(saved / 0.46);
  const commands = monthly.reduce((s, d) => s + d.commands, 0);
  return {
    available: true,
    summary: {
      total_saved: saved,
      avg_savings_pct: 46,
      total_input: input,
      total_output: input - saved,
      total_commands: commands,
      total_time_ms: commands * 1400,
      avg_time_ms: 1400,
    },
    daily,
    weekly,
    monthly,
  };
}

// Cleanup survey (GET /sessions/cleanup) — a fleet that has drifted: several merged
// worktrees of one repo, a live one that must be kept, leftover merged branches, and
// stopped/archived sessions. Reasons travel as `reason_key` (ADR 0033), so the modal
// renders them from the Console catalog; `reason` is the ja fallback the Agent sends.
export function cleanupCandidates(locale) {
  const wt = (seg, branch, safety, key, extra = {}) => ({
    type: "worktree",
    action: safety === "keep" ? undefined : "delete_worktree",
    id: `webshop@${seg}`,
    repo: `webshop@${seg}`,
    path: `/home/dev/repos/webshop@${seg}`,
    branch,
    safety,
    reason_key: key,
    reason: "",
    ...extra,
  });
  return [
    wt("checkout-validation", "feat/checkout-validation", "keep", "clean.reason.wt_live"),
    wt("cart-badge", "temp/cart-badge", "safe", "clean.reason.wt_merged", { relation: "contained" }),
    wt("price-rounding", "temp/price-rounding", "safe", "clean.reason.wt_merged", { relation: "contained" }),
    wt("search-facets", "temp/search-facets", "review", "clean.reason.wt_unmerged", { relation: "unmerged" }),
    wt("i18n-sweep", "temp/i18n-sweep", "keep", "clean.reason.wt_dirty", { dirty: true, ahead: 1 }),
    {
      type: "branch", action: "delete_branch", id: "webshop", repo: "webshop",
      branch: "temp/cart-badge", safety: "safe", reason_key: "clean.reason.branch_merged", reason: "",
    },
    {
      type: "branch", action: "delete_branch", id: "webshop", repo: "webshop",
      branch: "temp/legacy-checkout", safety: "safe", reason_key: "clean.reason.branch_merged", reason: "",
    },
    {
      type: "session", action: "archive_session", id: "sk9wq1a",
      display: L(locale, "カート表示のバッジ調整", "Cart badge tweak"), kind: "claude",
      repo: "webshop@cart-badge", path: "/home/dev/repos/webshop@cart-badge",
      safety: "review", reason_key: "clean.reason.stopped", reason: "",
    },
    {
      type: "session", action: "delete_session", id: "sm2vt7c",
      display: L(locale, "検索ファセットの設計メモ", "Search facet design notes"), kind: "codex",
      repo: "webshop@search-facets", path: "/home/dev/repos/webshop@search-facets",
      safety: "review", reason_key: "clean.reason.archived", reason: "",
    },
    {
      type: "session", action: "archive_session", id: "sp3hd8k",
      display: L(locale, "返金 API の契約整理", "Refund API contract"), kind: "codex",
      repo: "payments-api", path: "/home/dev/repos/payments-api",
      safety: "review", reason_key: "clean.reason.stopped", reason: "",
    },
    {
      type: "branch", action: "delete_branch", id: "payments-api", repo: "payments-api",
      branch: "temp/refund-contract", safety: "safe", reason_key: "clean.reason.branch_merged", reason: "",
    },
  ];
}

export function cleanupArchives(locale) {
  return [
    {
      id: "20260726-091500-slot3", at: "2026-07-26T09:15:00Z", reason: "delete_session",
      sessions: [{ name: "sq8kd2m", display: L(locale, "旧チェックアウト調査", "Old checkout probe") }],
    },
    {
      id: "20260724-183000-slot1", at: "2026-07-24T18:30:00Z", reason: "delete_branch",
      branches: [{ repo: "webshop", name: "temp/old-cart" }],
    },
  ];
}

// --- Cloud cost (docs/log/67 + ADR 0048) --------------------------------------------
// Keeps the measured shape in which shared costs are most of the bill. Shrinking that here
// would make the harness screen look as if nearly everything is attributable to an individual,
// and the most important fact about this feature — that the amount shown per person is only a
// part of the whole — could no longer be checked.
export const costProfile = () => ({
  runtime: "ecs-ec2",
  available: true,
  verified: true,
  attributable: ["slot_hours", "home_volume", "snapshots"],
  shared: ["nat", "dns", "lb", "db", "efs", "idle_pool", "cp", "tax"],
});

const costMeta = () => ({
  currency: "USD",
  first_day: "2026-08-17",
  last_day: "2026-09-15",
  estimated: true,
  lag_hours: 24,
  profile: costProfile(),
});

// 30 daily buckets. Only the last day is unsettled, so the striped fill is visible.
const costDays = () => {
  const out = [];
  for (let i = 29; i >= 0; i--) {
    const d = new Date(Date.UTC(2026, 8, 15) - i * 86400000).toISOString().slice(0, 10);
    const weekend = [0, 6].includes(new Date(d + "T00:00:00Z").getUTCDay());
    out.push({ day: d, unblended_micro: weekend ? 120_000 + i * 900 : 640_000 + i * 4_200, estimated: i === 0 });
  }
  return out;
};

export const myCloudCost = () => ({
  from: "2026-08-17",
  to: "2026-09-15",
  total_micro: costDays().reduce((s, d) => s + d.unblended_micro, 0),
  days: costDays(),
  services: [
    { service: "Amazon Elastic Compute Cloud - Compute", unblended_micro: 12_480_000 },
    { service: "EC2 - Other", unblended_micro: 2_910_000 },
    { service: "Amazon Elastic Block Store", unblended_micro: 640_000 },
  ],
  meta: costMeta(),
});

// --- Admin member detail (docs/log/67 §67.15) ---------------------------------------
// This drill-down had no stub at all, so the admin surface could not be inspected visually —
// and two real bugs showed up only that way, with every DOM test passing. The stubs go far
// enough to render the detail (resources -> cost -> sessions).
export const adminTenants = () => ({
  tenants: [{ slug: "demo", name: "Demo Team", users: 3, running: 1, max_sessions: 8 }],
  super_admin: false,
});

export const adminMembers = () => ({
  members: [
    { user_key: "aoi-tanaka", email: "aoi@example.com", role: "tenant_admin", state: "running", max_sessions: 8, disk_gb: 50 },
    { user_key: "ren-sato", email: "ren@example.com", role: "member", state: "stopped", max_sessions: 4 },
    { user_key: "mio-kubo", email: "mio@example.com", role: "member", state: "stopped" },
  ],
});

export const adminMemberStats = () => ({
  running: true,
  mem_used: 5_100_000_000,
  mem_max: 8_589_934_592,
  cpu_pct: 34,
  disk_used: 21_500_000_000,
  disk_quota: 53_687_091_200,
});

export const adminMemberSessions = (locale) => ({ sessions: sessions(locale).slice(0, 3) });

// Cost for a single person. Same shape as myCloudCost, because the CP returns the same
// aggregation. The amounts match the top row of the list (aoi-tanaka), so a mismatch between
// list and detail is visible.
export const memberCloudCost = () => ({
  from: "2026-08-17",
  to: "2026-09-15",
  total_micro: 16_030_000,
  days: costDays().map((d) => ({ ...d, unblended_micro: Math.round(d.unblended_micro * 0.55) })),
  services: [
    { service: "Amazon Elastic Compute Cloud - Compute", unblended_micro: 12_480_000 },
    { service: "EC2 - Other", unblended_micro: 2_910_000 },
    { service: "Amazon Elastic Block Store", unblended_micro: 640_000 },
  ],
  meta: costMeta(),
});

export const adminCloudCost = () => ({
  from: "2026-08-17",
  to: "2026-09-15",
  members: [
    { tenant: "demo", membership_id: "m1", user_key: "aoi-tanaka", email: "aoi@example.com", unblended_micro: 16_030_000 },
    { tenant: "demo", membership_id: "m2", user_key: "ren-sato", email: "ren@example.com", unblended_micro: 9_240_000 },
    { tenant: "demo", membership_id: "m3", user_key: "mio-kubo", email: "mio@example.com", unblended_micro: 3_870_000 },
  ],
  attributed_micro: 29_140_000,
  shared_micro: 96_500_000,
  shared_services: [
    { service: "Amazon Virtual Private Cloud", unblended_micro: 41_200_000 },
    { service: "Amazon Route 53", unblended_micro: 22_500_000 },
    { service: "Amazon Elastic File System", unblended_micro: 12_800_000 },
    { service: "Amazon Elastic Load Balancing", unblended_micro: 8_900_000 },
    { service: "Amazon Relational Database Service", unblended_micro: 7_100_000 },
    { service: "Tax", unblended_micro: 4_000_000 },
  ],
  // The same shared money by af-role (ADR 0048 decision 15). Proportions follow the measured
  // ones on af-sandbox: the engines are a real block (19% of the whole bill there), the
  // platform residual is still the largest row, and `slot` in the shared bucket is small
  // because a held slot is answered by the per-member view instead.
  shared_groups: [
    { group: "platform", unblended_micro: 62_300_000 },
    { group: "engine", unblended_micro: 28_400_000 },
    { group: "pool", unblended_micro: 4_600_000 },
    { group: "tts", unblended_micro: 1_200_000 },
  ],
  shared_roles: [
    { role: "", group: "platform", unblended_micro: 62_300_000 },
    { role: "engine-llm", group: "engine", unblended_micro: 25_100_000 },
    { role: "slot", group: "pool", unblended_micro: 4_600_000 },
    { role: "engine-image", group: "engine", unblended_micro: 2_900_000 },
    { role: "tts-engine", group: "tts", unblended_micro: 1_200_000 },
    { role: "engine-models", group: "engine", unblended_micro: 400_000 },
  ],
  meta: costMeta(),
});

// ---- skill picker (docs/log/50 / §9 two tiers) --------------------------------------
// Two of the session's own (a project skill and a command) and the skills the claude CLI
// ships, as the Agent reports them: source "cli", no description (the Console fills the
// well-known ones from its i18n table and shows the rest by name).
export function sessionSkills(locale) {
  const ja = locale === "ja";
  const own = [
    { name: "handoff", description: ja ? "作業の引き継ぎ書を書く" : "Write a handoff note", source: "project", type: "skill", invoke: "/handoff " },
    { name: "proofread", description: ja ? "原稿の形式を整える" : "Tidy a manuscript", argumentHint: ja ? "<章番号>" : "<chapter>", source: "project", type: "command", invoke: "/proofread " },
  ];
  const cli = ["code-review", "dataviz", "loop", "run", "schedule", "simplify", "update-config", "verify"].map((name) => ({
    name,
    source: "cli",
    type: "skill",
    invoke: "/" + name + " ",
  }));
  return [...own, ...cli].sort((a, b) => (a.name < b.name ? -1 : 1));
}

// The fleet session graph (ADR 0096): the ledger page GET /api/fleet-graph serves.
//
// Lane ids line up with sessions() above on purpose — presence is decided by the ledger
// AND the live session list together, so a page whose names do not appear in /api/sessions
// would render every lane as "gone" and hide exactly the states this figure exists for.
// Two ids here are deliberately absent from that list: the archived lane (the Agent's list
// skips archived rows) and the erased one (its lineage was deleted; only activity remains).
export function fleetGraph(locale) {
  const now = NOW.getTime();
  const min = (m) => now - m * 60_000;
  return {
    since: min(24 * 60),
    until: now,
    now,
    lineage: [
      { ev: "birth", ts: min(760), name: "sh2vt8p", kind: "shell", repo: "webshop", origin: "user", display: L(locale, "ビルド確認", "Build check") },
      { ev: "birth", ts: min(700), name: "sk4rq2f", kind: "claude", repo: "webshop", origin: "user", display: L(locale, "チェックアウトの入力検証", "Checkout input validation") },
      { ev: "birth", ts: min(620), name: "sc9lm3d", kind: "codex", repo: "webshop", origin: "session", originSession: "sk4rq2f", display: L(locale, "返金 API の契約整理", "Refund API contract") },
      { ev: "birth", ts: min(540), name: "scu7bx1", kind: "cursor", repo: "webshop", origin: "session", originSession: "sk4rq2f", display: L(locale, "カート UI の余白調整", "Cart UI spacing") },
      { ev: "birth", ts: min(480), name: "sq3hn7v", kind: "copilot", repo: "infra", origin: "schedule", display: L(locale, "Terraform の lint 追従", "Terraform lint follow-up") },
      { ev: "birth", ts: min(300), name: "so5nw6k", kind: "opencode", repo: "webshop", origin: "user", display: L(locale, "在庫同期バッチの調査", "Stock sync batch triage") },
      { ev: "death", ts: min(90), name: "so5nw6k" },
      { ev: "birth", ts: min(610), name: "sv1kp4q", kind: "claude", repo: "webshop", origin: "session", originSession: "sc9lm3d", display: L(locale, "返金テストの追加", "Refund tests") },
      { ev: "death", ts: min(400), name: "sv1kp4q" },
      { ev: "archived", ts: min(390), name: "sv1kp4q", archived: true },
      { ev: "birth", ts: min(240), name: "sw8zt2r", kind: "claude", repo: "infra", origin: "session", originSession: "sx0ghost", display: L(locale, "GPU 使い捨て検証", "Throwaway GPU probe") },
    ],
    activity: [
      { ev: "instruct", ts: min(695), from: "user", to: "sk4rq2f", excerpt: L(locale, "カートの合計が 0 円のときを弾いてほしい", "Reject zero-total carts") },
      { ev: "state", ts: min(690), name: "sk4rq2f", to: "working" },
      { ev: "peer", ts: min(600), from: "sk4rq2f", to: "sc9lm3d", intent: "request" },
      { ev: "state", ts: min(600), name: "sc9lm3d", to: "working" },
      { ev: "state", ts: min(430), name: "sc9lm3d", to: "question" },
      { ev: "report", ts: min(405), from: "sv1kp4q", to: "conv:ops-1", kind: "answer-ready" },
      { ev: "instruct", ts: min(300), from: "schedule", to: "sq3hn7v", excerpt: L(locale, "定時の lint 追従", "Scheduled lint follow-up") },
      { ev: "state", ts: min(299), name: "sq3hn7v", to: "working" },
      { ev: "state", ts: min(120), name: "so5nw6k", to: "idle" },
      { ev: "peer", ts: min(110), from: "sk4rq2f", to: "sdelet0", intent: "notice" },
      { ev: "state", ts: min(60), name: "scu7bx1", to: "idle" },
    ],
    coverage: { activitySince: min(24 * 60), lineageSince: min(24 * 60) },
  };
}

// ── A fleet at SCALE (docs/log/101 §101.13) ─────────────────────────────────────────
// The nine hand-written lanes above are what the README shot wants; they are also small
// enough to hide every geometry defect that only appears with a real fleet. A user's own
// workspace reached 78 lanes, and at that size an arrow from OUTSIDE the figure (a person
// or a chat conversation instructing a session) was drawn from the figure's top edge down
// to its lane — a 2,400px vertical line crossing every row. `--fleet-lanes N` on
// server.mjs serves this instead, and console/scripts/fleetgraph/check.mjs measures it.
//
// The shape is deliberately the shape that goes wrong: families a few deep (so most
// lineage arrows are short), and instructions arriving from `user` / `conv:` at lanes all
// the way down the figure (so the external arrows are as long as the figure allows).
const bigName = (i) => `sbig${String(i).padStart(3, "0")}`;
const BIG_KINDS = ["claude", "codex", "opencode", "cursor", "shell"];

export function fleetGraphBig(locale, lanes) {
  const now = NOW.getTime();
  const min = (m) => now - m * 60_000;
  const lineage = [];
  const activity = [];
  for (let i = 0; i < lanes; i++) {
    const born = min(1380 - Math.floor((i * 1300) / lanes));
    // Every third lane is a child of the one before it, so families stay shallow and the
    // family arrows stay between adjacent rows — which is exactly why they are NOT the
    // problem and the external ones are.
    const parent = i % 3 !== 0 && i > 0 ? { origin: "session", originSession: bigName(i - 1) } : { origin: "user" };
    lineage.push({
      ev: "birth",
      ts: born,
      name: bigName(i),
      kind: BIG_KINDS[i % BIG_KINDS.length],
      repo: "webshop",
      display: L(locale, `作業レーン ${i + 1}`, `Work lane ${i + 1}`),
      ...parent,
    });
    if (i % 4 === 3) lineage.push({ ev: "death", ts: born + 40 * 60_000, name: bigName(i) });
    activity.push({ ev: "state", ts: born + 60_000, name: bigName(i), to: i % 5 === 0 ? "question" : "working" });
    activity.push({ ev: "state", ts: born + 30 * 60_000, name: bigName(i), to: "idle" });
    // The instruction that made the line: from a person or a conversation — neither of
    // which ever has a lane — into a lane that may be at the very bottom of the figure.
    if (i % 2 === 0) {
      activity.push({
        ev: "instruct",
        ts: born + 30_000,
        from: i % 4 === 0 ? "user" : "conv:ops-1",
        to: bigName(i),
        excerpt: L(locale, "これを見てほしい", "take a look at this"),
      });
    }
    if (i % 7 === 0) activity.push({ ev: "report", ts: born + 35 * 60_000, from: bigName(i), to: "conv:ops-1", kind: "answer-ready" });
    // A peer message between two DISTANT lanes: the one lane-to-lane arrow that is long.
    if (i % 11 === 5 && i + 20 < lanes) {
      activity.push({ ev: "peer", ts: born + 20 * 60_000, from: bigName(i), to: bigName(i + 20), intent: "request" });
    }
  }
  return { since: min(24 * 60), until: now, now, lineage, activity, coverage: { activitySince: min(24 * 60), lineageSince: min(24 * 60) } };
}

/** The live rows behind fleetGraphBig — presence needs both halves (ADR 0096). */
export function sessionsBig(locale, lanes) {
  const out = [];
  for (let i = 0; i < lanes; i++) {
    if (i % 4 === 3) continue; // the ones that died and are no longer listed
    out.push({
      name: bigName(i),
      kind: BIG_KINDS[i % BIG_KINDS.length],
      driver: "tui",
      title: L(locale, `作業レーン ${i + 1}`, `Work lane ${i + 1}`),
      repo: "webshop",
      dir: "~/repos/webshop",
      path: "/home/dev/repos/webshop",
      state: i % 5 === 0 ? "question" : "idle",
      alive: true,
      model: "claude-opus-5-6",
      ...(i % 3 !== 0 && i > 0 ? { originSession: bigName(i - 1) } : {}),
    });
  }
  return out;
}

// ---- image studio (ADR 0100) -------------------------------------------------------------
// One studio, bound to the claude session above, a few edits in, one trial pressed. The shapes
// are console/src/features/imagegen/wire.ts (ImageStudio*, DraftLog*, Knowledge*), and the
// values are what the real Agent answers (checked against it on 2026-09-24): versions are
// `v<N>` per studio, a params change is one row per knob (`params.cfg`), pictures and knowledge
// files come back as absolute paths, and a claude transcript carries no output or input summary
// for af's tools.

export const STUDIO_ID = "5f0c2d1e-8a4b-4c3d-9e2f-1a2b3c4d5e6f";
export const OTHER_STUDIO_ID = "0b7d9e2a-3c4f-4a5b-8c6d-7e8f9a0b1c2d";

const studioDraft = (dark) => ({
  provider: "comfy",
  model: "demo-illustration-xl",
  prompt: dark
    ? "harbour at dusk, fishing boats, cat sitting on the sea wall, calm water, dim light, lanterns, masterpiece, best quality"
    : "harbour at dusk, fishing boats, cat sitting on the sea wall, calm water, masterpiece, best quality",
  negativePrompt: "people, blurry",
  size: "1216x832",
  params: { steps: 28, cfg: 5, sampler: "dpmpp_2m", scheduler: "karras" },
  loras: [{ name: "add-detail", weight: 0.8 }],
  seed_policy: "fixed",
  seed: 815723004,
  jobs: 40,
});

const studioLog = (reads) => {
  const log = [
    {
      seq: 5,
      kind: "edit",
      at: ago(14),
      author: "human",
      changes: [{ field: "negativePrompt", before: "", after: "people, blurry" }],
      draft: studioDraft(false),
    },
    {
      seq: 6,
      kind: "edit",
      at: ago(12),
      author: "agent",
      session: "swnd7qa",
      changes: [
        { field: "prompt", before: "harbour at dusk", after: studioDraft(false).prompt },
        { field: "params.cfg", before: 7, after: 5 },
      ],
      draft: studioDraft(false),
    },
    { seq: 7, kind: "press", at: ago(10), author: "human", version: "v2", mode: "trial", draft: studioDraft(false) },
    { seq: 8, kind: "press_result", at: ago(10), version: "v2", jobs: ["t1"], state: "ok" },
  ];
  // From the second read on, the agent has answered "darker": the pane's poll picks the edit
  // up and outlines the fields it moved.
  if (reads > 1) {
    log.push({
      seq: 9,
      kind: "edit",
      at: ago(1),
      author: "agent",
      session: "swnd7qa",
      changes: [{ field: "prompt", before: studioDraft(false).prompt, after: studioDraft(true).prompt }],
      draft: studioDraft(true),
    });
  }
  return log;
};

export function imagegenStudio(locale, reads) {
  return {
    id: STUDIO_ID,
    title: L(locale, "港の夕暮れ", "Harbour at dusk"),
    draft: studioDraft(reads > 1),
    locks: ["negativePrompt"],
    session: "swnd7qa",
    agent_trial: true,
    created_at: ago(30),
    updated_at: reads > 1 ? ago(1) : ago(12),
    recent_log: studioLog(reads),
  };
}

export function imagegenStudios(locale) {
  const created = imagegenCreatedList();
  return {
    studios: [
      ...created,
      { id: STUDIO_ID, title: L(locale, "港の夕暮れ", "Harbour at dusk"), session: "swnd7qa", created_at: ago(30), updated_at: ago(1) },
      { id: OTHER_STUDIO_ID, title: L(locale, "表紙の案", "Cover ideas"), created_at: ago(60 * 30), updated_at: ago(60 * 26) },
    ],
  };
}

// Studios made by "+ New studio" or a pane's first open: untitled, empty, named by their date.
const created = [];

export function imagegenNewStudio(id, sent = null) {
  const at = new Date().toISOString();
  const s = {
    id,
    title: typeof sent?.title === "string" ? sent.title : "",
    draft: sent?.draft && typeof sent.draft === "object" ? { ...sent.draft } : {},
    agent_trial: true,
    created_at: at,
    updated_at: at,
    recent_log: [],
  };
  created.unshift(s);
  return s;
}

// A PUT on a studio made here: the merge patch applied (null clears a key), as the Agent does.
export function imagegenPatchCreated(s, patch) {
  if (patch && typeof patch === "object") {
    for (const [k, v] of Object.entries(patch.draft || {})) {
      if (v === null) delete s.draft[k];
      else s.draft[k] = v;
    }
    if (typeof patch.title === "string") s.title = patch.title;
    if (Array.isArray(patch.locks)) s.locks = patch.locks;
    if (typeof patch.agent_trial === "boolean") s.agent_trial = patch.agent_trial;
    s.updated_at = new Date().toISOString();
  }
  return s;
}

export const imagegenCreatedStudio = (id) => created.find((s) => s.id === id) || null;
const imagegenCreatedList = () => created.map(({ id, title, created_at, updated_at }) => ({ id, title, created_at, updated_at }));

// A page is oldest first, as the Agent slices it.
export function imagegenDraftLog() {
  return {
    entries: [
      { seq: 3, kind: "edit", at: ago(18), author: "human", changes: [{ field: "model", before: "", after: "demo-illustration-xl" }], draft: studioDraft(false) },
      { seq: 4, kind: "edit", at: ago(16), author: "agent", session: "swnd7qa", changes: [{ field: "size", after: "1216x832" }], draft: studioDraft(false) },
    ],
  };
}

const MEMBER_HOME = "/home/dev";

export function imagegenHistory() {
  const iso = (secAgo) => new Date(NOW.getTime() - secAgo * 1000).toISOString();
  return {
    items: [
      { path: `${MEMBER_HOME}/.cache/agent-fleet/generated/console/trial/image-1757900000-1.png`, studio: STUDIO_ID, version: "v2", created_at: iso(600), trial: true },
      { path: `${MEMBER_HOME}/.cache/agent-fleet/generated/console/image-1757912-1.png`, studio: STUDIO_ID, version: "v1", created_at: iso(3600) },
      { path: `${MEMBER_HOME}/.cache/agent-fleet/generated/console/image-1757911-1.png`, studio: STUDIO_ID, version: "v1", created_at: iso(3660) },
    ],
  };
}

export function imagegenKnowledge(locale, scope, key) {
  const ja = locale === "ja";
  return {
    scope,
    key,
    path: `${MEMBER_HOME}/imagegen-knowledge/${scope === "family" ? "families" : "models"}/${encodeURIComponent(key)}.md`,
    // The browse root is home here, so the Files pane reaches the file.
    files_path: `imagegen-knowledge/${scope === "family" ? "families" : "models"}/${encodeURIComponent(key)}.md`,
    version: "3f9c1a7e5b2d4c60",
    summary: ja ? "タグを重要な順に。cfg は 5 前後が肌の質感に合う。" : "Tags, most important first. cfg around 5 suits skin.",
    settings: "steps 28 / dpmpp_2m karras",
    prompts: ja ? "夜景は `dim light, lanterns` を足すと空が潰れない。" : "For night scenes add `dim light, lanterns` so the sky does not crush.",
    records: ja ? "- 2026-09-20 · agent swnd7qa: cfg 7 は肌が硬い (根拠: v1)" : "- 2026-09-20 · agent swnd7qa: cfg 7 makes the skin stiff (evidence: v1)",
  };
}

export function imagegenPersona(locale) {
  return {
    prompt: L(
      locale,
      "あなたは画像生成スタジオの相棒です。発言を受けたらまず get_image_studio を呼んでください。",
      "You are the image studio's partner. On every message, call get_image_studio first.",
    ),
    lang: locale,
  };
}

// The studio's conversation: the agent read a scene note and filled the draft.
export function studioTurns(locale) {
  const ja = locale === "ja";
  const say = (idx, min, text) => ({ role: "user", idx, ts: ago(min), text, parts: [{ kind: "text", text }] });
  return [
    say(1, 13, ja ? "docs/scenes/harbour.md を読んで、その港を夕暮れの絵に" : "Read docs/scenes/harbour.md and paint that harbour at dusk"),
    {
      role: "assistant",
      idx: 2,
      ts: ago(12),
      model: "claude-opus-5-6",
      text: "",
      parts: [
        { kind: "tool", tool: "mcp__af_40ed9852__get_image_studio" },
        { kind: "tool", tool: "Read", info: "docs/scenes/harbour.md", output: ja ? "31 行を読み込みました" : "read 31 lines" },
        { kind: "tool", tool: "mcp__af_40ed9852__set_image_draft" },
        {
          kind: "text",
          text: ja
            ? "漁船と防波堤の猫を入れ、cfg を 7 から 5 に下げました。生成は押してください。"
            : "Added the fishing boats and a cat on the sea wall, and lowered cfg from 7 to 5. Press generate when ready.",
        },
      ],
    },
    // The studio's signal line rides the wire and the transcript strips it: this turn renders
    // as "darker" alone.
    say(3, 2, (ja ? "もっと暗く" : "Darker") + "\n\n[studio v8 · " + (ja ? "新しい結果 1" : "1 new results") + " → get_image_studio]"),
    {
      role: "assistant",
      idx: 4,
      ts: ago(1),
      model: "claude-opus-5-6",
      text: "",
      parts: [
        { kind: "tool", tool: "mcp__af_40ed9852__get_image_studio" },
        { kind: "tool", tool: "mcp__af_40ed9852__set_image_draft" },
        { kind: "text", text: ja ? "灯りと薄暗さの指定を足しました。" : "Added dim light and lanterns." },
      ],
    },
  ];
}

// GET /api/repos/{name}/gitflow — console/src/features/repos/gitflow.ts GitflowState.
export function gitflow() {
  return {
    current: {},
    prefill: { production: "main", development: "develop", feature: "feature/", bugfix: "", release: "release/", hotfix: "hotfix/", versiontag: "" },
    local: ["main"],
    origin: ["main", "develop"],
    native: false,
    committed: [],
  };
}

// ---- file viewer: the fictional files fsFile serves -------------------------------------------
// For the features-page still (scene "files"). Paths are workspace-relative, the way the Agent
// answers them ("repos/<repo>/…").
const CHECKOUT_DOC = {
  en: `---
title: Checkout flow
owner: payments-team
status: reviewed
updated: "2026-09-18"
---

# Checkout flow

How an order goes from the cart to a charged card. The stock reservation comes **before**
the payment authorisation, so a card is never charged for items that are gone.

## Sequence

\`\`\`mermaid
sequenceDiagram
  participant B as Browser
  participant A as Checkout API
  participant S as Stock
  participant P as Payments
  B->>A: POST /checkout
  A->>A: validate(cart)
  A->>S: reserve(items)
  S-->>A: reserved (15 min hold)
  A->>P: authorize(total)
  P-->>A: authorized
  A-->>B: 201 order created
\`\`\`

## Validation rules

| Rule | Error | Where |
|---|---|---|
| Cart is not empty | \`CART_EMPTY\` | src/checkout/validate.ts:18 |
| Total is above zero after coupons | \`TOTAL_ZERO\` | src/checkout/validate.ts:42 |
| Coupons stack at most twice | \`COUPON_LIMIT\` | src/checkout/coupons.ts:77 |

\`\`\`ts
export function assertPayable(total: Money): void {
  if (total.minor <= 0) throw new CheckoutError("TOTAL_ZERO");
}
\`\`\`

## Open questions

- [x] Release the stock hold when the authorisation fails
- [ ] Retry the authorisation once on a gateway timeout
`,
  ja: `---
title: 購入フロー
owner: payments-team
status: reviewed
updated: "2026-09-18"
---

# 購入フロー

カートから決済完了までの流れ。在庫の確保を決済の与信より**先に**行うので、在庫切れの商品に
課金されることはない。

## シーケンス

\`\`\`mermaid
sequenceDiagram
  participant B as ブラウザ
  participant A as Checkout API
  participant S as 在庫
  participant P as 決済
  B->>A: POST /checkout
  A->>A: validate(cart)
  A->>S: reserve(items)
  S-->>A: 確保（15 分保持）
  A->>P: authorize(total)
  P-->>A: 与信 OK
  A-->>B: 201 注文作成
\`\`\`

## 検証ルール

| ルール | エラー | 場所 |
|---|---|---|
| カートが空でない | \`CART_EMPTY\` | src/checkout/validate.ts:18 |
| クーポン適用後の合計が 0 より大きい | \`TOTAL_ZERO\` | src/checkout/validate.ts:42 |
| クーポンの併用は 2 枚まで | \`COUPON_LIMIT\` | src/checkout/coupons.ts:77 |

\`\`\`ts
export function assertPayable(total: Money): void {
  if (total.minor <= 0) throw new CheckoutError("TOTAL_ZERO");
}
\`\`\`

## 未決事項

- [x] 与信に失敗したら在庫の確保を解除する
- [ ] 決済ゲートウェイのタイムアウトで与信を 1 回だけ再試行する
`,
};

// An uncompressed draw.io document (the viewer reads plain <mxGraphModel> as well as the
// compressed form the desktop app writes). Labels stay English in both locales: they are
// component names, the way a real team's diagram would carry them.
const box = (id, label, x, y, w, h, style) =>
  `<mxCell id="${id}" value="${label}" style="${style}" vertex="1" parent="1"><mxGeometry x="${x}" y="${y}" width="${w}" height="${h}" as="geometry"/></mxCell>`;
const edge = (id, s, t, label = "") =>
  `<mxCell id="${id}" value="${label}" style="endArrow=block;html=1;strokeWidth=2;strokeColor=#6c8ebf;fontSize=12;" edge="1" parent="1" source="${s}" target="${t}"><mxGeometry relative="1" as="geometry"/></mxCell>`;
const SVC = "rounded=1;whiteSpace=wrap;html=1;fillColor=#dae8fc;strokeColor=#6c8ebf;fontSize=14;fontStyle=1;";
const EXT = "rounded=1;whiteSpace=wrap;html=1;fillColor=#fff2cc;strokeColor=#d6b656;fontSize=14;";
const DB = "shape=cylinder3;whiteSpace=wrap;html=1;boundedLbl=1;size=12;fillColor=#d5e8d4;strokeColor=#82b366;fontSize=14;";
const ARCH_DRAWIO = `<mxfile host="drawio"><diagram id="arch" name="webshop"><mxGraphModel dx="1000" dy="700" grid="0" gridSize="10" guides="1" tooltips="1" connect="1" arrows="1" fold="1" page="0" pageScale="1" pageWidth="900" pageHeight="700" math="0" shadow="0"><root><mxCell id="0"/><mxCell id="1" parent="0"/>${[
  box("web", "Browser", 20, 150, 120, 60, EXT),
  box("cdn", "CDN", 200, 150, 110, 60, EXT),
  box("api", "Checkout API", 380, 150, 150, 60, SVC),
  box("stock", "Stock service", 620, 50, 150, 60, SVC),
  box("pay", "Payments", 620, 250, 150, 60, EXT),
  box("db", "PostgreSQL", 395, 300, 120, 80, DB),
  box("q", "Order events", 620, 400, 150, 50, "rounded=0;whiteSpace=wrap;html=1;fillColor=#e1d5e7;strokeColor=#9673a6;fontSize=14;"),
  edge("e1", "web", "cdn"),
  edge("e2", "cdn", "api", "HTTPS"),
  edge("e3", "api", "stock", "reserve"),
  edge("e4", "api", "pay", "authorize"),
  edge("e5", "api", "db"),
  edge("e6", "db", "q", "outbox"),
].join("")}</root></mxGraphModel></diagram></mxfile>`;

const FILES = {
  "repos/webshop/docs/checkout-flow.md": (locale) => CHECKOUT_DOC[locale === "ja" ? "ja" : "en"],
  "repos/webshop/docs/architecture.drawio": () => ARCH_DRAWIO,
};

// The live read of demo/webshop#308 behind the work-item detail panel (read.ts WorkItemDetail):
// red CI and a conflict, one approval and one change request — the state that makes a reviewer
// want to look before starting a session on the head branch.
export function workItemDetail(locale, key) {
  const ja = locale === "ja";
  const base = {
    provider: "github",
    key,
    kind: "pr",
    state: "open",
    author: "Kai Morgan",
    assignee: "demo",
    repo: "demo/webshop",
    draft: false,
    merged: false,
    baseBranch: "develop",
    mergeMethods: ["merge", "squash", "rebase"],
    defaultMergeMethod: "squash",
    canMerge: true,
  };
  if (key === "demo/webshop#315") {
    // Clean and green with one approval: the shape that draws an enabled Merge button.
    return {
      ...base,
      title: ja ? "注文履歴の並び順を安定させる" : "Keep the order history sort stable",
      url: "https://github.com/demo/webshop/pull/315",
      labels: ["bug"],
      labelColors: { bug: "d73a4a" },
      updatedAt: ago(70),
      mergeable: "clean",
      mergeableState: "clean",
      headSha: "9f3c1e07a4b25d86c0e1f7a39b8d24c65e0a1b73",
      headBranch: "fix/order-history-sort",
      additions: 42,
      deletions: 11,
      changedFiles: 3,
      comments: 2,
      reviews: [{ name: "Sora Nishida", state: "approved" }],
      checks: CI_GREEN,
    };
  }
  if (key !== "demo/webshop#308") return { error: { code: "not_found", message: "no such item" } };
  return {
    ...base,
    title: ja ? "住所フォームの郵便番号補完" : "Autofill the postcode in the address form",
    url: "https://github.com/demo/webshop/pull/308",
    labels: ["ui"],
    labelColors: { ui: "1d76db" },
    updatedAt: ago(150),
    mergeable: "conflict",
    mergeableState: "dirty",
    headSha: "5b8e2d41c7f093a6e1d4b0c82f7a9e3d16c54a08",
    headBranch: "feat/postcode-autofill",
    additions: 214,
    deletions: 37,
    changedFiles: 9,
    comments: 4,
    reviews: [
      { name: "Sora Nishida", state: "approved" },
      { name: "Rin Takada", state: "changes_requested" },
    ],
    checks: CI_RED,
  };
}

// GET /api/session-search (ADR 0110). The snippets do not have to contain the query: the palette
// shows the server's hits as they are, which is what a bigram match looks like too.
export function sessionSearch(locale, q) {
  if (!q.trim()) return { hits: [], indexing: false, indexed: 0, total: 0 };
  const ago = (h) => new Date(Date.now() - h * 3600e3).toISOString().replace(/\.\d+Z$/, "Z");
  const ja = locale === "ja";
  return {
    hits: [
      { session: "swnd7qa", display: ja ? "決済画面の改修" : "Checkout rework", kind: "claude", repo: "webshop", idx: 412, role: "assistant", ts: ago(3), score: 4.2,
        snippet: ja ? "…原因はトークンの更新漏れでした。認証エラーは refresh の前に期限切れを判定していたためで、auth.go の判定順を入れ替えて直しました…" : "…the cause was a missed token refresh. The auth error came from checking expiry before refreshing; swapping the order in auth.go fixed it…" },
      { session: "swnd7qa", display: ja ? "決済画面の改修" : "Checkout rework", kind: "claude", repo: "webshop", idx: 398, role: "user", ts: ago(4), score: 3.1,
        snippet: ja ? "ログイン直後に認証エラーが出る。前にも同じことがあった気がする" : "Getting an auth error right after login. I think this happened before" },
      { session: "sk4rq2f", display: ja ? "API クライアントの整理" : "API client cleanup", kind: "codex", repo: "webshop", idx: 57, role: "assistant", ts: ago(30), score: 2.4,
        snippet: ja ? "認証ヘッダーの付け忘れを防ぐため、クライアント生成時に必ず interceptor を登録するようにしました。" : "To stop requests going out without the auth header, the client now always registers the interceptor when it is built." },
      { session: "sold001", display: ja ? "セッション切れの調査" : "Session expiry investigation", kind: "opencode", repo: "webshop", archived: true, idx: 12, role: "assistant", ts: ago(24 * 40), score: 1.2,
        snippet: ja ? "認証エラーの再現手順: 1. 24 時間放置 2. 画面を再読み込み 3. 401 が返る" : "Steps to reproduce the auth error: 1. leave it 24 hours 2. reload 3. a 401 comes back" },
    ],
    indexing: true,
    indexed: 41,
    total: 44,
  };
}

// Agent Fleet's own memory (ADR 0108), for the "memory" scene: memories every agent kind shares,
// written by sessions of several kinds and one by the member, in the user scope and two projects.
// MemoryListed / MemoryBody / MemoryChange in console/src/features/settings/memory/memoryTypes.ts.
const MEM_PROJECTS = {
  webshop: { id: "p-webshop", root: "/home/dev/repos/webshop", vcs: "git", display: "webshop", remote: "github.com/acme/webshop" },
  payments: { id: "p-payments", root: "/home/dev/repos/payments-api", vcs: "git", display: "payments-api", remote: "bitbucket.org/acme/payments-api" },
};
function memoryRows(locale) {
  const ago = (h) => new Date(Date.now() - h * 3600e3).toISOString().replace(/\.\d+Z$/, "Z");
  const m = (name, scope, project, type, ja, en, h, kind, session, uses, pinned = false, body = ["", ""]) => ({
    name, scope, ...(project ? { project: MEM_PROJECTS[project] } : {}), type,
    description: L(locale, ja, en), updated: ago(h), pinned, uses, revision: 1 + (uses % 4),
    authorKind: kind, authorSession: session, body: L(locale, body[0], body[1]), created: ago(h + 48),
  });
  return [
    m("checkout-tests-need-payment-mock", "project", "webshop", "feedback",
      "決済のテストは決済モックを起動してから流す", "Start the payment mock before running the checkout tests",
      3, "claude", "sk4rq2f", 14, true, [
        "決済まわりのテストは `make mock-pay` でモックを起動してから `npm test -- checkout` を流す。\n\nモック無しだと 30 秒のタイムアウトで全件赤になり、テストが壊れたように見える（実測: 42 件中 42 件）。\n\nCI は `services:` でモックを立てているので、ローカルだけの手順。",
        "Run `make mock-pay` before `npm test -- checkout`.\n\nWithout the mock every checkout test fails on a 30 s timeout, which looks like a broken suite (measured: 42 of 42 red).\n\nCI starts the mock as a service, so this is a local step only.",
      ]),
    m("release-branch-naming", "project", "webshop", "project",
      "リリースブランチは release/<年>.<週> で切る", "Release branches are release/<year>.<week>",
      26, "codex", "sc9lm3d", 6),
    m("refund-api-is-idempotent", "project", "payments", "project",
      "返金 API は Idempotency-Key 必須。再送で二重返金しない", "The refund API needs an Idempotency-Key; a retry never refunds twice",
      50, "copilot", "sq3hn7v", 9),
    m("ledger-migrations-review", "project", "payments", "feedback",
      "台帳のマイグレーションは必ず別セッションにレビューさせる", "Ledger migrations always get a review from another session",
      74, "member", "", 4),
    m("prefers-small-prs", "user", null, "user",
      "PR は 400 行以内に分けると喜ばれる", "Keep pull requests under about 400 lines",
      100, "opencode", "so5nw6k", 21, true),
    m("answer-in-japanese", "user", null, "user",
      "説明は日本語、コミットとコメントは英語", "Explanations in Japanese, commits and comments in English",
      200, "member", "", 33),
  ];
}
export function memoryList(locale) {
  return { entries: memoryRows(locale).map(({ body, created, ...row }) => row), withheld: 0 };
}
export function memoryRead(locale, name) {
  const row = memoryRows(locale).find((r) => r.name === name);
  return row ? { ...row, kinds: ["claude", "codex", "copilot", "opencode"] } : { error: { code: "not_found" } };
}
export function memoryChanges(locale, limit) {
  const rows = memoryRows(locale).sort((a, b) => b.updated.localeCompare(a.updated));
  const changes = rows.map((r, i) => ({
    commit: (i + 1).toString(16).padStart(2, "0") + "c4e9a1b7d3f2",
    at: r.updated, op: i % 3 === 1 ? "update" : "save", scope: r.scope,
    ...(r.project ? { project: r.project } : {}), name: r.name,
    authorKind: r.authorKind, authorSession: r.authorSession,
    latest: true, live: true, revertible: true,
  }));
  return { changes: changes.slice(0, limit || changes.length) };
}

// Memory snapshots, for the user guide's snapshots page (SHOT_MEMIO_GUIDE): the claude and codex
// roots, a history with one snapshot of each trigger a reader meets, and the diff of the newest.
// RootsPayload / Snapshot in console/src/features/settings/memory/memoryTypes.ts.
export function memioRoots() {
  const ago = (h) => new Date(Date.now() - h * 3600e3).toISOString().replace(/\.\d+Z$/, "Z");
  return {
    roots: [
      { kind: "claude", label: "Claude Code", scopes: true, files: 14, bytes: 23 * 1024, modified: ago(2), projects: [
        { slug: "-home-dev-repos-webshop", display: "webshop" },
        { slug: "-home-dev-repos-payments-api", display: "payments-api" },
      ] },
      { kind: "codex", label: "Codex", scopes: false, files: 3, bytes: 6 * 1024, modified: ago(30), projects: [], toggleable: true, enabled: true },
    ],
    auto: true,
    autoLocked: false,
    lastSnapshot: ago(2),
  };
}
export function memioSnapshots() {
  const ago = (h) => new Date(Date.now() - h * 3600e3).toISOString().replace(/\.\d+Z$/, "Z");
  const web = { slug: "-home-dev-repos-webshop", display: "webshop" };
  const pay = { slug: "-home-dev-repos-payments-api", display: "payments-api" };
  const s = (n, h, trigger, kinds, projects, files) => {
    const rev = n.toString(16).padStart(2, "0") + "7d3e9b41c6a2f0e85d1c";
    return { rev, short: rev.slice(0, 7), at: ago(h), subject: trigger, trigger, kinds, projects, files };
  };
  return {
    snapshots: [
      s(9, 2, "auto", ["claude"], [web], 9),
      s(8, 5, "agent-memory", ["af"], [], 1),
      s(7, 6, "agent-memory", ["af"], [], 1),
      s(6, 20, "manual", ["claude", "codex"], [web, pay], 17),
      s(5, 26, "pre-export", ["claude"], [pay], 5),
      s(4, 30, "auto", ["codex"], [], 3),
      s(3, 49, "restore", ["claude"], [web], 9),
      s(2, 49, "pre-restore", ["claude"], [web], 9),
      s(1, 72, "auto", ["claude"], [web, pay], 14),
    ],
  };
}
export function memioDiff(locale) {
  const ja = locale === "ja";
  return {
    diff: [
      "diff --git a/claude/-home-dev-repos-webshop/checkout-tests.md b/claude/-home-dev-repos-webshop/checkout-tests.md",
      "--- a/claude/-home-dev-repos-webshop/checkout-tests.md",
      "+++ b/claude/-home-dev-repos-webshop/checkout-tests.md",
      "@@ -3,4 +3,5 @@",
      ja ? " 決済まわりのテストは、先にモックを起動してから流す。" : " Start the payment mock before running the checkout tests.",
      "-make mock-pay && npm test",
      "+make mock-pay && npm test -- checkout",
      ja ? "+モックがないと 30 秒のタイムアウトで全件失敗する。" : "+Without the mock every test fails on a 30 s timeout.",
      "",
    ].join("\n"),
  };
}

// The user guide's memory pages (SHOT_MEMORY_GUIDE): one webshop project and the user scope, with
// bodies, a change log whose diffs agree with the bodies, the tidy-up's status and proposals, and a
// lint report. The same memories run through every scene so the pages tell one story. Shapes:
// memoryTypes.ts (MemoryListed / MemoryBody / MemoryChange / ChangeDiff / LintReport / ConsolStatus
// / ConsolProposalView).
const MG_AGO = (h) => new Date(Date.now() - h * 3600e3).toISOString().replace(/\.\d+Z$/, "Z");
const MG_WEBSHOP = MEM_PROJECTS.webshop;
function memoryGuideRows(locale) {
  const m = (name, project, type, kind, session, h, uses, revision, pinned, desc, body) => ({
    name, scope: project ? "project" : "user", ...(project ? { project: MG_WEBSHOP } : {}), type,
    description: L(locale, desc[0], desc[1]), updated: MG_AGO(h), pinned, uses, revision,
    authorKind: kind, authorSession: session, body: L(locale, body[0], body[1]), created: MG_AGO(h + 160),
  });
  return [
    m("checkout-tests-need-payment-mock", true, "feedback", "claude", "sk4rq2f", 2, 14, 3, true,
      ["決済のテストは決済モックを起動してから流す", "Start the payment mock before running the checkout tests"],
      [
        "決済まわりのテストは `make mock-pay` でモックを起動してから `npm test -- checkout` を流す。\n\nモック無しだと 30 秒のタイムアウトで全件赤になり、テストが壊れたように見える（実測: 42 件中 42 件）。\n\nモックの設定は `scripts/mock-pay.sh` にある。CI は `services:` でモックを立てているので、ローカルだけの手順。",
        "Run `make mock-pay` before `npm test -- checkout`.\n\nWithout the mock every checkout test fails on a 30 s timeout, which looks like a broken suite (measured: 42 of 42 red).\n\nThe mock's settings live in `scripts/mock-pay.sh`. CI starts the mock as a service, so this is a local step only.",
      ]),
    m("staging-deploy-steps", true, "project", "copilot", "sq3hn7v", 7, 5, 1, false,
      ["ステージングへのデプロイ手順と確認ポイント", "How to deploy to staging and what to check"],
      ["`make deploy-staging` のあと、`/healthz` が 200 を返すまで待つ。\n\n戻すときは [[deploy-rollback]] を参照。", "After `make deploy-staging`, wait until `/healthz` answers 200.\n\nTo roll back, see [[deploy-rollback]]."]),
    m("release-branch-naming", true, "project", "codex", "sc9lm3d", 30, 6, 2, false,
      ["リリースブランチは release/<年>.<週> で切る", "Release branches are release/<year>.<week>"],
      ["リリースブランチは develop branch から `release/<年>.<週>` の名前で切る（例: `release/2026.45`）。\n\nタグは `v<年>.<週>.<連番>`。", "Cut release branches from the develop branch as `release/<year>.<week>` (e.g. `release/2026.45`).\n\nTags are `v<year>.<week>.<n>`."]),
    m("cart-session-cookie", true, "project", "kiro", "sk7mt2x", 54, 3, 1, false,
      ["カートは cart session v1 の Cookie で保持する", "The cart is kept in the cart session v1 cookie"],
      ["カートの中身は cart session v1 の Cookie（`cart_sid`）で保持する。有効期限は 7 日。", "The cart lives in the cart session v1 cookie (`cart_sid`), valid for 7 days."]),
    m("prefers-small-prs", false, "user", "opencode", "so5nw6k", 80, 21, 1, false,
      ["PR は 400 行以内に分けると喜ばれる", "Keep pull requests under about 400 lines"],
      ["PR は 400 行以内に分ける。超えそうなら、先にリファクタリングだけの PR を出す。", "Keep pull requests under about 400 lines. If one grows past that, send the refactoring first as its own PR."]),
    m("answer-in-japanese", false, "user", "member", "", 120, 33, 1, false,
      ["説明は日本語、コミットとコメントは英語", "Explanations in Japanese, commits and comments in English"],
      ["説明やレポートは日本語で書く。コミットメッセージとコードのコメントは英語。", "Write explanations and reports in Japanese; commit messages and code comments in English."]),
  ];
}
export function memoryGuideList(locale) {
  return { entries: memoryGuideRows(locale).map(({ body, created, ...row }) => row), withheld: 0 };
}
export function memoryGuideRead(locale, name) {
  const row = memoryGuideRows(locale).find((r) => r.name === name);
  return row ? { ...row, kinds: ["claude", "codex", "copilot", "kiro", "opencode"] } : { error: { code: "not_found" } };
}
// Newest first. Only a memory's newest change is `latest`; the member's own edit is one of them.
function memoryGuideChangeRows(locale) {
  const rows = memoryGuideRows(locale);
  const at = (name) => rows.find((r) => r.name === name);
  const c = (n, h, op, name, kind, session, latest) => {
    const r = at(name);
    return {
      commit: `${n}e4c9a1b7d3f2a8`, at: MG_AGO(h), op, scope: r.scope, ...(r.project ? { project: r.project } : {}),
      name, authorKind: kind, authorSession: session, latest, live: true, revertible: true,
    };
  };
  return [
    c("a1", 2, "update", "checkout-tests-need-payment-mock", "claude", "sk4rq2f", true),
    c("a2", 7, "create", "staging-deploy-steps", "copilot", "sq3hn7v", true),
    c("a3", 20, "pin", "checkout-tests-need-payment-mock", "member", "", false),
    c("a4", 30, "update", "release-branch-naming", "codex", "sc9lm3d", true),
    c("a5", 54, "create", "cart-session-cookie", "kiro", "sk7mt2x", true),
    c("a6", 80, "create", "prefers-small-prs", "opencode", "so5nw6k", true),
    c("a7", 120, "create", "answer-in-japanese", "member", "", true),
  ];
}
export function memoryGuideChanges(locale, limit) {
  const rows = memoryGuideChangeRows(locale);
  return { changes: rows.slice(0, limit || rows.length) };
}
// The selected change's diff, as `git diff` prints it for the memory's file (agentMemRender's
// front matter, then the body).
export function memoryGuideDiff(locale, commit) {
  const ch = memoryGuideChangeRows(locale).find((c) => c.commit === commit);
  if (!ch) return { diff: "" };
  const path = ch.scope === "user" ? `af/user/${ch.name}.md` : `af/projects/${ch.project.id}/${ch.name}.md`;
  if (ch.commit.startsWith("a1")) {
    const [oldLine, newLine] = L(locale,
      ["モック無しだと 30 秒のタイムアウトで全件赤になる。", "モック無しだと 30 秒のタイムアウトで全件赤になり、テストが壊れたように見える（実測: 42 件中 42 件）。"],
      ["Without the mock every checkout test fails on a 30 s timeout.", "Without the mock every checkout test fails on a 30 s timeout, which looks like a broken suite (measured: 42 of 42 red)."]);
    const first = L(locale, "決済まわりのテストは `make mock-pay` でモックを起動してから `npm test -- checkout` を流す。", "Run `make mock-pay` before `npm test -- checkout`.");
    return {
      diff: [
        `diff --git a/${path} b/${path}`, "index 3b1f2c4..9d8e7a6 100644", `--- a/${path}`, `+++ b/${path}`,
        "@@ -5,13 +5,13 @@ type: \"feedback\"",
        ` kinds: ["claude", "codex", "copilot", "kiro", "opencode"]`,
        "-revision: 2", "+revision: 3",
        ` author_kind: "claude"`, ` author_session: "sk4rq2f"`,
        ` created: "${MG_AGO(162)}"`,
        `-updated: "${MG_AGO(26)}"`, `+updated: "${MG_AGO(2)}"`,
        " pinned: true", " ---", ` ${first}`, " ",
        `-${oldLine}`, `+${newLine}`, "",
      ].join("\n"),
    };
  }
  const r = memoryGuideRows(locale).find((x) => x.name === ch.name);
  const body = r.body.split("\n").map((l) => "+" + l);
  const file = ["---", `name: "${r.name}"`, `description: "${r.description}"`, `type: "${r.type}"`, "revision: 1", `author_kind: "${r.authorKind}"`, "---"];
  return { diff: [`diff --git a/${path} b/${path}`, "new file mode 100644", "--- /dev/null", `+++ b/${path}`, `@@ -0,0 +1,${file.length + body.length} @@`, ...file.map((l) => "+" + l), ...body, ""].join("\n") };
}
export function memoryGuideProjects(locale) {
  return { projects: [{ project: MG_WEBSHOP, count: 4, orphaned: false, live: true }] };
}
export function memoryGuideLintTerms(locale) {
  return { terms: ["develop branch", "legacy checkout"], rejected: [] };
}
// The webshop project's report: four findings of four checks, read at the default branch.
export function memoryGuideLint(locale, scope) {
  if (scope !== "project") {
    return { scope: "user", terms: 2, report: { checked: 2, findings: [], counts: {} } };
  }
  return {
    scope: "project", project: MG_WEBSHOP, ref: "origin/main", commit: "4f2a9c1", terms: 2,
    report: {
      checked: 4,
      findings: [
        { memory: "staging-deploy-steps", check: "broken-link", subject: "deploy-rollback", line: 3 },
        { memory: "checkout-tests-need-payment-mock", check: "missing-path", subject: "scripts/mock-pay.sh", line: 5 },
        { memory: "release-branch-naming", check: "retired-term", subject: "develop branch", line: 1 },
        { memory: "staging-deploy-steps", check: "oversize", subject: "5312" },
      ],
      counts: { "broken-link": 1, "missing-path": 1, "retired-term": 1, oversize: 1 },
      proposals: [
        { term: "cart session v1", kind: "superseded-adr", evidence: "ADR 12: Status: Superseded by ADR 31", memories: ["cart-session-cookie"] },
      ],
    },
    // One memory superseded by a repository document whose file was renamed since.
    documents: {
      checked: 2,
      findings: [
        {
          memory: "release-branch-naming", revision: 2, problem: "renamed", path: "docs/release-process.md", headingFound: true,
          commit: "9d3e7a1c5b20",
          target: { repo: "github.com/example/webshop", path: "docs/releases.md", heading: "Branch naming", commit: "4f2a9c1e8b37" },
        },
      ],
    },
  };
}
// The tidy-up ran 5 hours ago (one a day, after 15 idle minutes), queued two proposals and left one
// topic waiting because it does not fit one run.
export function memoryGuideConsolStatus(locale) {
  return {
    enabled: true,
    config: { idleAfter: "15m0s", minInterval: "24h0m0s", proposalTTL: "336h0m0s", tokenBudget: 200000 },
    lastRun: { id: "run-7c2", started: MG_AGO(5.1), finished: MG_AGO(5), status: "ok", ripe: 3, queued: ["t-release", "t-errors", "t-cart"], delayed: [] },
    trigger: { lastRun: MG_AGO(5) },
    counts: { pending: 3, approved: 4, rejected: 1 },
    waiting: [{ topic: "t-staging", scope: "project", memory: "staging-deploy-steps", cause: "too-large", estimate: 48000 }],
  };
}
function memoryGuideProposalViews(locale) {
  const rows = memoryGuideRows(locale);
  const release = rows.find((r) => r.name === "release-branch-naming");
  const [before, after] = L(locale,
    ["リリースブランチは develop branch から `release/<年>.<週>` の名前で切る（例: `release/2026.45`）。", "リリースブランチは `main` から `release/<年>.<週>` の名前で切る（例: `release/2026.45`）。"],
    ["Cut release branches from the develop branch as `release/<year>.<week>` (e.g. `release/2026.45`).", "Cut release branches from `main` as `release/<year>.<week>` (e.g. `release/2026.45`)."]);
  const tags = release.body.split("\n").slice(1);
  const p = (id, h, memory, items, evidence, extra = {}) => ({
    id, topicId: "t-" + id, scope: "project", projectId: MG_WEBSHOP.id, memory, status: "pending",
    created: MG_AGO(h), expires: MG_AGO(h - 336), items, observationIds: evidence.map((e) => e.id), evidence, ...extra,
  });
  const patch = { op: "patch", name: "release-branch-naming", revision: 2,
    reason: L(locale, "develop ブランチは廃止され、リリースは main から切っている", "The develop branch was retired; releases are cut from main"),
    edits: [{ old: before, new: after }] };
  const create = { op: "create", name: "api-error-format", type: "project",
    description: L(locale, "API のエラー応答は { error: { code, message } } の形", "API errors answer { error: { code, message } }"),
    reason: L(locale, "3 つのセッションが同じことを別々に書き留めていた", "Three sessions noted the same thing separately"),
    body: L(locale, "API のエラー応答は常に `{ \"error\": { \"code\": \"…\", \"message\": \"…\" } }`。`code` は英小文字とアンダースコア。", "API errors always answer `{ \"error\": { \"code\": \"…\", \"message\": \"…\" } }`. `code` is lower-case with underscores.") };
  const retire = { op: "retire", name: "cart-session-cookie", revision: 1,
    reason: L(locale, "ADR 31 でカートはサーバー側の保存に移った", "ADR 31 moved the cart to server-side storage") };
  return [
    {
      ...p("pr-release", 5, "release-branch-naming", [patch], [
        { id: "ob1", source: "feedback", memory: "release-branch-naming", rule: "stale", note: L(locale, "develop ブランチはもう無い。release は main から切った（codex · sc9lm3d）", "There is no develop branch any more; the release was cut from main (codex · sc9lm3d)") },
        { id: "ob2", source: "lint", memory: "release-branch-naming", rule: "retired-term", note: L(locale, "廃止した用語「develop branch」を使っている", "Uses the retired term \"develop branch\"") },
      ], { targetRevisions: { "release-branch-naming": 2 } }),
      itemViews: [{ ...patch, diff: [`-${before}`, `+${after}`, ...tags.map((l) => " " + l)].join("\n") }],
    },
    {
      ...p("pr-errors", 5, "checkout-tests-need-payment-mock", [create], [
        { id: "ob3", source: "feedback", memory: "checkout-tests-need-payment-mock", rule: "wrong", note: L(locale, "エラー形式の説明が決済テストのメモに混ざっている", "The error format is explained inside the checkout-test note") },
      ]),
      itemViews: [{ ...create }],
    },
    {
      ...p("pr-cart", 5, "cart-session-cookie", [retire], [
        { id: "ob4", source: "lint", memory: "cart-session-cookie", rule: "retired-term", note: L(locale, "提案された廃止用語「cart session v1」を使っている", "Uses the proposed retired term \"cart session v1\"") },
      ], { targetRevisions: { "cart-session-cookie": 1 } }),
      itemViews: [{ ...retire, retire: { indexLine: "cart-session-cookie — " + rows.find((r) => r.name === "cart-session-cookie").description, stubReason: retire.reason }, diff: rows.find((r) => r.name === "cart-session-cookie").body.split("\n").map((l) => "-" + l).join("\n") }],
    },
  ];
}
export function memoryGuideProposals(locale) {
  return { proposals: memoryGuideProposalViews(locale).map(({ itemViews, ...p }) => p) };
}
export function memoryGuideProposal(locale, id) {
  return memoryGuideProposalViews(locale).find((p) => p.id === id) ?? { error: { code: "not_found" } };
}

// Moving a session to another agent (ADR 0115), for the "move" scene: the preview the dialog reads
// for the Claude session in the webshop worktree. Uncommitted work and a queued follow-up travel
// with it. MovePreview in console/src/features/sessions/move.ts.
export function movePreview(locale, name) {
  return {
    source: name,
    kind: "claude",
    state: "idle",
    targets: [
      { kind: "codex", eligible: true },
      { kind: "copilot", eligible: true },
      { kind: "opencode", eligible: true },
      { kind: "kiro", eligible: true },
      { kind: "claude", eligible: true },
      { kind: "cursor", eligible: false, reason: "not_measured" },
      { kind: "shell", eligible: false, reason: "not_an_agent" },
    ],
    git: {
      available: true,
      dirty: true,
      status: " M src/checkout/validate.ts\n M src/checkout/validate.test.ts\n?? src/checkout/errors.ts",
      diffStat: " src/checkout/validate.test.ts | 34 ++++++++++\n src/checkout/validate.ts      | 18 ++++--\n 2 files changed, 47 insertions(+), 5 deletions(-)",
      ahead: "5c1b9f4 " + L(locale, "合計 0 円の注文を弾く", "Reject orders whose total is zero"),
    },
    queued: [{ text: L(locale, "エラー文言はデザインのメモに合わせて", "Match the error wording to the design note"), origin: "memo" }],
    sizeBytes: 48213,
  };
}

// ---- user guide: images (SHOT_GALLERY, SHOT_IMAGE_SETTINGS) ---------------------------------
// The image-generation pane's output folder as the gallery lists it (GET fs/tree with mtime, and
// a subfolder card's cover and count). The pictures are the stub's colour swatches.
export function galleryTree(p) {
  const now = Math.floor(Date.now() / 1000);
  const root = ".cache/agent-fleet/generated/console";
  if (p === root) {
    const pics = Array.from({ length: 11 }, (_, i) => ({
      name: `image-17579${String(40 - i).padStart(2, "0")}00-1.png`,
      type: "file",
      size: 1_150_000 + i * 7_300,
      mtime: now - 60 * (3 + i * 7),
    }));
    return {
      path: p,
      entries: [
        { name: "trial", type: "dir", mtime: now - 120, images: 6, preview: [{ name: "image-1757939000-1.png", mtime: now - 120 }] },
        ...pics,
      ],
    };
  }
  return null;
}

// The status a current Agent sends, for the Image generation page's provider order: the deployment's engine
// row marked as such, then the two CLI routes.
export function imagegenStatusLive(locale) {
  const st = imagegenStatus(locale);
  // The Image generation page draws its provider order only from a policy-filtered answer
  // (orderFiltered), so the fixture carries the order and the declared rows' kinds.
  return {
    ...st,
    order: ["comfy", "agy", "codex"],
    orderFiltered: true,
    orderKinds: { comfy: "comfy" },
    providers: [
      ...st.providers.map((p) => ({ ...p, kind: "comfy", fleet: true })),
      { id: "codex", kind: "codex", fleet: false, models: [] },
      { id: "agy", kind: "agy", fleet: false, models: [] },
    ],
  };
}

// ---- user guide: the workspace pages (SHOT_WS_GUIDE in server.mjs) ----
// A member's own EC2 box, measured while it runs: the machine tab's first group.
const GIB = 1024 ** 3;
export function wsGuideMachine() {
  return {
    runtime: "ecs-ec2",
    running: true,
    measured: {
      arch: "arm64",
      vcpu: 4,
      mem_max: 14.5 * GIB,
      mem_total: 16 * GIB,
      disk_total: 100 * GIB,
      instance_type: "m7g.xlarge",
    },
    declared: { instance_type: "m7g.xlarge", arch: "arm64", vcpu: 4, slot_mem_mib: 16384, home_gib: 100, dedicated: true },
  };
}

// Node.js 22 and Temurin 21 installed and in use; Temurin 21 has a newer patch out, so the
// Java row shows its update button.
export function wsGuideToolchains() {
  return {
    timezone: "Asia/Tokyo",
    tz_options: ["Asia/Tokyo", "UTC", "America/Los_Angeles", "Europe/London"],
    node: "22",
    node_options: ["system", "20", "22", "24"],
    node_installed: ["22"],
    node_versions: { 22: "v22.23.4" },
    go: "system",
    go_options: ["system"],
    java: "21",
    java_available: ["17", "21", "25", "corretto-17", "corretto-21"],
    java_installed: ["21"],
    java_versions: { 21: "21.0.11+10" },
  };
}

export function wsGuideLatest(kind, major) {
  if (kind === "jdk" && major === "21") return { major, current: "21.0.11+10", latest: "21.0.12+7", update_available: true };
  if (kind === "node" && major === "22") return { major, current: "v22.23.4", latest: "v22.23.4", update_available: false };
  return {};
}

// Postgres running with one working copy's database and one named database; MySQL never started.
export function wsGuideDatabases() {
  const sock = "/home/dev/.local/state/af-db/run/postgres-17";
  const pg = (name) => ({
    urlSocket: `postgres://postgres:demo-pass@/${name}?host=${sock}&port=5432&sslmode=disable`,
    urlTcp: `postgres://postgres:demo-pass@127.0.0.1:5432/${name}?sslmode=disable`,
  });
  return {
    engines: [
      {
        engine: "postgres",
        major: "17",
        installed: true,
        state: "running",
        version: "17.6",
        rssBytes: 47_000_000,
        port: 5432,
        datadir: "/home/dev/.local/state/af-db/postgres-17/data",
        autostart: false,
        databases: [
          { name: "af_webshop_3f9a1c", dir: "/home/dev/repos/webshop", ...pg("af_webshop_3f9a1c") },
          { name: "scratch", dir: "", ...pg("scratch") },
        ],
        lastUsedAt: "2026-11-08T09:12:00Z",
        lastError: "",
      },
      {
        engine: "mysql",
        major: "8.4",
        installed: false,
        state: "absent",
        version: "",
        rssBytes: 0,
        port: 0,
        datadir: "",
        autostart: false,
        databases: [],
        lastUsedAt: "",
        lastError: "",
      },
    ],
  };
}

// ---- user guide: code pages (SHOT_CODE_GUIDE) ------------------------------------------------
// GET /api/internal-git/repos — console/src/features/settings/workspace/InternalReposTab.tsx.
// The second one was created by someone else, so its rename / delete buttons are hidden.
export function codeGuideInternalRepos() {
  return [
    { name: "prototype-ui", clone_url: "https://fleet.example.com/git/demo/prototype-ui.git", default_branch: "main", created_at: ago(60 * 24 * 3), can_manage: true },
    { name: "shared-scripts", clone_url: "https://fleet.example.com/git/demo/shared-scripts.git", default_branch: "main", created_at: ago(60 * 24 * 20), can_manage: false },
  ];
}

// GET /api/connections/git/{host}/repos — console/src/features/repos/RepoPicker.tsx RepoItem.
export function codeGuideRemoteRepos() {
  return [
    { full_name: "acme/payments-api", clone_url: "https://bitbucket.org/acme/payments-api.git", private: true, updated_at: ago(40) },
    { full_name: "acme/mobile-app", clone_url: "https://bitbucket.org/acme/mobile-app.git", private: true, updated_at: ago(60 * 5) },
    { full_name: "acme/docs-site", clone_url: "https://bitbucket.org/acme/docs-site.git", private: false, updated_at: ago(60 * 24 * 2) },
  ];
}

// GET /api/connections/git/{host}/branches?repo=… — the Branch objects BranchList renders.
export function codeGuideBranches() {
  return {
    default: "main",
    branches: [
      { name: "main", default: true },
      { name: "develop" },
      { name: "feature/refund-api" },
    ],
  };
}

// ---- user guide: the agent pages (SHOT_AGENTS_GUIDE in server.mjs) ----
// The Claude card's behavior toggles, in the shape GET api/claude/settings answers.
export function agentsGuideClaudeSettings() {
  return {
    remoteControlAtStartup: false,
    agentPushNotifEnabled: true,
    idleCompaction: true,
    rtk_available: true,
    rtk_enabled: true,
  };
}

// Settings › Agent instructions: a short body and one row per agent kind, with Cursor unsupported
// and lcpp taking it through the system prompt. Paths are where each kind's driver writes them.
export function agentsGuideUserNotes(locale) {
  const ja = locale === "ja";
  const text = ja
    ? "報告は日本語で、結論から書いてください。\n破壊的な操作（force push・削除）の前は、必ず確認してください。\nテストを足したら、実行した結果も報告に入れてください。\n"
    : "Report in English, conclusion first.\nAlways confirm before anything destructive (force push, deletion).\nWhen you add tests, include the run's result in your report.\n";
  const bytes = new TextEncoder().encode(text).byteLength;
  const row = (kind, delivery, path) => ({ kind, supported: true, delivery, path, on: true, applied: true });
  return {
    text,
    bytes,
    max_bytes: 8192,
    enabled: true,
    path: "/home/dev/.config/agent-fleet/user-notes.md",
    fleet_bytes: 9100,
    targets: [
      row("claude", "file", "/var/lib/af/claude/CLAUDE.md"),
      row("codex", "compose", "/home/dev/.codex/AGENTS.md"),
      { kind: "cursor", supported: false, reason: "no_user_scope", on: false, applied: false },
      row("agy", "compose", "/home/dev/.gemini/AGENTS.md"),
      row("copilot", "file", "/home/dev/.copilot/instructions/agent-fleet-user.instructions.md"),
      row("kiro", "file", "/home/dev/.kiro/steering/agent-fleet-user.md"),
      row("opencode", "compose", "/home/dev/.config/opencode/AGENTS.md"),
      { kind: "lcpp", supported: true, delivery: "prompt", on: true, applied: true },
      row("muse", "compose", "/home/dev/.config/muse/AGENTS.md"),
    ],
  };
}

// The fleet pages of the user guide (SHOT_FLEET_GUIDE). Served only to a run that asks, so every
// other scene keeps the switches off, the switcher on "All" and the plain operator thread.
export function fleetGuidePrefs(locale) {
  const ja = locale === "ja";
  return {
    peerMessaging: true,
    sessionFleetSpawn: true,
    prFeedback: true,
    workingSets: [
      { id: "wq7k2mf", name: ja ? "決済の改修" : "Checkout rework", repos: ["webshop", "payments-api"], convs: [], sessions: [], schedules: [] },
      { id: "wp3n8xd", name: ja ? "インフラ整備" : "Infra upkeep", repos: ["platform-infra"], convs: [], sessions: [], schedules: [] },
    ],
  };
}

// The operator thread with a session report and the operator's follow-up under it.
export function fleetGuideConversation(locale, id) {
  const ja = locale === "ja";
  const base = conversation(locale, id);
  const ms = (min) => NOW.getTime() - min * 60_000;
  return {
    ...base,
    messages: [
      {
        role: "user",
        content: ja
          ? "webshop で worktree セッションを起こして、チェックアウトの入力検証を直させて。"
          : "Start a worktree session on webshop and have it fix the checkout input validation.",
        ts: ms(52),
      },
      {
        role: "assistant",
        agent: base.agent,
        model: base.model,
        content: ja
          ? "`webshop` に worktree セッション（claude）を起こし、入力検証の修正を最初のタスクとして渡しました。終わったら報告が届きます。"
          : "Started a worktree session (claude) on `webshop` with the input-validation fix as its first task. Its report will arrive here when it is done.",
        ts: ms(51),
      },
      {
        role: "report",
        session: "sk4rq2f",
        report_kind: "answer",
        notice_key: "chat.report.answer_ready",
        notice_args: { display: ja ? "チェックアウトの入力検証" : "Checkout input validation", name: "sk4rq2f" },
        content: "",
        ts: ms(9),
      },
      {
        role: "assistant",
        agent: base.agent,
        model: base.model,
        content: ja
          ? "出力を確認しました。郵便番号と電話番号の検証を追加し、テスト 12 件が通っています。ブランチ `checkout-validation` に push 済みです。レビューに回しますか？"
          : "I read its output: postcode and phone validation added, 12 tests passing, pushed to `checkout-validation`. Shall I send it for review?",
        ts: ms(8),
      },
    ],
  };
}

// The weekday review with a report going to the conversation and the notification centre, and the
// session stopped once the run is done, so the detail dialog shows those fields.
export function fleetGuideSchedules(locale) {
  const [first, ...rest] = schedules(locale);
  return [{ ...first, report: true, deliver_to: ["operator", "notifications"], stop_after_run: true }, ...rest];
}

// ---- user guide: team pages (SHOT_TEAM_GUIDE in server.mjs) ----
// Teammates the share and hand-to-member dialogs offer. Invented addresses only.
export function teamGuideMembers() {
  return {
    members: [
      { userKey: "hanako-example-com", email: "hanako@example.com" },
      { userKey: "jiro-example-com", email: "jiro@example.com" },
    ],
  };
}

// The working copy as the hand-to-member dialog reads it: two commits not pushed yet, so the
// dialog shows the push gate and "Push, then send".
export function teamGuideHandoffContext() {
  return {
    context: {
      repo: "webshop",
      vcs: "git",
      branch: "fix/checkout-validation",
      remote: "origin",
      headSha: "3f9c2a1",
      ahead: 2,
      dirty: false,
      blocked: "unpushed_commits",
      pushRemote: "https://github.example.com/demo/webshop.git",
      pushCommits: 2,
    },
  };
}

// Settings › Limit board: this member shows bands to the whole tenant; two teammates publish.
export function teamGuideLimitMe() {
  const ago = (m) => new Date(Date.now() - m * 60e3).toISOString();
  return {
    enabled: true,
    audience: "tenant",
    level: "band",
    members: [],
    own: {
      kinds: [
        { kind: "claude", units: [
          { unit: "5h", status: "current", usedPct: 42, observedAt: ago(10), resetsAt: new Date(Date.now() + 3 * 3600e3).toISOString() },
          { unit: "weekly", status: "current", usedPct: 18, observedAt: ago(10) },
        ] },
        { kind: "codex", units: [{ unit: "5h", status: "reset_not_observed", observedAt: ago(320) }] },
      ],
    },
    publishes: [{ slug: "demo", name: "demo", audience: "tenant", level: "band" }],
  };
}

export function teamGuideLimitBoard() {
  const ago = (m) => new Date(Date.now() - m * 60e3).toISOString();
  return {
    enabled: true,
    next: "",
    members: [
      { userKey: "hanako-example-com", email: "hanako@example.com", kinds: [
        { kind: "claude", units: [{ unit: "5h", status: "current", band: "ge95", observedAt: ago(4) }, { unit: "weekly", status: "current", band: "lt80", observedAt: ago(4) }] },
      ] },
      { userKey: "jiro-example-com", email: "jiro@example.com", kinds: [
        { kind: "codex", units: [{ unit: "5h", status: "current", usedPct: 12, observedAt: ago(25) }] },
      ] },
      { userKey: "saburo-example-com", email: "saburo@example.com", kinds: [] },
    ],
  };
}
// ---- end team pages ----

// ---- settings at every width (SHOT_WIDE_SETTINGS in server.mjs, scripts/settings-widths) ----
// The rows that only go wrong when there is much to show: a segmented control with as many choices
// as a real catalogue gives it, the installed toolchains, and the subscription history.

// Eight efforts on Codex and six models on Muse Code: the most the settings still draw as segments
// (tooWideForSegments, AgentCardParts.tsx).
export function wideModels(kind) {
  const m = (id, label, efforts) => ({ id, label, efforts, defaultEffort: efforts[0] });
  if (kind === "codex") {
    const efforts = ["low", "medium", "high", "xhigh", "max", "ultra", "persistent"];
    return { models: [m("gpt-6.3-astra", "GPT-6.3-Astra", efforts), m("gpt-6.2-sol", "GPT-6.2-Sol", efforts.slice(0, 6)), m("gpt-6-luna", "GPT-6-Luna", efforts.slice(0, 5))] };
  }
  const efforts = ["minimal", "low", "medium", "high", "xhigh"];
  return { models: ["1.4", "1.3", "1.2", "1.1", "1.0"].map((v) => m(`muse-spark-${v}`, `Muse Spark ${v}`, efforts)) };
}

export function wideToolchainInstalls() {
  const gib = 1024 ** 3;
  return {
    java: [
      { major: "21", version: "21.0.11+10", source: "system", bytes: 0, in_use: true, removable: false },
      { major: "corretto-17", version: "17.0.19.10.1", source: "home", bytes: 0.33 * gib, in_use: false, removable: true },
    ],
    node: [
      { major: "22", version: "v22.23.4", source: "home", bytes: 0.21 * gib, in_use: true, removable: false, reason: "selected" },
      { major: "20", version: "v20.20.2", source: "home", bytes: 0.19 * gib, in_use: false, removable: true },
    ],
  };
}

export function wideToolVersions() {
  const bin = (version, path = "/usr/local/bin") => ({ path, version, raw: version });
  const tool = (name, title, v, over = {}) => ({ name, title, url: "https://example.com", pin: v, effective: bin(v), baked: bin(v), userLocal: null, overridden: false, ...over });
  return {
    checkedAt: new Date().toISOString(),
    tools: [
      tool("claude", "Claude Code", "2.1.210", { effective: bin("2.1.214", "/home/dev/.local/bin"), userLocal: bin("2.1.214"), overridden: true }),
      tool("codex", "Codex CLI", "0.160.0"),
      tool("cursor-agent", "Cursor CLI", "2026.12.18-3f2a91c", { baked: null }),
      tool("gh", "GitHub CLI", "2.90.0"),
    ],
  };
}

// Four weeks of one weekly and two days of one 5-hour window, for two accounts.
export function wideLimitHistory(kind) {
  const at = (h) => new Date(Date.now() - h * 3600e3).toISOString();
  const run = (from, to, usedPct, window, mins) => ({ windowId: window, windowReset: at(to - 2), resetApprox: false, windowMins: mins, usedPct, first: at(from), last: at(to), period: 1 });
  const week = (n, used) => run(n * 168 + 160, n * 168 + 20, used, `w${n}`, 10080);
  return {
    enabled: true, member: "demo", kind, now: at(0), from: at(28 * 24), to: at(0), truncated: false,
    accounts: [{ key: "aaaaaaaaaaaa", current: true, ordinal: 1 }, { key: "bbbbbbbbbbbb", current: false, ordinal: 2, nickname: "work" }],
    units: [
      { unit: "5h", forecast: { state: "none" }, series: [{ key: "aaaaaaaaaaaa", runs: [run(40, 37, 35, "a", 300), run(4, 1, 52, "b", 300)] }] },
      { unit: "weekly", forecast: { state: "none" }, series: [{ key: "aaaaaaaaaaaa", runs: [week(2, 61), week(1, 48), week(0, 30)] }, { key: "bbbbbbbbbbbb", runs: [week(3, 80)] }] },
    ],
  };
}
// ---- end settings at every width ----

// ---- user guide: chat pages (SHOT_CHATPAGES_GUIDE in server.mjs) ----
// The three builtins under their real ids (the Console names them from its catalogue) and one
// assistant the member made for translation, so the "+" picker shows both kinds.
export function chatPagesAssistants(locale) {
  const ja = locale === "ja";
  const b = (id, icon, tools) => ({ id, name: id, icon, builtin: true, agent: "claude", tools });
  return [
    b("af", "rocket", "af_read"),
    b("operator", "broadcast", "af_write"),
    b("sre", "pulse", "af_read"),
    {
      id: "u-translate",
      name: ja ? "リリースノート翻訳" : "Release-notes translator",
      icon: "globe",
      builtin: false,
      agent: "claude",
      model: "",
      description: ja ? "文章を渡してください。日本語↔英語を翻訳します。" : "Paste your text. I translate between Japanese and English.",
      persona: ja ? "あなたは技術文書の翻訳者です。訳文のみを返してください。" : "You are a technical translator. Reply with the translation only.",
      tools: "none",
    },
  ];
}

// A long conversation with the af assistant: its work plan filled in and the context gauge past
// 80 %, so the header shows the agent chip, the plan and the Compact button together.
export function chatPagesConversation(locale, id) {
  const ja = locale === "ja";
  const ms = (min) => NOW.getTime() - min * 60_000;
  return {
    id,
    slug: "a5r8c2w",
    agent: "claude",
    assistant_id: "af",
    title: ja ? "決済 API の設計相談" : "Payments API design",
    model: "claude-sonnet-5",
    created_at: ms(300),
    updated_at: ms(3),
    message_count: 46,
    tools: "af_read",
    context: { tokens: 166000, read: 150000, create: 12000, fresh: 4000, window: 200000, pct: 83, model: "claude-sonnet-5" },
    plan_updated_at: ms(20),
    plan: ja
      ? "## 制約\n- 公開 API の互換を崩さない（v1 の応答形は変えない）\n\n## 前提\n- 返金は冪等キーで重複を防ぐ方針に決定済み\n\n## これからやること\n- 冪等キーの保存期間を決める\n- エラー応答の一覧を作る"
      : "## Constraints\n- Keep the public API compatible (v1 response shapes stay)\n\n## Given\n- Refunds use an idempotency key against duplicates (decided)\n\n## Next up\n- Decide how long idempotency keys are kept\n- List the error responses",
    messages: [
      { role: "user", content: ja ? "冪等キーはどれくらい保存すればいい？" : "How long should we keep idempotency keys?", ts: ms(5) },
      {
        role: "assistant",
        agent: "claude",
        model: "claude-sonnet-5",
        content: ja
          ? "クライアントの再試行が届きうる期間より長くします。決済ゲートウェイの再試行が最大 24 時間なら、**48 時間**を目安にすると安全です。"
          : "Longer than any client retry can arrive. If the gateway retries for up to 24 hours, **48 hours** is a safe default.",
        ts: ms(3),
      },
    ],
  };
}

// The memo queue with notes in two repositories, two of them selected, so the selection bar and
// its Send button show.
export function chatPagesMemos(locale) {
  const ja = locale === "ja";
  const m = (id, repo, category, body, pos) => ({
    id, repo, category, kind: "text", body, refPath: "", position: pos, createdAt: ago(pos * 30 + 40), sentAt: "",
  });
  return [
    m("m1", "webshop", ja ? "決済" : "Checkout", ja ? "クーポン併用時の税計算を確認する" : "Check tax when coupons stack", 1),
    m("m2", "webshop", ja ? "決済" : "Checkout", ja ? "0 円注文のログを Sentry に出す" : "Log zero-total orders to Sentry", 2),
    m("m4", "webshop", "", ja ? "トップページの読み込みが遅い気がする" : "The top page feels slow to load", 3),
    m("m3", "payments-api", ja ? "返金" : "Refunds", ja ? "返金の冪等キーを再設計" : "Redesign the refund idempotency key", 4),
  ];
}

// ---- user guide: memo auto-run (SHOT_AUTORUN_GUIDE in server.mjs) ----
// One webshop category with auto-run settings: memos you wrote waiting to run, two a session
// added waiting for approval, and a sent one; plus the settings and a run history. Shapes follow
// console/src/types/memo.ts (Memo, MemoCategory, MemoQueue, MemoDelivery).
export function autorunMemos(locale) {
  const ja = locale === "ja";
  const cat = ja ? "決済" : "Checkout";
  const m = (id, body, pos, extra) => ({
    id, repo: "webshop", category: cat, kind: "text", body, refPath: "", position: pos,
    createdAt: ago(pos * 30 + 40), sentAt: "", ...extra,
  });
  const mine = { provenance: "member", state: "pending", contentHash: "h-mine" };
  const held = (hash) => ({ provenance: "workspace", producer: "cart-ui", state: "held", contentHash: hash });
  return [
    m("m1", ja ? "クーポン併用時の税計算を確認する" : "Check tax when coupons stack", 1, mine),
    m("m2", ja ? "0 円注文のログを Sentry に出す" : "Log zero-total orders to Sentry", 2, mine),
    m("m6", ja ? "0 円注文の経路に単体テストを足す" : "Add a unit test for the zero-total order path", 3, held("h-held-1")),
    m("m7", ja ? "クーポン計算の端数処理を直す" : "Fix the rounding in the coupon calculation", 4, held("h-held-2")),
    m("m5", ja ? "注文確認メールの件名を揃える" : "Align the order confirmation email subject", 5, {
      provenance: "member", state: "delivered", sentAt: ago(300), contentHash: "h-sent",
    }),
    { id: "m3", repo: "payments-api", category: ja ? "返金" : "Refunds", kind: "text", body: ja ? "返金の冪等キーを再設計" : "Redesign the refund idempotency key", refPath: "", position: 6, createdAt: ago(220), sentAt: "" },
  ];
}
export function autorunCategories(locale) {
  const ja = locale === "ja";
  return [
    { id: "k1", repo: "webshop", name: ja ? "決済" : "Checkout", position: 1, createdAt: ago(9000), queue: true },
    { id: "k2", repo: "payments-api", name: ja ? "返金" : "Refunds", position: 2, createdAt: ago(9000) },
  ];
}
// variant: "" the plain category; "waiting" outside its time window with the next start; "paused" after
// two failed runs; "norep" with a workspace whose Agent is too old to report.
export function autorunQueues(locale, variant = "") {
  const ja = locale === "ja";
  const q = autorunQueuesBase(ja);
  const row = q.queues[0];
  if (variant === "waiting") {
    // The next 22:00 in Asia/Tokyo (13:00 UTC) after now, the way the Control Plane's `until` is.
    const next = new Date(NOW);
    next.setUTCHours(13, 0, 0, 0);
    if (next <= NOW) next.setUTCDate(next.getUTCDate() + 1);
    row.waiting = { reason: "window_closed", until: next.toISOString() };
  } else if (variant === "paused") {
    row.paused = true;
    row.pausedAt = ago(50);
    row.pausedReason = "the first turns of the last two runs failed";
    row.waiting = { reason: "paused" };
  } else if (variant === "norep") {
    row.noReportAt = ago(90);
    row.waiting = { reason: "no_report" };
  }
  return q;
}
function autorunQueuesBase(ja) {
  return {
    tenantEnabled: true,
    queues: [
      {
        categoryId: "k1", repo: "webshop", category: ja ? "決済" : "Checkout",
        instruction: ja
          ? "メモに書かれた不具合を直し、テストを足してください。触ってよいのはこのリポジトリだけです。ブランチを push してプルリクエストを作り、マージはしないでください。"
          : "Fix the bug the memo describes and add a test. Touch this repository only. Push the branch and open a pull request, and do not merge.",
        agentKind: "claude", model: "", effort: "", route: "", spendCapUsd: 5, worktree: true, maxActive: 2, batch: 2,
        maxTaskHours: 12, openCron: "0 22 * * *", openMinutes: 240, tz: "Asia/Tokyo", openAfter: 0, maxFiresPerDay: 20,
        paused: false, pausedAt: "", pausedReason: "", draining: false, noReportAt: "", enabled: true, generation: 1,
        createdAt: ago(9000), updatedAt: ago(600),
      },
    ],
  };
}
export function autorunDeliveries() {
  const d = (id, state, outcome, session, n, minutesAgo, extra) => ({
    id, state, outcome, session, messageIds: Array.from({ length: n }, (_, i) => id + "-" + i),
    createdAt: ago(minutesAgo), sentAt: ago(minutesAgo - 1), closedAt: outcome ? ago(minutesAgo - 20) : "",
    heldBy: "", heldSession: "", heldSeenAt: "", overdue: false, overdueAt: "", auto: true, retire: "", firstTurn: null, ...extra,
  });
  return [
    d("d1", "open", "", "checkout-tax-1", 2, 35, { heldBy: "machine", heldSeenAt: ago(1), firstTurn: null }),
    d("d2", "closed", "clean", "checkout-log-zero", 1, 260, { retire: "confirmed", firstTurn: { outcome: "clean", ms: 412000, endedAt: ago(250) } }),
    d("d3", "closed", "clean", "checkout-email-subject", 1, 640, { auto: false, retire: "confirmed", firstTurn: { outcome: "clean", ms: 188000, endedAt: ago(630) } }),
  ];
}
// ---- end chat pages ----

// ---- user guide: outside-access and security pages (SHOT_OUTSIDE_GUIDE in server.mjs) ----
// Settings › MCP tokens and Connected apps: a write token for a laptop's Claude Code, a memory-only one, and
// claude.ai connected over OAuth. The issued secret is invented and has no real token's shape.
export function outsidePats() {
  return {
    ceiling: "write",
    max_ttl_days: 365,
    tokens: [
      { id: "pat1", name: "laptop-claude", scope: "write", endpoint: "mcp", expires_at: "2027-01-28T09:00:00Z", last_used_at: "2026-11-09T08:12:00Z" },
      { id: "pat2", name: "notes-memory", scope: "read", endpoint: "memory", expires_at: "2026-12-04T09:00:00Z", last_used_at: "2026-11-02T10:40:00Z" },
    ],
  };
}

export function outsidePatIssued() {
  return { token: "afp_demo_7Qm2xR9vK4tL8wN3pB6hJ1cZ5yD0sF", endpoint: "mcp" };
}

export function outsideSshDevices() {
  const at = (s) => Math.floor(Date.parse(s) / 1000);
  const device = (id, name, os, fingerprint, last, over) => ({
    id, name, os, helper_version: "0.3.1", fingerprint, created_at: at("2026-10-20T03:00:00Z"), last_used_at: at(last), last_addr: "203.0.113.24",
    idle_expires_at: at("2099-01-01T00:00:00Z"), abs_expires_at: at("2099-01-01T00:00:00Z"), revoked: false, ...over,
  });
  return {
    devices: [
      device("d1", "work-laptop", "darwin/arm64", "SHA256:demo1fZk0mXq8uT3vY6wB9nC2dR5sH7jL4pA1eG0iK", "2026-11-09T08:12:00Z"),
      device("d2", "old-desktop", "windows/amd64", "SHA256:demo2aQw7eR4tY1uI8oP5sD2fG9hJ6kL3zX0cV7bN", "2026-10-28T02:30:00Z", { revoked: true }),
    ],
  };
}
export function outsideSshWorkspace() {
  return {
    open: false,
    hold: { active: false, until: 0, renewable: false, max_seconds: 28800 },
    host_key: { state: "trusted", fingerprint: "SHA256:demo3hK8jL5mN2bV9cX6zA3sD0fG7hJ4kQ1wE8rT5y", pending_fingerprint: "", changed_at: 0, checked: true },
  };
}

export function outsideGrants() {
  const day = (s) => Math.floor(Date.parse(s) / 1000);
  return {
    enabled: true,
    grants: [
      { id: "g1", client_name: "Claude", redirect_host: "claude.ai", tenant: "demo", scope: "read", endpoint: "memory", created_at: day("2026-10-20T03:00:00Z"), last_used_at: day("2026-11-09T07:55:00Z") },
      { id: "g2", client_name: "Codex CLI", redirect_host: "127.0.0.1", tenant: "demo", scope: "write", endpoint: "mcp", created_at: day("2026-11-03T01:00:00Z"), last_used_at: day("2026-11-08T12:30:00Z") },
    ],
  };
}

export function outsideCalls() {
  const call = (at, status, items, ms) => ({
    at, http_method: "POST", status, latency_ms: ms, header_version: "2026-07-28",
    mcp_method_header: true, mcp_name_header: items[0].name !== undefined,
    accept: "application/json, text/event-stream", items,
  });
  const it = (method, extra = {}) => ({ method, era: "stateless", meta_version: "2026-07-28", client_name: "codex-mcp-client", client_version: "0.98.0", status: 200, ...extra });
  return {
    calls: [
      call("2026-11-08T12:30:04Z", 200, [it("tools/call", { name: "get_session_output" })], 182),
      call("2026-11-08T12:30:01Z", 200, [it("tools/list", { tools: 24 })], 41),
      call("2026-11-08T12:29:58Z", 200, [it("server/discover")], 12),
    ],
  };
}
// ---- end outside-access and security pages ----

// ---- user guide: settings pages (SHOT_SETTINGS_GUIDE in server.mjs) ----
// The read-aloud page: a VOICEVOX engine that is ready and Polly, as GET /api/tts/status answers.
export function settingsTtsStatus() {
  return {
    voicevox: { ready: true, managed: true, enabled: true, mode: "ondemand", state: "running" },
    polly: { ready: true },
  };
}
// ---- end settings pages ----

// ---- tenant administration pages (guide/admin/, SHOT_ADMIN_OUTSIDE) ----
// Fictional tenant "demo": three members, a week of ordinary changes, six months of running time.

export const adminAudit = () => {
  const rows = [
    ["2026-09-15T09:42:10Z", "aoi@example.com", "git.commit", "web-shop"],
    ["2026-09-15T09:30:02Z", "ren@example.com", "session.create", "s7k2qd1"],
    ["2026-09-15T09:12:44Z", "aoi@example.com", "tenant.watch_sources", "demo"],
    ["2026-09-15T08:58:31Z", "mio@example.com", "fs.upload", "web-shop/docs/spec.md"],
    ["2026-09-15T08:40:19Z", "aoi@example.com", "mcp.server.create", "team-wiki"],
    ["2026-09-14T18:05:00Z", "", "workspace.agent_silent", "ren-sato"],
    ["2026-09-14T17:22:47Z", "ren@example.com", "connection.git.save", "github.com"],
    ["2026-09-14T16:10:05Z", "aoi@example.com", "workspace.destroy", "old-member"],
    ["2026-09-14T16:09:58Z", "aoi@example.com", "workspace.destroy.requested", "old-member"],
    ["2026-09-14T15:31:12Z", "mio@example.com", "pat.create", "pat_3f9a"],
  ];
  return {
    audit: rows.map(([at, email, action, target], i) => ({
      id: String(100 - i),
      tenant: "demo",
      tenant_id: "t-demo",
      actor_kind: email ? "user" : "system",
      actor_id: email ? "u-" + email.split("@")[0] : "",
      actor_email: email,
      action,
      target,
      detail: "",
      http_status: 200,
      at,
    })),
  };
};

const H = 3600;
const usageMonths = (hours) =>
  hours.map((h, i) => ({
    month: ["2026-04", "2026-05", "2026-06", "2026-07", "2026-08", "2026-09"][i],
    running_secs: h * H,
    partial: i === 5,
    change_pct: i === 0 ? null : Math.round(((h - hours[i - 1]) / hours[i - 1]) * 1000) / 10,
  }));

export const adminUsage = () => {
  const members = [
    ["aoi-tanaka", "aoi@example.com", [96, 104, 118, 122, 131, 58]],
    ["ren-sato", "ren@example.com", [64, 71, 69, 80, 92, 41]],
    ["mio-kubo", "mio@example.com", [22, 30, 41, 38, 47, 19]],
  ];
  const sum = (i) => members.reduce((a, m) => a + m[2][i], 0);
  const tot = (m) => m[2].reduce((a, b) => a + b, 0);
  return {
    from: "2026-09-01",
    to: "2026-09-15",
    days: [],
    totals: members.map(([k, e, h]) => ({ tenant: "demo", user_key: k, email: e, running_secs: h[5] * H, running_hours: h[5] })),
    monthly: usageMonths([0, 1, 2, 3, 4, 5].map(sum)),
    monthly_members: members.map((m) => ({ tenant: "demo", user_key: m[0], email: m[1], total_secs: tot(m) * H, months: usageMonths(m[2]) })),
    monthly_members_total: members.length,
  };
};

// --- Admin resource pages of the guide (SHOT_ADMIN_RES) ---------------------------------------
// The tenant administrator's resource screens: the read-only tenant limits, the engine access
// table, and a running member whose idle auto-stop is held by a working session and a pin.
// Served only to a run that sets SHOT_ADMIN_RES, so the other admin scenes keep their data.
const minutesFromNow = (m) => new Date(Date.now() + m * 60_000).toISOString();

export const adminResTenants = () => ({
  tenants: [{ slug: "demo", name: "Demo Team", users: 3, running: 1, max_workspaces: 4, max_sessions: 8 }],
  super_admin: false,
});

// A slot pool with three machine classes (SHOT_MACHINE_CLASSES), each workspace capped 2 GiB below
// its instance as the Control Plane does by default.
export const machineClasses = (locale) => {
  const ja = locale === "ja";
  const slot = (instance_type, gib, vcpu) => ({ instance_type, mem_mib: gib * 1024, vcpu, usable_mem_mib: (gib - 2) * 1024 });
  return {
    default_slot_class: "arm",
    slot_classes: [
      { id: "arm", label: ja ? "標準（Arm）" : "Standard (Arm)", arch: "arm64", slots: [slot("m8g.large", 8, 2), slot("m8g.xlarge", 16, 4), slot("m8g.2xlarge", 32, 8)] },
      { id: "light", label: ja ? "軽量（Arm）" : "Light (Arm)", arch: "arm64", slots: [slot("t4g.medium", 4, 2), slot("t4g.large", 8, 2)] },
      { id: "intel", label: ja ? "標準（Intel）" : "Standard (Intel)", arch: "x86_64", slots: [slot("m7i.large", 8, 2), slot("m7i.xlarge", 16, 4)] },
    ],
  };
};

export const adminResMembers = () => {
  const base = adminMembers().members;
  return {
    members: base.map((m) =>
      m.user_key === "aoi-tanaka"
        ? {
            ...m,
            max_sessions: 4,
            mem_limit: 16384 * 1048576,
            ...(process.env.SHOT_MACHINE_CLASSES ? { slot_class: "arm", slot_class_effective: "arm", slot_class_default: "arm" } : {}),
            disk_gb: 80,
            idle: {
              enabled: true,
              holders: [
                { kind: "working", session: "checkout-fix", since: minutesFromNow(-12), lapseAt: minutesFromNow(48) },
                { kind: "pin", session: "nightly-e2e", until: minutesFromNow(170) },
              ],
              observedAt: minutesFromNow(-1),
            },
          }
        : m,
    ),
  };
};

export const adminResEngineAccess = () => ({
  roles: [
    { role: "llm", tenant_allowed: true, members_only: true },
    { role: "image", tenant_allowed: true, members_only: false },
  ],
  members: [
    { membership_id: "m1", user_key: "aoi-tanaka", email: "aoi@example.com", role: "tenant_admin", grants: ["llm"] },
    { membership_id: "m2", user_key: "ren-sato", email: "ren@example.com", role: "member", grants: ["llm", "image"] },
    { membership_id: "m3", user_key: "mio-kubo", email: "mio@example.com", role: "member", grants: [] },
  ],
});

// ---- admin guide pages (SHOT_ADMIN_GUIDE) ----------------------------------------------------
// The tenant administrator's shelf of the guide: a roster with one card that needs attention, and
// the sign-in, network, OAuth-app and team-default screens with fictional values. Addresses are
// from the documentation ranges (RFC 5737 / RFC 3849) and the domains are example.com.
const agoISO = (ms) => new Date(Date.now() - ms).toISOString();
export const adminGuideMembers = () => ({
  members: [
    {
      user_key: "aoi-tanaka", email: "aoi@example.com", role: "tenant_admin", status: "active", state: "running",
      has_workspace: true, max_sessions: 8, slot_class_effective: "",
      sessions: { live: 2, total: 4, observed_at: agoISO(2 * 60_000) },
      disk: { used: 12.4 * GIB, total: 50 * GIB, observed_at: agoISO(2 * 60_000) },
      last_active_at: agoISO(60_000),
    },
    {
      user_key: "ren-sato", email: "ren@example.com", role: "member", status: "active", state: "running",
      has_workspace: true, max_sessions: 4,
      sessions: { live: 1, total: 3, observed_at: agoISO(3 * 60_000) },
      disk: { used: 48.6 * GIB, total: 50 * GIB, observed_at: agoISO(3 * 60_000) },
      last_active_at: agoISO(5 * 60_000),
    },
    {
      user_key: "mio-kubo", email: "mio@example.com", role: "member", status: "active", state: "stopped",
      has_workspace: true,
      sessions: { live: 0, total: 2, observed_at: agoISO(26 * 3600_000) },
      disk: { used: 7.9 * GIB, total: 50 * GIB, observed_at: agoISO(26 * 3600_000) },
      last_active_at: agoISO(26 * 3600_000),
    },
  ],
});

export const adminGuideNetwork = () => ({
  allowed_cidrs: "203.0.113.0/24, 2001:db8:10::/48",
  your_ip: "203.0.113.24",
  proxy_hops: 1,
  editable: true,
});

export const adminGuideGitOAuth = () => ({
  providers: [
    {
      provider: "github",
      source: "builtin_oauth",
      is_default: true,
      builtin: { oauth_app: true, github_app: true },
    },
  ],
});

export const adminGuideBranchRules = () => ({
  tenant: "demo",
  rules: [
    { match: "*", name: "{prefix}{key}" },
    { match: "bitbucket.org/acme/*", base: "develop", types: { bugfix: { prefix: "bugfix/", from: ["Bug", "Defect"] } } },
  ],
  updated_by: "aoi-tanaka",
  updated_at: "2026-11-02T09:30:00Z",
});

export const adminGuideMemberDefaults = () => ({
  tenant: "demo",
  defaults: { agent: "claude" },
  updated_by: "aoi-tanaka",
  updated_at: "2026-11-02T09:30:00Z",
});

export const adminGuideProviders = () => ({
  providers: [{ id: "google", label_ja: "Google でサインイン", label_en: "Sign in with Google" }],
});

// The deployment administrator's register of tenant-defined sign-in methods (operate guide,
// SHOT_OPERATE_SIGNIN): one row waiting for approval, two approved, across three fictional tenants.
export const operateSigninRegister = () => ({
  providers: [
    {
      id: "idp-11", name: "entra", provider_id: "t:north:entra", tenant_slug: "north", kind: "oidc",
      issuer: "https://login.microsoftonline.com/00000000-0000-0000-0000-000000000001/v2.0",
      client_id: "11111111-2222-3333-4444-555555555555", trust: "issuer", allowed_domains: "north.example.com",
      link_claim: "oid", status: "pending", usable: false, has_secret: true,
    },
    {
      id: "idp-12", name: "github-org", provider_id: "t:labs:github-org", tenant_slug: "labs", kind: "github",
      issuer: "https://github.com", client_id: "Ov23liEXAMPLE0000001", trust: "email",
      allowed_domains: "labs.example.com", allowed_orgs: "example-labs",
      status: "active", usable: true, has_secret: true,
      approved_by: "admin@example.com", approved_at: "2026-10-20T10:15:00Z",
    },
    {
      id: "idp-13", name: "okta", provider_id: "t:south:okta", tenant_slug: "south", kind: "oidc",
      issuer: "https://south.okta.example.com", client_id: "0oaEXAMPLE000000001", trust: "email",
      allowed_domains: "south.example.com",
      status: "active", usable: true, has_secret: true,
      approved_by: "admin@example.com", approved_at: "2026-09-02T08:40:00Z",
    },
  ],
});

export const adminGuideIdPs = () => ({
  providers: [
    {
      id: "idp-1", name: "entra", provider_id: "t:demo:entra", tenant_slug: "demo", kind: "oidc",
      issuer: "https://login.microsoftonline.com/00000000-0000-0000-0000-000000000000/v2.0",
      client_id: "11111111-2222-3333-4444-555555555555", trust: "issuer", allowed_domains: "example.com",
      label_ja: "Example 社のアカウント", label_en: "Example corporate account",
      status: "active", usable: true, has_secret: true,
    },
    {
      id: "idp-2", name: "github-org", provider_id: "t:demo:github-org", tenant_slug: "demo", kind: "github",
      issuer: "https://github.com", client_id: "Ov23liEXAMPLE0000000", trust: "email",
      allowed_domains: "example.com", allowed_orgs: "example-org",
      status: "pending", usable: false, has_secret: true,
    },
  ],
});

// The deployment administrator's Admin › Egress (operate guide, SHOT_OPERATE_SECURE): log-only, one
// member's proposal waiting, an added allowlist and the hosts the proxy saw in the last 7 days.
export function operateEgress() {
  return {
    days: 7,
    mode: "log-only",
    enforce: false,
    egress: [
      { host: "github.com", allowed: 1840, blocked: 0 },
      { host: "registry.npmjs.org", allowed: 962, blocked: 0 },
      { host: "pypi.org", allowed: 311, blocked: 0 },
      { host: "mcp.docs.example.com", allowed: 0, blocked: 27 },
      { host: "storage.googleapis.com", allowed: 0, blocked: 9 },
    ],
  };
}

export function operateEgressAllowlist(locale) {
  const ja = locale === "ja";
  return {
    builtin: ["console.example.com"],
    allowlist: [
      {
        id: "eg-3", tenant_id: "demo", entry: "mcp.docs.example.com", state: "proposed",
        reason: ja ? "MCP サーバー docs-search で使用" : "Used by MCP server docs-search",
        added_by: "aoi@example.com", added_at: "2026-11-10T09:12:00Z",
      },
      {
        id: "eg-1", tenant_id: "demo", entry: "github.com", state: "active",
        reason: ja ? "ソースの取得" : "Source checkouts",
        added_by: "admin@example.com", added_at: "2026-10-01T08:00:00Z",
      },
      {
        id: "eg-2", tenant_id: "demo", entry: ".npmjs.org", state: "active",
        reason: ja ? "npm パッケージ" : "npm packages",
        added_by: "admin@example.com", added_at: "2026-10-01T08:01:00Z",
      },
    ],
  };
}

// Admin › MCP sign-in hosts (SHOT_OPERATE_SECURE): a saved list with one host-only entry, so the
// warning that recommends URL prefixes shows.
export const operateMcpTrusted = () => ({
  hosts: ["https://claude.ai/api/mcp/auth_callback", "claude.com", "af.example.com"],
  source: "admin",
  fallback: ["https://claude.ai/api/mcp/auth_callback", "claude.com", "chatgpt.com"],
  fallback_source: "default",
  host_only: ["claude.com", "af.example.com"],
  served: true,
});

// Admin › Dev sign-in (SHOT_OPERATE_SECURE): served, with a preview domain and three workspaces
// that hold a client.
export const operateDevIdp = () => ({
  enabled: true,
  setting: true,
  locked: false,
  missing_base_url: false,
  missing_preview_domain: false,
  issuer: "https://console.example.com/dev-idp",
  clients: 3,
});

// Admin › Slots for the operate guide's slot page (SHOT_OPERATE_KEYS): one slot outdated and
// replaced automatically at its next start, one reserved by hand, one wedged (running, agent not
// connected, a task stuck STOPPING) and one healthy. Instance ids, AMI and names are invented.
export const operateSlots = () => ({
  runtime: "ecs-ec2",
  pool: "demo-pool",
  max_slots: 8,
  slot_sleep_sec: 1800,
  slot_terminate_sec: 7 * 86400,
  hibernate_after_sec: 0,
  template_latest: "7",
  auto_replace_outdated: true,
  auto_bake: true,
  slots: [
    {
      instance_id: "i-0a1b2c3d4e5f60011", instance_type: "m7i.xlarge", az: "ap-northeast-1a",
      state: "stopped", registered: false, workspace: "af-ws-demo-hana", idle_minutes: 190,
      template_version: "6", template_outdated: true, outdated_reasons: ["ami_behind"], ami: "ami-0123456789abcdef0",
    },
    {
      instance_id: "i-0a1b2c3d4e5f60012", instance_type: "m7i.xlarge", az: "ap-northeast-1c",
      state: "running", registered: true, workspace: "af-ws-demo-ken", idle_minutes: 4,
      template_version: "6", template_outdated: true, outdated_reasons: ["template_changed"],
      replace_reserved: true, replace_reserved_at: "2026-11-10T09:00:00Z",
    },
    {
      instance_id: "i-0a1b2c3d4e5f60013", instance_type: "m7i.large", az: "ap-northeast-1a",
      state: "running", registered: false, workspace: "af-ws-demo-mio", idle_minutes: 38,
      template_version: "7", stopping_task: "STOPPING", stopping_task_minutes: 24,
    },
    {
      instance_id: "i-0a1b2c3d4e5f60014", instance_type: "m7i.large", az: "ap-northeast-1c",
      state: "running", registered: true, workspace: "af-ws-demo-sora", idle_minutes: 1,
      template_version: "7",
    },
  ],
  homes: [],
  goldens: [],
});

// The deployment's own GPU engines (operate guide, SHOT_OPERATE_GPU): an on-demand chat engine
// that is up on a larger-than-default class, and a stopped image engine. Model ids, the instance
// id and the request counts are invented.
export const operateGpuEngines = () => {
  const now = Date.now();
  const iso = (ms) => new Date(ms).toISOString();
  return {
    super_admin: true,
    catalog_sources: ["hf", "civitai"],
    engines: [
      {
        key: "llm", api: "chat", provider: "llamacpp",
        models: ["demo-coder-30b-q4"], mode: "ondemand", enabled: true, managed: true,
        state: "running", desired: 1, warm: true, warm_model: "demo-coder-30b-q4",
        box: { id: "i-0a1b2c3d4e5f60718", status: "ACTIVE", instance_type: "g6e.xlarge", since: iso(now - 95 * 60e3) },
        classes: [
          { id: "l4", label: "L4 24GB", vram_mib: 22528, types: ["g6.xlarge"], usd_per_hour: 0.98 },
          { id: "l40s", label: "L40S 48GB", vram_mib: 45056, types: ["g6e.xlarge"], usd_per_hour: 2.1 },
        ],
        class: { id: "l40s", label: "L40S 48GB", vram_mib: 45056, types: ["g6e.xlarge"], usd_per_hour: 2.1 },
        class_default: "l4", class_is_default: false,
        vram_need_mib: 27648, vram_need_source: "declared", vram_need_model: "demo-coder-30b-q4", vram_fits: true,
        idle_secs: 1800, idle_min_secs: 600, stop_eta: iso(now + 22 * 60e3),
        window_secs: 900, window_units: 14, window_counted_secs: 900, last_demand: iso(now - 8 * 60e3),
      },
      {
        key: "image", api: "images", provider: "comfy",
        models: ["demo-anime-xl"], mode: "ondemand", enabled: true, managed: true,
        state: "stopped", desired: 0, idle_secs: 1200, idle_min_secs: 600,
        classes: [{ id: "l4", label: "L4 24GB", vram_mib: 22528, types: ["g6.xlarge"], usd_per_hour: 0.98 }],
        class: { id: "l4", label: "L4 24GB", vram_mib: 22528, types: ["g6.xlarge"], usd_per_hour: 0.98 },
        class_default: "l4", class_is_default: true,
        negative_always: "",
        window_secs: 900, window_units: 0, window_counted_secs: 900,
      },
    ],
  };
};

// Fourteen days of one engine's hours (GET /api/admin/engines/{key}/hourly): weekday working
// hours mostly up, a cold start and a drain on each side, weekends stopped, and a two-hour gap
// with no record at all (the Control Plane was down) so the blank cell is on the picture.
export const operateGpuHourly = (key) => {
  const end = new Date();
  end.setUTCMinutes(0, 0, 0);
  const hours = [];
  for (let i = 14 * 24; i >= 0; i--) {
    const t = new Date(end.getTime() - i * 3600e3);
    const local = new Date(t.getTime() + 9 * 3600e3); // shaped on a Tokyo working day
    const h = local.getUTCHours();
    const dow = local.getUTCDay();
    if (i >= 100 && i < 102) continue;
    const weekday = dow >= 1 && dow <= 5;
    const hh = t.toISOString().slice(0, 13);
    if (!weekday || h < 9 || h > 19) {
      hours.push({ hour: hh, samples: 60, observed_secs: 3600 });
      continue;
    }
    const seed = (i * 37) % 11;
    if (h === 9) hours.push({ hour: hh, samples: 60, observed_secs: 3600, starting_secs: 540, running_secs: 1800 + seed * 60 });
    else if (h === 19) hours.push({ hour: hh, samples: 60, observed_secs: 3600, running_secs: 900, draining_secs: 450 });
    else hours.push({ hour: hh, samples: 60, observed_secs: 3600, running_secs: seed > 8 ? 1500 : 3600 });
  }
  return { engine: key, from: hours[0].hour, to: hours[hours.length - 1].hour, interval_secs: 60, hours };
};

// The chat engine's catalogue search (POST /api/admin/engines/llm/ingest/search): three invented
// GGUF repositories, one of them gated.
export const operateGpuSearch = () => ({
  hits: [
    {
      source: "hf", ref: "example-labs/demo-coder-14b-GGUF", model_ref: "example-labs/demo-coder-14b-GGUF",
      name: "example-labs/demo-coder-14b-GGUF", downloads: 182000, likes: 940, trending: 61,
      license: "apache-2.0", commercial_use: "yes", bytes: 9_100_000_000, context_length: 131072,
      updated_at: "2026-10-28T03:00:00Z",
    },
    {
      source: "hf", ref: "example-labs/demo-chat-8b-GGUF", model_ref: "example-labs/demo-chat-8b-GGUF",
      name: "example-labs/demo-chat-8b-GGUF", downloads: 96000, likes: 410, trending: 22,
      license: "other", license_name: "demo-community-license", commercial_use: "unknown",
      gated: true, gated_kind: "auto", bytes: 5_200_000_000, context_length: 32768,
      updated_at: "2026-10-12T03:00:00Z",
    },
    {
      source: "hf", ref: "sample-ai/tiny-assistant-3b-GGUF", model_ref: "sample-ai/tiny-assistant-3b-GGUF",
      name: "sample-ai/tiny-assistant-3b-GGUF", downloads: 41000, likes: 120, trending: 9,
      license: "mit", commercial_use: "yes", bytes: 2_000_000_000, context_length: 65536,
      updated_at: "2026-09-30T03:00:00Z",
    },
  ],
});

// Admin › Read aloud (GET /api/admin/tts): an on-demand VOICEVOX engine that is up, Polly ready,
// and a short shared dictionary of invented product names.
export const operateGpuTts = (locale) => ({
  mode: "ondemand", enabled: true, managed: true,
  engine: { state: "running", ready: true },
  polly: { ready: true },
  dict: (locale === "ja" ? "# 製品名" : "# Product names") + "\nagent-fleet=エージェントフリート\nWebshop=ウェブショップ\nkubectl=キューブコントロール\n",
});

// Admin › Inference engines on a compose deployment (SHOT_OPERATE_ENGINES): one external image row
// pointing at a ComfyUI on the LAN, the panel's URL and key in effect over AF_COMFY_URL. Private
// addresses and example.com only.
export function operateEnginesLan() {
  return {
    super_admin: true,
    engines: [
      {
        key: "image",
        api: "images",
        provider: "comfy",
        lifecycle: "external",
        managed: false,
        mode: "on",
        url: "http://192.168.10.20:8188",
        models: ["studio-xl"],
        has_models: true,
        model_rows: [],
      },
    ],
    comfy_lan: {
      available: true,
      source: "panel",
      url: "http://192.168.10.20:8188",
      panel_url: "http://192.168.10.20:8188",
      panel_key_set: true,
      env_url: "http://192.168.10.5:8188",
      env_key_set: false,
      fallback_source: "env",
      fallback_url: "http://192.168.10.5:8188",
      updated_by: "admin@example.com",
      updated_at: "2026-11-02T09:30:00Z",
    },
  };
}

// GET /api/agents/kinds, live form: the checked-in snapshot plus each kind's routes, what is usable
// on this fictional workspace (matching /api/connections), and the member access summary.
const LIVE_ROUTES = {
  claude: { routes: ["anthropic-api", "anthropic-subscription", "bedrock"], usableRoutes: ["anthropic-subscription"], chat: true },
  codex: { fixedRoutes: ["chatgpt-subscription", "openai-api"], usableRoutes: ["chatgpt-subscription"], chat: true },
  cursor: { fixedRoutes: ["cursor-login"], usableRoutes: ["cursor-login"], chat: true },
  copilot: { fixedRoutes: ["copilot-login"], usableRoutes: [], chat: true },
  kiro: { fixedRoutes: ["kiro-login"], usableRoutes: [] },
  agy: { fixedRoutes: ["agy-login"], usableRoutes: [] },
  // The opencode.ai billing routes and the member's own llama-server route: the agents' pages draw
  // these two cards only when the policy allows one of their routes.
  opencode: { routes: ["bedrock", "anthropic-api", "opencode-account", "opencode-go", "opencode-zen"], usableRoutes: ["opencode-zen"], chat: true },
  lcpp: { fixedRoutes: ["member-llamacpp"], usableRoutes: ["member-llamacpp"], chat: true },
};
// The connection status of the user guide (SHOT_AGENTS_STATUS): several agents on shared providers, one
// expired login, one agent switched off.
const STATUS_ROUTES = {
  claude: { routes: ["anthropic-subscription", "anthropic-api", "bedrock"], usableRoutes: ["anthropic-subscription", "anthropic-api", "bedrock"] },
  codex: { fixedRoutes: ["chatgpt-subscription", "openai-api"], usableRoutes: [] },
  opencode: {
    routes: ["opencode-go", "opencode-zen", "openrouter-api", "openai-api", "gemini-api", "anthropic-api", "bedrock", "af-engine-llm"],
    usableRoutes: ["opencode-go", "anthropic-api", "bedrock", "af-engine-llm"],
  },
  agy: { fixedRoutes: ["agy-login"], usableRoutes: ["agy-login"] },
  copilot: { fixedRoutes: ["copilot-login"], usableRoutes: ["copilot-login"] },
  pi: { routes: ["chatgpt-subscription", "openai-api", "gemini-api"], usableRoutes: [] },
  cursor: { fixedRoutes: ["cursor-login"], usableRoutes: [] },
  grok: { fixedRoutes: ["cursor-login"], usableRoutes: [] },
  kiro: { fixedRoutes: ["kiro-login"], usableRoutes: [] },
  muse: { fixedRoutes: ["muse-login", "meta-api"], usableRoutes: [] },
};
// GET /api/usage/all — console/src/app/wsbar/usageAll.ts.
export function statusUsage() {
  const now = Date.now();
  const at = (h) => new Date(now + h * 3600000).toISOString();
  return {
    kinds: {
      claude: { ok: true, authed: true, ageSec: 40, fiveHour: { pct: 38, resetsAt: at(3) }, sevenDay: { pct: 21, resetsAt: at(90) }, limits: { kinds: { claude: { units: [["5h", 38], ["7d", 21]].map(([unit, usedPct]) => ({ unit, usedPct, observedAt: at(-0.01) })) } } } },
      copilot: { ok: true, authed: true, ageSec: 40, resetsAt: at(300), quotas: [{ id: "premium_interactions", remainingPct: 41 }] },
      agy: { ok: true, authed: true, ageSec: 40, groups: [{ label: "Gemini", remainingPct: 83, resetsAt: at(70) }] },
    },
  };
}
export function liveKinds(snapshot, policy) {
  if (policy === "status") {
    const kinds = snapshot.filter((k) => k.kind !== "lcpp").map((k) => ({ ...k, ...(STATUS_ROUTES[k.kind] ?? {}) }));
    return { kinds, access: { noRouteAvailable: false, allOffByOwnSettings: false, someOffByOwnSettings: true, offByOwnSettings: ["lcpp"], policyConfirmed: true } };
  }
  const access = { noRouteAvailable: false, allOffByOwnSettings: false, someOffByOwnSettings: false, policyConfirmed: true };
  if (policy === "none") return { kinds: snapshot.filter((k) => !LIVE_ROUTES[k.kind] && k.kind !== "lcpp" && k.kind !== "muse"), access: { ...access, noRouteAvailable: true } };
  if (policy === "alloff") return { kinds: snapshot.filter((k) => !LIVE_ROUTES[k.kind] && k.kind !== "lcpp" && k.kind !== "muse"), access: { ...access, allOffByOwnSettings: true, someOffByOwnSettings: true } };
  const kinds = snapshot.map((k) => ({ ...k, ...(LIVE_ROUTES[k.kind] ?? {}) }));
  // Muse Code's sign-in is drawn only when the catalogue names its routes.
  if (policy === "guide") Object.assign(kinds.find((k) => k.kind === "muse"), STATUS_ROUTES.muse);
  if (policy === "keyonly") {
    const c = kinds.find((k) => k.kind === "claude");
    Object.assign(c, { routes: ["anthropic-api", "anthropic-subscription"], usableRoutes: ["anthropic-api"] });
  }
  return { kinds, access };
}

// ---- Model access (SHOT_MODEL_ACCESS) ---------------------------------------------------------
// The answers are not written here: model-access/*.json are generated by the CP's own handlers
// (control-plane/internal/routepolicysrv/shot_fixtures_test.go, control-plane/
// provided_routes_shots_test.go) and compared against them on every go test, so a wire change
// fails there instead of drawing a page from a shape the CP no longer sends.
//
// rules: open | restricted | bedrockonly | nosubs. provided: off (a CP without provided routes:
// its paths answer a plain 404) | nosource | notgranted | granted.
export function modelAccess(rules, provided) {
  const read = (f) => JSON.parse(fs.readFileSync(new URL(`./model-access/${f}.json`, import.meta.url), "utf8"));
  const pol = read(`policy-${rules}`);
  const prov = provided === "off" ? null : read("provided");
  if (prov && !prov[`${provided}/source`]) throw new Error(`SHOT_PROVIDED: no state ${provided}`);
  const json = (status, body) => ({ status, type: "application/json; charset=utf-8", body: JSON.stringify(body) });
  return (p, method) => {
    if (!/^\/api\/admin\/(route-policy|provided-routes\/|tenants\/[^/]+\/(route-policy|provided-routes\/))/.test(p)) return undefined;
    // Nothing is saved: a write is refused the way the CP refuses one, so the page keeps the edits.
    if (method !== "GET") return json(400, { error: { code: "shot_read_only", message: "the screenshot stub does not save" } });
    if (p === "/api/admin/route-policy") return json(200, pol.deployment);
    let m;
    // acme carries no layer of its own: any other tenant reads as it does.
    if ((m = p.match(/^\/api\/admin\/tenants\/([^/]+)\/route-policy$/))) return json(200, pol[`tenant/${m[1]}`] ?? pol["tenant/acme"]);
    const notFound = { status: 404, type: "text/plain; charset=utf-8", body: "404 page not found\n" };
    if (!prov) return notFound;
    if (p === "/api/admin/provided-routes/deployment") return json(200, prov[`${provided}/source`]);
    if (/^\/api\/admin\/tenants\/[^/]+\/provided-routes\/deployment$/.test(p)) return json(200, prov[`${provided}/tenant/demo`]);
    // The CP registers no GET under these paths beyond the ones above (…/cap, …/grant, …/policy,
    // …/members are writes only): a plain 404, never the stub's catch-all {} drawn as an empty state.
    return notFound;
  };
}
