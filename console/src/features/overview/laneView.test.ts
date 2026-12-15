import { describe, expect, it } from "vitest";
import { asOfText, boardItemURL, boardPRURL, laneBoard, LANE_ORDER } from "./laneView.ts";
import { boardCards } from "./board.ts";
import { validateStoredContent } from "../../layout/migrate.ts";
import { setFormatPrefs } from "../../lib/intl.ts";
import type { Session, SessionWorkLink } from "../../types/session.ts";
import type { WorkItem } from "../workitems/read.ts";
import type { WorkingSet } from "../../lib/workingSets.ts";

const AT = "2026-12-01T10:00:00Z";

const sess = (name: string, links: SessionWorkLink[] = [], over: Partial<Session> = {}): Session => ({
  name,
  kind: "claude",
  alive: true,
  state: "idle",
  links,
  ...over,
});
const link = (key: string, over: Partial<SessionWorkLink> = {}): SessionWorkLink => ({
  provider: "github",
  key,
  role: "working",
  ...over,
});
const row = (key: string, over: Partial<WorkItem> = {}): WorkItem => ({
  id: key,
  queryId: "q1",
  provider: "github",
  kind: "issue",
  key,
  title: `title of ${key}`,
  state: "open",
  url: `https://github.com/o/r/issues/${key.split("#")[1]}`,
  assignee: "",
  labels: [],
  labelColors: {},
  repo: "o/r",
  updatedAt: AT,
  checks: { state: "", total: 0, failed: 0, pending: 0 },
  mergeable: "",
  fetchedAt: AT,
  observedAt: AT,
  ...over,
});

const all = { set: null, repos: [], showStopped: false };
const shape = (sessions: Session[], items: WorkItem[], over: Partial<Parameters<typeof laneBoard>[2]> = {}) =>
  laneBoard(sessions, items, { ...all, ...over }).lanes.map((g) => [g.lane, g.entries.map((e) => e.card.id)]);

