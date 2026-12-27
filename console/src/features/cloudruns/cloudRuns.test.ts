// The run line (ADR 0126): what a row shows, and what the parser keeps.
import { describe, expect, it } from "vitest";
import {
  providerLabel,
  cloudRunParts,
  cloudRunSummary,
  codexLaunches,
  foldedRuns,
  hideUnlinkedCodexCommands,
  parseCloudRuns,
  placeRuns,
  providerIcon,
  toolKey,
  type CloudRun,
} from "./cloudRunsModel.ts";
import { groupTurns } from "../mirror/transcript/model.ts";
import type { Group, Part, Turn } from "../mirror/transcript/types.ts";
import { t } from "../../lib/i18n/index.ts";

const base: CloudRun = {
  id: "1",
  provider: "aws",
  startedAt: "2026-10-30T12:00:00Z",
  profile: "prod-admin",
  account: "123456789012",
  role: "AdministratorAccess",
  region: "ap-northeast-1",
  program: "aws",
  service: "s3",
  operation: "ls",
};

describe("cloudRunParts", () => {
  it("names the identity and the command", () => {
    // The provider is the line's brand icon, not a word in the text.
    expect(cloudRunParts(base)).toEqual(["prod-admin", "123456789012 / AdministratorAccess", "ap-northeast-1", "aws s3 ls"]);
  });
  it("leaves the identity out of a brief line, and keeps the command and the outcome", () => {
    expect(cloudRunParts(base, true)).toEqual(["aws s3 ls"]);
    expect(cloudRunParts({ ...base, refused: "login_required" }, true)).toEqual(["aws s3 ls", t("cloudruns.refused_login_required")]);
  });
  it("names a chain's source", () => {
    expect(cloudRunParts({ ...base, source: "base" })).toContain(t("cloudruns.via", { source: "base" }));
  });
  it("says why a refused run did not start", () => {
    const p = cloudRunParts({ ...base, account: undefined, role: undefined, refused: "login_required" });
    expect(p.at(-1)).toBe(t("cloudruns.refused_login_required"));
    expect(cloudRunParts({ ...base, refused: "something new" }).at(-1)).toBe(t("cloudruns.refused_refused"));
  });
});

describe("parseCloudRuns", () => {
  it("keeps well-formed rows only", () => {
    expect(parseCloudRuns(undefined)).toEqual([]);
    expect(parseCloudRuns([base, null, { id: 1 }, { id: "x" }, "str"])).toEqual([base]);
  });
});

describe("an SSM pane's row (ADR 0126 decision 3)", () => {
  const ssm: CloudRun = { ...base, service: "ssm", operation: "start-session", target: "i-0abc", signIn: "corp", identityFromSettings: true };
  it("names the target and sign-in, and says the identity is from Settings, not confirmed", () => {
    const p = cloudRunParts(ssm);
    expect(p).toContain("aws ssm start-session");
    expect(p).toContain(t("cloudruns.target", { target: "i-0abc" }));
    expect(p).toContain(t("cloudruns.sign_in", { name: "corp" }));
    expect(p).toContain(t("cloudruns.from_settings"));
  });
  it("leaves the marker off an af-aws-exec run", () => {
    expect(cloudRunParts(base)).not.toContain(t("cloudruns.from_settings"));
  });
});

describe("confirm before use in a run's line (ADR 0126)", () => {
  it("says why a run was held, and flags an approval from outside the Console", () => {
    expect(cloudRunParts({ ...base, refused: "confirm_required" }).at(-1)).toBe(t("cloudruns.refused_confirm"));
    expect(cloudRunParts({ ...base, approvedOutsideConsole: true })).toContain(t("cloudruns.outside_console"));
  });
});