describe("laneBoard", () => {
  it("draws the lanes that have cards, what waits for the member first", () => {
    const items = [row("o/r#1"), row("o/r#2", { state: "done" }), row("o/r#3")];
    const asking = sess("a", [link("o/r#3")], { state: "question" });
    expect(shape([asking], items)).toEqual([
      ["needs_you", ["github:o/r#3"]],
      ["todo", ["github:o/r#1"]],
      ["done", ["github:o/r#2"]],
    ]);
    expect(LANE_ORDER).toEqual(["needs_you", "ready", "in_review", "in_progress", "todo", "done"]);
  });

  it("puts the most recently updated item of a lane first", () => {
    const items = [
      row("o/r#1", { updatedAt: "2026-11-01T00:00:00Z" }),
      row("o/r#2", { updatedAt: "2026-12-01T00:00:00Z" }),
      row("o/r#3", { updatedAt: "2026-11-15T09:00:00+09:00" }),
    ];
    expect(shape([], items)).toEqual([["todo", ["github:o/r#2", "github:o/r#3", "github:o/r#1"]]]);
  });

  it("counts the update of a card's pull request as the card's", () => {
    const items = [
      row("o/r#1", { updatedAt: "2026-11-01T00:00:00Z" }),
      row("o/r#2", { updatedAt: "2026-11-02T00:00:00Z" }),
      row("o/r#5", { kind: "pr", state: "in_progress", updatedAt: "2026-12-01T00:00:00Z", url: "https://github.com/o/r/pull/5" }),
    ];
    const a = sess("a", [link("o/r#1"), link("o/r#5", { role: "created", state: "draft" })]);
    const b = sess("b", [link("o/r#2")]);
    expect(shape([a, b], items)).toEqual([["in_progress", ["github:o/r#1", "github:o/r#2"]]]);
  });

  it("orders by the latest update any query's row reports, not the row observed last", () => {
    const items = [
      row("o/r#1", { updatedAt: "2026-12-05T00:00:00Z", observedAt: "2026-12-06T00:00:00Z" }),
      row("o/r#1", { id: "again", queryId: "q2", updatedAt: "2026-12-01T00:00:00Z", observedAt: "2026-12-07T00:00:00Z" }),
      row("o/r#2", { updatedAt: "2026-12-03T00:00:00Z" }),
    ];
    expect(shape([], items)).toEqual([["todo", ["github:o/r#1", "github:o/r#2"]]]);
    const pr = (id: string, updatedAt: string, observedAt: string) =>
      row("o/r#5", { id, kind: "pr", state: "in_progress", updatedAt, observedAt, url: "https://github.com/o/r/pull/5" });
    const prs = [pr("a", "2026-12-05T00:00:00Z", "2026-12-06T00:00:00Z"), pr("b", "2026-12-01T00:00:00Z", "2026-12-07T00:00:00Z")];
    const driver = sess("a", [link("o/r#2"), link("o/r#5", { role: "created" })]);
    expect(boardCards([driver], prs)[0].updatedAt).toBe(Date.parse("2026-12-05T00:00:00Z"));
  });

  it("orders cards with no inbox row by their newest session's start, never by its activity", () => {
    const old = sess("old", [], { createdAt: "2026-11-01T00:00:00Z", lastUsedAt: "2026-12-05T00:00:00Z" });
    const fresh = sess("new", [link("o/r#7")], { createdAt: "2026-11-20T00:00:00Z" });
    expect(shape([old, fresh], [])).toEqual([["in_progress", ["github:o/r#7", "session:old"]]]);
  });

  it("breaks a tie by identity, whatever order the sources arrive in", () => {
    const items = [row("o/r#10"), row("o/r#9")];
    expect(shape([], items)).toEqual([["todo", ["github:o/r#9", "github:o/r#10"]]]);
    expect(shape([], [...items].reverse())).toEqual([["todo", ["github:o/r#9", "github:o/r#10"]]]);
  });

  it("hides a stopped session with no work item unless stopped rows are shown", () => {
    const stopped = sess("s", [], { alive: false });
    expect(shape([stopped], [])).toEqual([]);
    expect(shape([stopped], [], { showStopped: true })).toEqual([["in_progress", ["session:s"]]]);
  });

  it("keeps a stopped session that still holds a question", () => {
    const carried = sess("s", [], { alive: false, state: "stopped", carried: "question", resumable: true });
    expect(shape([carried], [])).toEqual([["needs_you", ["session:s"]]]);
  });

  it("does not let the stopped toggle change a work item's lane", () => {
    const stopped = sess("s", [link("o/r#1")], { alive: false });
    expect(shape([stopped], [row("o/r#1")])).toEqual([["in_progress", ["github:o/r#1"]]]);
  });

  it("narrows by working set without moving a card to another lane", () => {
    const set: WorkingSet = { id: "w", name: "w", repos: ["app"], convs: [], sessions: [], schedules: [] };
    const outside = sess("out", [link("o/r#1")], { repo: "other" });
    const inside = sess("in", [link("o/r#2")], { repo: "app" });
    const items = [row("o/r#1"), row("o/r#2"), row("o/r#3")];
    expect(shape([outside, inside], items, { set })).toEqual([
      ["in_progress", ["github:o/r#2"]],
      // Nobody drives #3, so it stays; #1 is another set's work, not a To do of this one.
      ["todo", ["github:o/r#3"]],
    ]);
  });
});