describe("a Google Cloud run's line", () => {
  const gcp: CloudRun = {
    id: "g",
    provider: "gcp",
    startedAt: "2026-10-30T12:00:00Z",
    profile: "dev",
    project: "my-project",
    principal: "dev@example.com",
    region: "asia-northeast1",
    program: "gcloud",
    exit: 0,
  };
  it("names the project and the account, and the exit status", () => {
    expect(cloudRunParts(gcp)).toEqual(["dev", "my-project / dev@example.com", "asia-northeast1", "gcloud", t("cloudruns.exit", { code: 0 })]);
  });
  it("names an impersonated service account with the account behind it", () => {
    expect(cloudRunParts({ ...gcp, impersonates: "sa@my-project.iam.gserviceaccount.com" })[1]).toBe(
      "my-project / " + t("cloudruns.impersonates", { sa: "sa@my-project.iam.gserviceaccount.com", by: "dev@example.com" }),
    );
  });
  it("uses the WS bar's brand icons", () => {
    expect(providerIcon("aws")).toBe("brand:aws");
    expect(providerIcon("gcp")).toBe("brand:gcp");
    expect(providerIcon("other")).toBe("cloud");
    expect(providerLabel("")).toBe("Cloud");
  });
});

describe("cloudRunSummary", () => {
  it("names one identity once and counts failures apart", () => {
    const s = cloudRunSummary([base, { ...base, id: "2" }, { ...base, id: "3", refused: "login_required" }]);
    expect(s.text).toBe("prod-admin · 123456789012 / AdministratorAccess · ap-northeast-1");
    expect(s.failed).toBe(1);
    expect(s.providers).toEqual(["aws"]);
  });
  it("lists the profiles of several identities, and counts a non-zero exit as a failure", () => {
    const s = cloudRunSummary([base, { ...base, id: "2", provider: "gcp", profile: "dev", exit: 2 }]);
    expect(s.text).toBe("prod-admin, dev");
    expect(s.failed).toBe(1);
    expect(s.providers).toEqual(["aws", "gcp"]);
  });
});