describe("the project filter", () => {
  const repos = [
    { name: "web", provider: "github", remote: "github.com", remotePath: "Acme/Web" },
    { name: "web@wt", worktree: true, parent: "web" },
    { name: "bb", provider: "bitbucket", remote: "bitbucket.org", remotePath: "acme/web" },
    { name: "scratch" },
  ];
  const jira = row("PROJ-1", { provider: "jira", repo: "", url: "https://jira.example/browse/PROJ-1" });
  const items = [row("acme/web#1"), jira];
  const sessions = [
    sess("in-web", [], { repo: "web@wt" }),
    sess("in-bb", [], { repo: "bb" }),
    sess("local", [], { repo: "scratch" }),
    sess("home"),
  ];
  const ids = (project?: string, over: Partial<Parameters<typeof laneBoard>[2]> = {}) =>
    laneBoard(sessions, items, { ...all, repos, project, ...over })
      .lanes.flatMap((l) => l.entries.map((e) => e.card.id))
      .sort();

  it("offers each repository and Jira project, naming the provider when two share a name", () => {
    expect(laneBoard(sessions, items, { ...all, repos }).projects).toEqual([
      { id: "bitbucket:acme/web", label: "acme/web (Bitbucket)" },
      { id: "github:acme/web", label: "acme/web (GitHub)" },
      { id: "jira:PROJ", label: "PROJ" },
      { id: "local:scratch", label: "scratch" },
    ]);
  });

  it("matches a session with no work item to its repository's items, case aside", () => {
    expect(ids("github:acme/web")).toEqual(["github:acme/web#1", "session:in-web"]);
    expect(ids("GitHub:Acme/Web")).toEqual(ids("github:acme/web"));
    expect(ids("jira:PROJ")).toEqual(["jira:proj-1"]);
    expect(ids("local:scratch")).toEqual(["session:local"]);
    expect(ids("github:gone/repo")).toEqual([]);
    expect(ids()).toHaveLength(6);
  });

  it("keeps the same path on a self-hosted server apart from github.com", () => {
    const own = [...repos, { name: "ghe", provider: "github", remote: "github.example.com", remotePath: "acme/web" }];
    const both = [sess("saas", [], { repo: "web" }), sess("own", [], { repo: "ghe" })];
    const of = (project?: string) => laneBoard(both, [row("acme/web#1")], { ...all, repos: own, project });
    expect(of().projects).toEqual([
      { id: "github:acme/web", label: "acme/web" },
      { id: "host:github.example.com/acme/web", label: "github.example.com/acme/web" },
    ]);
    expect(of("github:acme/web").lanes.flatMap((l) => l.entries.map((e) => e.card.id)).sort()).toEqual(["github:acme/web#1", "session:saas"]);
    expect(of("host:github.example.com/acme/web").lanes.flatMap((l) => l.entries.map((e) => e.card.id))).toEqual(["session:own"]);
  });

  // #6297: a forge item's key carries its host, and its repository is the one a copy is named by.
  it("puts a forge's items in the project of that repository's working copies", () => {
    const own = [{ name: "lab", provider: "gitlab", remote: "gitlab.com", remotePath: "grp/sub/web" }];
    const lab = (key: string, kind: string) => row(key, { provider: "gitlab", kind });
    const items = [lab("gitlab.com/grp/sub/web#1", "issue"), lab("gitlab.com/grp/sub/web!2", "pr")];
    const of = (project?: string) => laneBoard([sess("in-lab", [], { repo: "lab" })], items, { ...all, repos: own, project });
    expect(of().projects).toEqual([{ id: "host:gitlab.com/grp/sub/web", label: "gitlab.com/grp/sub/web" }]);
    expect(of("host:gitlab.com/grp/sub/web").lanes.flatMap((l) => l.entries.map((e) => e.card.id)).sort()).toEqual([
      "gitlab:gitlab.com/grp/sub/web!2", "gitlab:gitlab.com/grp/sub/web#1", "session:in-lab",
    ]);
  });

  it("tells apart two paths on another server that differ only in case", () => {
    const copy = (name: string, remotePath: string) => ({ name, provider: "git.example.com", remote: "git.example.com", remotePath });
    const own = [copy("a", "Team/App"), copy("b", "Team/app")];
    const two = [sess("upper", [], { repo: "a" }), sess("lower", [], { repo: "b" })];
    const of = (project?: string) => laneBoard(two, [], { ...all, repos: own, project });
    expect(of().projects).toHaveLength(2);
    expect(of("host:git.example.com/Team/App").lanes[0].entries.map((e) => e.card.id)).toEqual(["session:upper"]);
    expect(of("host:git.example.com/Team/app").lanes[0].entries.map((e) => e.card.id)).toEqual(["session:lower"]);
  });

  it("restores a long repository id as the same project", () => {
    const host = `git.${"h".repeat(40)}.example.com`;
    const remotePath = Array.from({ length: 20 }, (_, i) => `group-${i}-${"p".repeat(10)}`).join("/");
    const deep = [{ name: "deep", provider: host, remote: host, remotePath }];
    const s = [sess("d", [], { repo: "deep" })];
    const [{ id }] = laneBoard(s, [], { ...all, repos: deep }).projects;
    expect(id.length).toBeGreaterThan(300);
    const stored = validateStoredContent({ kind: "sessions", showStopped: false, byLane: true, laneProject: id });
    expect(stored).toMatchObject({ laneProject: id });
    expect(laneBoard(s, [], { ...all, repos: deep, project: id }).lanes).toHaveLength(1);
  });

  it("tells apart two local folders that differ only in case", () => {
    const folders = [{ name: "App" }, { name: "app" }];
    const two = [sess("upper", [], { repo: "App" }), sess("lower", [], { repo: "app" })];
    const of = (project?: string) => laneBoard(two, [], { ...all, repos: folders, project });
    expect(of().projects.map((p) => p.label).sort()).toEqual(["App", "app"]);
    expect(of("local:App").lanes[0].entries.map((e) => e.card.id)).toEqual(["session:upper"]);
    expect(of("local:app").lanes[0].entries.map((e) => e.card.id)).toEqual(["session:lower"]);
  });

  it("places a linked session the working set holds by name in its repository", () => {
    const copies = [{ name: "web", workingCopyId: "wc1", provider: "github", remote: "github.com", remotePath: "acme/web" }];
    const linked = sess("l", [], { workingCopyId: "wc1", place: { kind: "other" } });
    const set: WorkingSet = { id: "w", name: "w", repos: [], convs: [], sessions: ["l"], schedules: [] };
    const board = laneBoard([linked], [], { ...all, repos: copies, set, project: "github:acme/web" });
    expect(board.lanes.flatMap((l) => l.entries.map((e) => e.card.id))).toEqual(["session:l"]);
  });

  it("keeps the chosen project with no card among the choices, told apart from a namesake", () => {
    const items = [row("acme/web#2", { provider: "bitbucket", kind: "pr", url: "https://bitbucket.org/acme/web/pull-requests/2" })];
    expect(laneBoard([], items, { ...all, project: "github:acme/web" }).projects).toEqual([
      { id: "bitbucket:acme/web", label: "acme/web (Bitbucket)" },
      { id: "github:acme/web", label: "acme/web (GitHub)" },
    ]);
  });

  it("moves no card to another lane", () => {
    // The ticket is another project's than the copy its session runs in: filtering by the
    // ticket's project keeps the session, so the card does not read To do.
    const driver = sess("d", [link("PROJ-1", { provider: "jira" })], { repo: "web" });
    const board = laneBoard([driver], [jira], { ...all, repos, project: "jira:PROJ" });
    expect(board.lanes.map((l) => l.lane)).toEqual(["in_progress"]);
    expect(laneBoard([driver], [jira], { ...all, repos, project: "github:acme/web" }).lanes).toEqual([]);
  });

  it("combines with the working set and the stopped toggle, which also narrow the choices", () => {
    const set: WorkingSet = { id: "w", name: "w", repos: ["bb"], convs: [], sessions: [], schedules: [] };
    expect(ids("github:acme/web", { set })).toEqual(["github:acme/web#1"]);
    const stopped = sess("s", [], { repo: "bb", alive: false });
    expect(laneBoard([stopped], [], { ...all, repos }).projects).toEqual([]);
    expect(laneBoard([stopped], [], { ...all, repos, showStopped: true }).projects).toEqual([
      { id: "bitbucket:acme/web", label: "acme/web" },
    ]);
  });
});

describe("board links", () => {
  it("links a forge's pull request to its own page only", () => {
    const mr = { provider: "gitlab", key: "git.example/grp/web!5" };
    const page = "https://git.example/lab/grp/web/-/merge_requests/5";
    expect(boardPRURL({ ...mr, url: page })).toBe(page);
    expect(boardPRURL({ ...mr, url: "https://git.example/lab/grp/web/-/merge_requests/6" })).toBeNull();
    expect(boardPRURL({ ...mr, url: "https://evil.example/lab/grp/web/-/merge_requests/5" })).toBeNull();
  });

  it("links a pull request only to a PR page of that pull request", () => {
    const pr = { provider: "github", key: "o/r#5" };
    expect(boardPRURL({ ...pr, url: "https://github.com/O/R/pull/5?x=1" })).toBe("https://github.com/O/R/pull/5");
    for (const url of [
      "javascript:alert(1)",
      "https://evil.example/o/r/pull/5",
      "http://github.com/o/r/pull/5",
      "https://u@github.com/o/r/pull/5",
      "https://github.com/o/r/pull/6",
      "https://github.com/o/other/pull/5",
      "",
    ])
      expect(boardPRURL({ ...pr, url }), url).toBeNull();
  });

  const only = (sessions: Session[], items: WorkItem[]) => boardCards(sessions, items)[0];

  it("takes a card's page from the inbox row, https only", () => {
    const jira = row("PROJ-1", { provider: "jira", url: "https://jira.example/browse/PROJ-1" });
    expect(boardItemURL(only([], [jira]), [jira])).toBe("https://jira.example/browse/PROJ-1");
    const bad = row("o/r#1", { url: "javascript:alert(1)" });
    expect(boardItemURL(only([], [bad]), [bad])).toBeNull();
  });

  it("never links to a URL a session's link carries for an item", () => {
    const s = sess("s", [link("o/r#1", { url: "https://evil.example/phish" })]);
    expect(boardItemURL(only([s], []), [])).toBe("https://github.com/o/r/issues/1");
    const j = sess("j", [link("PROJ-1", { provider: "jira", url: "https://evil.example/browse/PROJ-1" })]);
    expect(boardItemURL(only([j], []), [])).toBeNull();
  });

  it("gives a session-only card no page", () => {
    expect(boardItemURL(only([sess("s")], []), [])).toBeNull();
  });
});