describe("placeRuns", () => {
  const T = (s: number) => new Date(Date.UTC(2026, 9, 30, 12, 0, s)).toISOString();
  const bash = (cmd: string, command?: string): Part => ({ kind: "tool", tool: "Bash", info: cmd, ...(command ? { command } : {}) });
  const block = (role: string, idx: number, parts: Part[], times: number[]): Group =>
    ({ role, idx, ts: T(times[0]), parts, partTs: times.map(T), origins: parts.map(() => "") }) as unknown as Group;
  const at = (s: number, extra: Partial<CloudRun> = {}): CloudRun => ({ ...base, id: "r" + s, startedAt: T(s), ...extra });

  const groups = [
    block("user", 0, [{ kind: "text", text: "deploy" }], [0]),
    block(
      "assistant",
      1,
      [
        { kind: "text", text: "ok" },
        bash("af-aws-exec --profile prod-admin --account 1 -- bash -c 'aws s3 ls'"),
        { kind: "tool", tool: "Read", info: "x" },
        bash("./deploy.sh"),
        bash("af-aws-exec --profile other -- aws sts get-caller-identity"),
      ],
      [1, 2, 3, 10, 20],
    ),
    block("user", 2, [{ kind: "text", text: "thanks" }], [40]),
  ];

  it("puts a run on the latest call before it that names the wrapper and its profile", () => {
    const p = placeRuns(groups, [at(5), at(25)]);
    // r5: the named call at 2 s. r25: the call at 20 s names another profile, so the named one
    // at 2 s still wins (a loop inside that call).
    expect(p.onTool.get(toolKey(1, 1))?.map((r) => r.id)).toEqual(["r5", "r25"]);
    expect(p.loose).toEqual([]);
  });
  it("matches the profile in the whole command when the label was cut", () => {
    const g = [
      groups[0],
      block("assistant", 1, [bash("af-aws-exec --account 123456789012 --region ap-northeast-1 …", "af-aws-exec --account 123456789012 --region ap-northeast-1 --profile prod-admin -- aws s3 ls"), bash("ls")], [1, 2]),
    ];
    expect(placeRuns(g, [at(3)]).onTool.get(toolKey(1, 0))).toHaveLength(1);
  });
  it("gives a run nothing names to the latest shell call (a script)", () => {
    const p = placeRuns(groups, [at(15, { profile: "script-profile" })]);
    expect(p.onTool.get(toolKey(1, 3))?.map((r) => r.id)).toEqual(["r15"]);
  });
  it("keeps AWS runs in the work trace when the latest Code Mode launch is opaque", () => {
    const opaque: Part = { kind: "tool", tool: "exec", info: '// @exec: {"yield_time_ms": 1}' };
    const wait: Part = { kind: "tool", tool: "wait", info: '{"cell_id":"1"}' };
    const older = bash("af-aws-exec --profile prod-admin -- aws s3 ls");
    const read: Part = { kind: "tool", tool: "Read", info: older.info };
    const g = [groups[0], block("assistant", 1, [older, opaque, wait, read, older], [1, 2, 3, 4, 5])];
    const p = placeRuns(g, [at(1), at(4), at(6)]);
    expect(p.onTool.get(toolKey(1, 0))?.map((r) => r.id)).toEqual(["r1"]);
    expect(p.onTool.get(toolKey(1, 4))?.map((r) => r.id)).toEqual(["r6"]);
    expect(p.inWork.get(1)?.map((r) => r.id)).toEqual(["r4"]);
    expect(p.loose).toEqual([]);
  });
  it("does not let a print-only cell mask an earlier AWS launch", () => {
    const call = bash("af-aws-exec --profile prod-admin -- aws s3 ls");
    const print: Part = { kind: "tool", tool: "exec", info: "// @exec:", noShell: true };
    const p = placeRuns([groups[0], block("assistant", 1, [call, print], [1, 2])], [at(3)]);
    expect(p.onTool.get(toolKey(1, 0))).toEqual([at(3)]);
    expect(p.inWork.size).toBe(0);
  });
  it("links two runs with the same profile to their own nested commands after wait", () => {
    const turns: Turn[] = [
      { role: "user", idx: 0, ts: T(0), text: "Run both" },
      { role: "assistant", idx: 1, ts: T(1), parts: [{ kind: "tool", tool: "exec", info: "// @exec:" }] },
      { role: "assistant", idx: 2, ts: T(4), parts: [{ kind: "tool", tool: "wait", info: '{"cell_id":"1"}' }] },
      { role: "assistant", idx: 3, ts: T(5), parts: [{ ...bash("./second.sh"), codexExecId: "exec-second" }] },
      { role: "assistant", idx: 4, ts: T(6), parts: [{ ...bash("./first.sh"), codexExecId: "exec-first" }] },
      { role: "assistant", idx: 5, ts: T(7), parts: [{ ...bash("ls"), codexExecId: "exec-other" }] },
    ];
    const first = at(2, { codexExecId: "exec-first" });
    const second = at(3, { codexExecId: "exec-second" });
    const runs = [first, second];

    const pending = placeRuns(groupTurns(turns.slice(0, 3)), runs);
    expect(pending.inWork.get(1)).toEqual(runs);

    const visible = hideUnlinkedCodexCommands(turns, runs);
    expect(visible.map((t) => t.idx)).toEqual([0, 1, 2, 3, 4]);
    const p = placeRuns(groupTurns(visible), runs);
    expect(p.onTool.get(toolKey(1, 2))).toEqual([second]);
    expect(p.onTool.get(toolKey(1, 3))).toEqual([first]);
    expect(p.inWork.size).toBe(0);
    expect(p.loose).toEqual([]);
  });
  it("does not substitute another shell when a recorded launch is missing or doubled", () => {
    const launch = { ...bash("./nested.sh"), codexExecId: "exec-first" };
    const named = bash("af-aws-exec --profile prod-admin -- aws s3 ls");
    const g = [groups[0], block("assistant", 1, [named, launch, launch], [1, 2, 3])];
    const runs = [at(4, { codexExecId: "exec-missing" }), at(5, { codexExecId: "exec-first" })];
    const p = placeRuns(g, runs);
    expect(p.onTool.size).toBe(0);
    expect(p.inWork.get(1)).toEqual(runs);
  });
  it.each([
    '"/opt/af-aws-exec" --list',
    "~/bin/af-aws-exec --list",
    "af-aws-exec --profile prod-admin --list",
    "af-aws-exec --list --profile prod-admin",
    "af-aws-exec --account=123456789012 --profile='prod-admin' --quiet --list",
    "sudo af-aws-exec --list",
  ])("does not attribute runs to the AWS probe %s", (cmd) => {
    const g = [groups[0], block("assistant", 1, [bash(cmd)], [1])];
    const p = placeRuns(g, [at(2), at(3, { profile: undefined })]);
    expect(p.onTool.size).toBe(0);
    expect(p.loose.map((r) => r.id)).toEqual(["r2", "r3"]);
  });
  it.each([
    "$HOME/bin/af-aws-exec --list",
    "af-aws-exec --profile prod-admin -- --list",
    "af-aws-exec --profile --list -- true",
    "af-aws-exec --list; af-aws-exec --profile prod-admin -- aws s3 ls",
    "af-aws-exec --profile prod-admin\n./deploy.sh # --list",
  ])("keeps shell calls that can record an AWS run as candidates (%s)", (cmd) => {
    const g = [groups[0], block("assistant", 1, [bash(cmd)], [1])];
    expect(placeRuns(g, [at(2)]).onTool.get(toolKey(1, 0))).toHaveLength(1);
  });
  it("leaves loose a run before any call, or in a block without row times", () => {
    const noTimes = groups.map((g) => ({ ...g, partTs: undefined })) as Group[];
    expect(placeRuns(groups, [at(1)]).loose).toHaveLength(1);
    expect(placeRuns(noTimes, [at(5)]).loose).toHaveLength(1);
    expect(placeRuns(groups, [at(5, { startedAt: "garbage" })]).loose).toHaveLength(1);
  });
  it("reads --profile=x, a quoted profile, and a profile with a dot literally", () => {
    // A later shell call: a named match lands on (1,0), the shell fallback would land on (1,1).
    const one = (cmd: string, profile: string) =>
      placeRuns([groups[0], block("assistant", 1, [bash(cmd), bash("ls")], [1, 2])], [at(3, { profile })]);
    expect(one("af-aws-exec --profile=dev -- aws s3 ls", "dev").onTool.get(toolKey(1, 0))).toHaveLength(1);
    expect(one('af-aws-exec --profile "dev" -- aws s3 ls', "dev").onTool.get(toolKey(1, 0))).toHaveLength(1);
    expect(one("af-aws-exec --profile 'a.b' -- aws s3 ls", "a.b").onTool.get(toolKey(1, 0))).toHaveLength(1);
    // "." is not a wildcard, and a longer profile is another profile: the run falls back to the
    // later shell call.
    const miss = (cmd: string, profile: string) =>
      placeRuns([groups[0], block("assistant", 1, [bash(cmd), bash("ls")], [1, 2])], [at(3, { profile })]);
    expect(miss("af-aws-exec --profile axb -- aws s3 ls", "a.b").onTool.get(toolKey(1, 1))).toHaveLength(1);
    expect(miss("af-aws-exec --profile dev2 -- aws s3 ls", "dev").onTool.get(toolKey(1, 1))).toHaveLength(1);
  });
  it("reads the wrapper quoted, or followed by an operator, as the command word", () => {
    for (const cmd of ['"af-aws-exec" --profile dev -- true', "x;af-aws-exec --profile dev -- true", "(af-aws-exec --profile dev -- true)"]) {
      const p = placeRuns([groups[0], block("assistant", 1, [bash(cmd), bash("ls")], [1, 2])], [at(3, { profile: "dev" })]);
      expect(p.onTool.get(toolKey(1, 0)), cmd).toHaveLength(1);
    }
    // A function definition runs nothing.
    const def = placeRuns([groups[0], block("assistant", 1, [bash("af-aws-exec() { :; } --profile dev"), bash("ls")], [1, 2])], [at(3, { profile: "dev" })]);
    expect(def.onTool.get(toolKey(1, 1))).toHaveLength(1);
  });
  it("needs the wrapper as a command word, not inside another name", () => {
    const g = [groups[0], block("assistant", 1, [bash("/opt/af-aws-exec --profile dev -- true"), bash("my-af-aws-exec --profile dev -- true")], [1, 2])];
    expect(placeRuns(g, [at(3, { profile: "dev" })]).onTool.get(toolKey(1, 0))).toHaveLength(1);
  });
  it("never attaches an SSM pane's start to a call", () => {
    expect(placeRuns(groups, [at(5, { identityFromSettings: true })]).loose).toHaveLength(1);
  });
  it("matches af-gcloud-exec for a Google Cloud run, never af-aws-exec", () => {
    const g = [
      groups[0],
      block("assistant", 1, [
        bash("af-gcloud-exec --profile dev --project p -- gcloud ls"),
        { kind: "tool", tool: "exec", info: "// @exec:" },
        bash("af-aws-exec --profile dev -- aws s3 ls"),
      ], [1, 2, 3]),
    ];
    const p = placeRuns(g, [at(5, { provider: "gcp", profile: "dev" }), at(6, { provider: "aws", profile: "dev" })]);
    expect(p.onTool.get(toolKey(1, 0))?.map((r) => r.id)).toEqual(["r5"]);
    expect(p.onTool.get(toolKey(1, 2))?.map((r) => r.id)).toEqual(["r6"]);
  });
});