describe("asOfText", () => {
  const now = new Date(2026, 11, 8, 18, 0).getTime();

  it("is the time alone for today, and carries the date for any other day", () => {
    const today = asOfText(new Date(2026, 11, 8, 9, 5).getTime(), now);
    const yesterday = asOfText(new Date(2026, 11, 7, 9, 5).getTime(), now);
    expect(today).toContain("05");
    expect(today).not.toContain("12");
    expect(yesterday).toContain("12");
    expect(yesterday).toContain("07");
  });

  it("takes the day from the member's display time zone", () => {
    setFormatPrefs("", "Asia/Tokyo");
    try {
      // 23:50 on the 7th and 00:10 on the 8th in Tokyo; one day in UTC.
      const text = asOfText(Date.UTC(2026, 11, 7, 14, 50), Date.UTC(2026, 11, 7, 15, 10));
      expect(text).toContain("23:50");
      expect(text).toContain("07");
    } finally {
      setFormatPrefs("", "");
    }
  });
});

describe("the stored pane", () => {
  it("keeps the lane view's folds, cap and project across a reload, and only well-formed ones", () => {
    const stored = {
      kind: "sessions",
      showStopped: false,
      byLane: true,
      foldedLanes: ["done", "todo"],
      allTodo: true,
      laneProject: "github:o/r",
    };
    expect(validateStoredContent(stored)).toEqual(stored);
    expect(
      validateStoredContent({ kind: "sessions", showStopped: false, foldedLanes: [1, "Bad Name", "done", "done"], allTodo: "yes", laneProject: 7 }),
    ).toEqual({ kind: "sessions", showStopped: false, foldedLanes: ["done"] });
    expect(validateStoredContent({ kind: "sessions", showStopped: false, laneProject: "x".repeat(4097) })).toEqual({
      kind: "sessions",
      showStopped: false,
    });
  });

  it("keeps the lane grouping across a reload, and only a true one", () => {
    expect(validateStoredContent({ kind: "sessions", showStopped: false, byLane: true })).toEqual({
      kind: "sessions",
      showStopped: false,
      byLane: true,
    });
    expect(validateStoredContent({ kind: "sessions", showStopped: false, byLane: "yes" })).toEqual({
      kind: "sessions",
      showStopped: false,
    });
  });
});