// A background command from an earlier turn starts its run after the member has prompted again.
describe("placeRuns for a background command's run", () => {
  const T = (s: number) => new Date(Date.UTC(2026, 9, 30, 12, 0, s)).toISOString();
  const call = (tool: string, info: string): Part => ({ kind: "tool", tool, info });
  const bash = (info: string) => call("Bash", info);
  const block = (role: string, idx: number, parts: Part[], times: number[], extra: Partial<Group> = {}): Group =>
    ({ role, idx, ts: T(times[0]), parts, partTs: times.map(T), origins: parts.map(() => ""), ...extra }) as unknown as Group;
  const at = (s: number, extra: Partial<CloudRun> = {}): CloudRun => ({ ...base, id: "r" + s, startedAt: T(s), ...extra });
  const prompt = (idx: number, s: number, extra: Partial<Group> = {}) => block("user", idx, [{ kind: "text", text: "next" }], [s], extra);
  const reply = (idx: number, parts: Part[], times: number[]) => block("assistant", idx, parts, times);
  const where = (g: Group[], run: CloudRun) => {
    const p = placeRuns(g, [run]);
    return { onTool: [...p.onTool.keys()], inWork: [...p.inWork.keys()], loose: p.loose.length };
  };
  const launcher = reply(1, [bash("./wait-then-deploy.sh"), { kind: "text", text: "started" }], [1, 2]);

  it("takes the earlier call when the run started before the latest block's first call", () => {
    const g = [prompt(0, 0), launcher, prompt(2, 10), reply(3, [{ kind: "text", text: "checking" }, bash("ls")], [11, 20])];
    expect(where(g, at(15))).toEqual({ onTool: [toolKey(1, 0)], inWork: [], loose: 0 });
  });
  it("waits for a new prompt's reply even when the status reads idle", () => {
    // One poll can read the status before the turn starts and the run after it did.
    const asked = [prompt(0, 0), launcher, prompt(2, 10)];
    expect(where(asked, at(15))).toEqual({ onTool: [], inWork: [], loose: 1 });
    expect(where([...asked, reply(3, [bash("./deploy.sh")], [14])], at(15)).onTool).toEqual([toolKey(3, 0)]);
  });
  it("takes the nearest earlier block that has a call, and the named call inside it", () => {
    const older = reply(1, [bash("af-aws-exec --profile prod-admin -- true")], [1]);
    const nearer = reply(3, [bash("./deploy.sh")], [6]);
    const chat = reply(5, [{ kind: "text", text: "sure" }], [11]);
    expect(where([prompt(0, 0), older, prompt(2, 5), nearer, prompt(4, 10), chat], at(15)).onTool).toEqual([toolKey(3, 0)]);
    const both = reply(1, [bash("af-aws-exec --profile prod-admin -- true"), bash("ls")], [1, 2]);
    expect(where([prompt(0, 0), both, prompt(2, 10), reply(3, [{ kind: "text", text: "ok" }], [11])], at(15)).onTool).toEqual([toolKey(1, 0)]);
  });
  it.each([
    ["a subagent", { kind: "delegation", tool: "Agent", info: "check" } as Part, "aws"],
    ["an opaque Codex cell", call("exec", "// @exec:"), "aws"],
    ["an opaque Codex cell", call("exec", "// @exec:"), "gcp"],
  ])("takes nothing from an earlier turn that also ran %s, even a call naming the wrapper (%s, %s)", (_, other, provider) => {
    const wrapper = provider === "gcp" ? "af-gcloud-exec" : "af-aws-exec";
    const named = bash(wrapper + " --profile prod-admin -- true");
    const later = reply(3, [{ kind: "text", text: "ok" }], [11]);
    for (const parts of [[named, other], [other, named]]) {
      const g = [prompt(0, 0), launcher, prompt(2, 5), reply(3, parts, [6, 7]), prompt(4, 10), { ...later, idx: 5 }];
      expect(where(g, at(15, { provider }))).toEqual({ onTool: [], inWork: [], loose: 1 });
    }
  });
  it.each(["aws", "gcp"])("gives an earlier turn's run only to a tool that runs commands (%s)", (provider) => {
    const wrapper = provider === "gcp" ? "af-gcloud-exec" : "af-aws-exec";
    const search = call("Grep", wrapper + " --profile prod-admin");
    const print: Part = { kind: "tool", tool: "exec", info: 'text("' + wrapper + ' --profile prod-admin")', noShell: true };
    const later = reply(5, [{ kind: "text", text: "ok" }], [11]);
    const g = [prompt(0, 0), launcher, prompt(2, 5), reply(3, [search, print], [6, 7]), prompt(4, 10), later];
    expect(where(g, at(15, { provider })).onTool).toEqual([toolKey(1, 0)]);
    expect(where([prompt(0, 0), reply(1, [search], [1]), prompt(4, 10), later], at(15, { provider })).loose).toBe(1);
  });
  it("leaves a run right after the member's own ! command loose", () => {
    const own = prompt(2, 10, { bash: true });
    expect(where([prompt(0, 0), launcher, own], at(15))).toEqual({ onTool: [], inWork: [], loose: 1 });
  });
  it("does not move a Codex run that names its command onto an older call", () => {
    expect(where([prompt(0, 0), launcher, prompt(2, 10)], at(15, { codexExecId: "exec-1" }))).toEqual({ onTool: [], inWork: [], loose: 1 });
  });
  it("does not give the run to a Monitor that only watches, unless it names the wrapper", () => {
    const watching = [prompt(0, 0), launcher, prompt(2, 10), reply(3, [call("Monitor", "tail -f deploy.log")], [11])];
    expect(where(watching, at(15)).onTool).toEqual([toolKey(1, 0)]);
    const named = [prompt(0, 0), launcher, prompt(2, 10), reply(3, [call("Monitor", "af-aws-exec --profile prod-admin -- true")], [11])];
    expect(where(named, at(15)).onTool).toEqual([toolKey(3, 0)]);
  });
  it.each([
    ["a subagent", reply(3, [{ kind: "delegation", tool: "Agent", info: "check" }], [6]), {}],
    ["a Codex cell, for Google Cloud", reply(3, [call("exec", "// @exec:")], [6]), { provider: "gcp" }],
    ["a member's ! command", block("user", 3, [{ kind: "text", text: "./launch.sh &" }], [6], { bash: true }), {}],
  ])("stops at %s in a turn between", (_, between, extra) => {
    const g = [prompt(0, 0), launcher, prompt(2, 5), between, prompt(4, 10), reply(5, [{ kind: "text", text: "ok" }], [11])];
    expect(where(g, at(15, extra))).toEqual({ onTool: [], inWork: [], loose: 1 });
  });
  it("stops at a nested Codex command whose row the mirror hides", () => {
    const ls = { kind: "tool", tool: "exec_command", info: "ls" };
    const turns: Turn[] = [
      { role: "user", idx: 0, ts: T(0), text: "list" },
      { role: "assistant", idx: 1, ts: T(2), parts: [ls] },
      { role: "assistant", idx: 2, ts: T(3), parts: [{ ...ls, info: "./start.sh", codexExecId: "nested" }] },
      { role: "user", idx: 3, ts: T(5), text: "next" },
      { role: "assistant", idx: 4, ts: T(6), parts: [{ kind: "text", text: "ok" }] },
    ];
    const run = at(15, { provider: "gcp" });
    const place = (all: Turn[]) =>
      placeRuns(groupTurns(hideUnlinkedCodexCommands(all, [run])), [run], false, codexLaunches(all));
    expect(place(turns).loose).toHaveLength(1);
    // The window can begin inside the cell, with the hidden row ahead of every visible one.
    expect(place([turns[2], turns[1], ...turns.slice(3)].map((t, i) => (i < 2 ? { ...t, ts: T(i + 1) } : t))).loose).toHaveLength(1);
    // Without the command, the same turns give the run to the earlier call.
    expect(place(turns.filter((t) => t.idx !== 2)).onTool.size).toBe(1);
    // In the same millisecond as the prompt, the row order decides which side of it the row is on.
    const around = (hidden: number, prompted: number): Turn[] => [
      { role: "user", idx: prompted, ts: T(5), text: "go" },
      { ...turns[2], idx: hidden, ts: T(5) },
      { role: "assistant", idx: 3, ts: T(6), parts: [ls] },
      ...turns.slice(3).map((t, i) => ({ ...t, idx: 4 + i, ts: T(10 + i) })),
    ];
    const [asked, hidden, ...rest] = around(2, 1);
    expect(place([asked, hidden, ...rest]).loose).toHaveLength(1);
    const [later, earlier, ...tail] = around(1, 2);
    expect(place([earlier, later, ...tail]).onTool.size).toBe(1);
  });
  it("waits, mid-turn, until a row newer than the run shows its call is not still on the way", () => {
    const running = (g: Group[]) => placeRuns(g, [at(15)], true);
    const own = reply(3, [bash("./deploy.sh")], [14]);
    const before = [prompt(0, 0), launcher, prompt(2, 10)];
    // The poll carries the run before the reply's row: it must not sit on the old call meanwhile.
    expect(running(before).loose).toHaveLength(1);
    expect([...running([...before, own]).onTool.keys()]).toEqual([toolKey(3, 0)]);
    // A later prompt is no reply: the run's call may still be on the way.
    expect(running([...before, prompt(3, 20)]).loose).toHaveLength(1);
    // A later row without a call: the launch was an earlier one.
    const moved = [...before, reply(3, [{ kind: "text", text: "checking" }], [20])];
    expect([...running(moved).onTool.keys()]).toEqual([toolKey(1, 0)]);
  });
});

describe("foldedRuns", () => {
  const run = (id: string, s: number): CloudRun => ({ ...base, id, startedAt: "2026-10-30T12:00:0" + s + "Z" });
  const placement = {
    onTool: new Map([[toolKey(1, 0), [run("a", 3)]], [toolKey(1, 2), [run("b", 1)]], [toolKey(2, 0), [run("c", 1)]]]),
    inWork: new Map([[1, [run("w", 2)]]]),
    loose: [],
  };
  const ids = (parts: number[], work: boolean) => foldedRuns(placement, 1, parts, work).map((r) => r.id);
  it("counts the runs of the folded calls in start order, and the work trace's only when it is folded", () => {
    expect(ids([0, 1, 2], false)).toEqual(["b", "a"]);
    expect(ids([0, 1, 2], true)).toEqual(["b", "w", "a"]);
    expect(ids([1], false)).toEqual([]);
  });
});
