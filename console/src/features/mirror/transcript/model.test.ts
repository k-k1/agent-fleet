import { describe, expect, it } from "vitest";
import {
  splitProjectBlock,
  coalesceUserActions,
  composerHistory,
  foldParts,
  groupTurns,
  isNoise,
  latestContext,
  mergeTurns,
  parseCommand,
  mcpViaOf,
  peerIntentOf,
  peerSenderOf,
  spawnParentOf,
  STUDIO_SIGNAL_PREFIX,
  stripStudioSignal,
} from "./model.ts";
import type { Turn } from "./types.ts";

// This pipeline is the one render path both the mirror and the shared-session view go through,
// so a break here surfaces as the owner and the recipient seeing different conversations.

const user = (text: string, extra: Partial<Turn> = {}): Turn => ({ role: "user", text, ...extra });
const asst = (text: string, extra: Partial<Turn> = {}): Turn => ({ role: "assistant", text, ...extra });

describe("isNoise", () => {
  it("drops system-injected user rows and keeps real utterances", () => {
    expect(isNoise(user("<system-reminder>foo"))).toBe(true);
    expect(isNoise(user("  <bash-input>ls</bash-input>"))).toBe(true); // leading whitespace is ignored
    expect(isNoise(user("[Request interrupted by user for tool use]"))).toBe(true);
    expect(isNoise(user("これは普通の指示です"))).toBe(false);
  });

  it("never treats anything on the assistant side as noise", () => {
    expect(isNoise(asst("<system-reminder>これは本文の一部"))).toBe(false);
  });
});

describe("coalesceUserActions", () => {
  it("turns a `!` run into a bash block, absorbing its paired output turn", () => {
    const out = coalesceUserActions([
      user("<bash-input>ls -la</bash-input>"),
      user("<bash-stdout>a.txt\nb.txt</bash-stdout><bash-stderr>warn</bash-stderr>"),
      asst("見ました"),
    ]);
    expect(out).toHaveLength(2); // the output turn has been consumed
    expect(out[0].bash).toBe(true);
    expect(out[0].text).toBe("$ ls -la"); // plain text, for copying
    expect(out[0].parts).toEqual([{ kind: "bash", text: "ls -la", output: "a.txt\nb.txt", stderr: "warn" }]);
  });

  it("keeps a `!` run as a bash block even with no output turn", () => {
    const out = coalesceUserActions([user("<bash-input>pwd</bash-input>")]);
    expect(out).toHaveLength(1);
    expect(out[0].parts?.[0]).toEqual({ kind: "bash", text: "pwd", output: "", stderr: "" });
  });

  it("turns a `/` run into a cmd chip", () => {
    const out = coalesceUserActions([user("<command-name>/scout</command-name><command-args>--deep</command-args>")]);
    expect(out[0].cmd).toBe(true);
    expect(out[0].parts).toEqual([{ kind: "cmd", text: "/scout", info: "--deep" }]);
  });

  it("reads the name whatever the tag order, as a skill invocation logs it", () => {
    // Requiring the name first left this shape unparseable: isNoise dropped the turn whole, the
    // user-turn boundary went with it, and every following reply merged into one block.
    const t = user("<command-message>scout is running…</command-message><command-name>/scout</command-name>");
    expect(parseCommand(t)).toEqual({ name: "/scout", args: "" });
    expect(coalesceUserActions([t])[0].cmd).toBe(true);
  });

  it("drops the image studio's signal from the args", () => {
    const sig = STUDIO_SIGNAL_PREFIX + "v4 · draft changed → get_image_studio]";
    const t = user(`<command-name>/review</command-name><command-args>見て Open the following file(s) with the Read tool: \`/x/pasted/k/paste-1.png\`\n\n${sig}</command-args>`);
    expect(parseCommand(t)?.args).toBe("見て Open the following file(s) with the Read tool: `/x/pasted/k/paste-1.png`");
    expect(composerHistory([t])).toEqual(["/review 見て Open the following file(s) with the Read tool: `/x/pasted/k/paste-1.png`"]);
  });
});

describe("groupTurns", () => {
  it("keeps a saved Antigravity failure separate when its prompt is missing", () => {
    const error = { kind: "error", cause: "agy_executor_failure", text: "executor failed" };
    const failed = asst("", { idx: 5, parts: [error] });
    const neighbors = [asst("first", { idx: 1 }), asst("later", { idx: 9 })];
    const before = groupTurns([neighbors[0], failed, neighbors[1]]);
    const after = groupTurns([neighbors[0], { ...failed, parts: [{ kind: "tool", tool: "RUN_COMMAND" }, error] }, neighbors[1]]);
    expect(before.map((group) => group.idx)).toEqual([1, 5, 9]);
    expect(after.map((group) => group.idx)).toEqual([1, 5, 9]);
    expect(after[1].parts).toEqual([{ kind: "tool", tool: "RUN_COMMAND" }, error]);
  });

  it("folds consecutive same-role turns into one block, merging text and tokens", () => {
    const groups = groupTurns([
      asst("前半", { ts: "2026-08-13T10:00:00Z", outTok: 10, idx: 1 }),
      asst("後半", { ts: "2026-08-13T10:05:00Z", outTok: 5, inTok: 100, cacheRead: 20 }),
    ]);
    expect(groups).toHaveLength(1);
    expect(groups[0].text).toBe("前半\n\n後半");
    expect(groups[0].outTok).toBe(15); // output tokens are summed
    expect(groups[0].inTok).toBe(100); // input/cache take the last value
    expect(groups[0].ts).toBe("2026-08-13T10:00:00Z"); // ordering uses the start
    expect(groups[0].endTs).toBe("2026-08-13T10:05:00Z"); // the footer uses the end
  });

  it("starts a new block whenever the role changes", () => {
    expect(groupTurns([user("お願い"), asst("はい"), user("もう一度")])).toHaveLength(3);
  });

  it("keeps compact/bash/cmd blocks standalone, never merged with a neighbour", () => {
    for (const flag of ["compact", "bash", "cmd"] as const) {
      const groups = groupTurns([
        asst("前", { parts: [{ kind: "text", text: "前" }] }),
        asst("特殊", { [flag]: true, parts: [{ kind: "text", text: "特殊" }] }),
        asst("後", { parts: [{ kind: "text", text: "後" }] }),
      ]);
      expect(groups.map((g) => g.text)).toEqual(["前", "特殊", "後"]);
    }
  });

  it("drops noise and sidechain turns (delegation is shown as a card instead)", () => {
    const groups = groupTurns([user("<system-reminder>x"), asst("子の作業", { sidechain: true }), asst("答え")]);
    expect(groups).toHaveLength(1);
    expect(groups[0].text).toBe("答え");
  });

  it("synthesises one part from the text of an old Agent turn that has none", () => {
    expect(groupTurns([asst("本文だけ")])[0].parts).toEqual([{ kind: "text", text: "本文だけ" }]);
  });

  it("never folds a message from another session into the member's own prompt", () => {
    const peer = "[agent-fleet:peer from=sf4m4dt intent=answer reply=none] PR opened";
    // Absorbed mid-turn: claude injects both queued prompts as adjacent rows.
    const absorbed = groupTurns([user("実装役に伝えて", { idx: 1 }), user(peer, { idx: 2, source: "peer" })]);
    expect(absorbed.map((g) => [g.source, g.text])).toEqual([
      [undefined, "実装役に伝えて"],
      ["peer", peer],
    ]);
    // Still queued on the claude TUI route: neither row carries a source, only the envelope.
    const queued = groupTurns([user("実装役に伝えて", { pending: true }), user(peer, { queued: true })]);
    expect(queued.map((g) => g.text)).toEqual(["実装役に伝えて", peer]);
    // A claude-native cross-session message has no envelope, only the tag; spawn is the same case.
    for (const source of ["peer", "spawn"]) {
      expect(groupTurns([user("本文", { source }), user("続き")])).toHaveLength(2);
    }
    // Two peer messages are two messages, each with its own envelope to read.
    expect(groupTurns([user(peer), user(peer.replace("sf4m4dt", "abc123"))])).toHaveLength(2);
  });

  it("keeps a source such as operator across a same-role merge", () => {
    const groups = groupTurns([user("一言目"), user("二言目", { source: "operator" })]);
    expect(groups[0].source).toBe("operator");
  });
});

describe("groupTurns notice boundaries", () => {
  const notice = user("[agent-fleet:notice kind=watch reply=none] Checks completed", { source: "notice" });
  const member = user("Review the changes");

  it.each([
    { label: "notice then member", rows: [notice, member] },
    { label: "member then notice", rows: [member, notice] },
  ])("keeps delivered inputs separate: $label", ({ rows }) => {
    const turns = rows.map((row, i) => ({ ...row, idx: i + 1, anchorId: "codex-turn" }));
    const groups = groupTurns(turns);
    expect(groups.map(({ text, source, folded, firstIdx, lastRow, anchorId }) =>
      ({ text, source, folded, firstIdx, lastRow, anchorId }))).toEqual(
      turns.map(({ text, source, idx, anchorId }) =>
        ({ text, source, folded: 1, firstIdx: idx, lastRow: idx, anchorId })),
    );
  });

  it("keeps a pending member echo separate from a delivered notice", () => {
    const groups = groupTurns([{ ...notice, idx: 10 }, { ...member, idx: 1e9 + 1, pending: true }]);
    expect(groups.map((g) => [g.text, g.source, g.pending, g.lastRow])).toEqual([
      [notice.text, "notice", false, 10],
      [member.text, undefined, true, undefined],
    ]);
  });

  it("folds ordinary member rows even if one starts with a notice envelope", () => {
    const groups = groupTurns([user(notice.text!), member]);
    expect(groups.map((g) => [g.text, g.source])).toEqual([[notice.text + "\n\n" + member.text, undefined]]);
  });
});

describe("groupTurns breaks", () => {
  const rows = () => [
    asst("old", { ts: "2026-08-13T10:00:00Z", idx: 1 }),
    asst("new", { ts: "2026-08-13T12:00:00Z", idx: 2 }),
  ];
  it("keeps same-role rows in one block without a break", () => {
    expect(groupTurns(rows())).toHaveLength(1);
  });
  it("splits a block that spans a break, so a note can sit between the halves", () => {
    const g = groupTurns(rows(), [Date.parse("2026-08-13T11:00:00Z")]);
    expect(g.map((x) => x.text)).toEqual(["old", "new"]);
  });
  it("ignores a break outside the rows' span", () => {
    expect(groupTurns(rows(), [Date.parse("2026-08-13T09:00:00Z"), Date.parse("2026-08-13T13:00:00Z")])).toHaveLength(1);
  });
});

describe("foldParts", () => {
  it("groups consecutive tools into one toolrun and passes everything else through", () => {
    const items = foldParts([
      { kind: "text", text: "始めます" },
      { kind: "tool", tool: "Edit" },
      { kind: "tool", tool: "Edit" },
      { kind: "text", text: "できました" },
      { kind: "tool", tool: "Bash" },
    ]);
    expect(items.map((i) => i.kind)).toEqual(["part", "toolrun", "part", "toolrun"]);
    expect(items[1].kind === "toolrun" && items[1].tools).toHaveLength(2);
    // A lone tool becomes a toolrun too, so the caller only ever branches two ways.
    expect(items[3].kind === "toolrun" && items[3].tools).toHaveLength(1);
  });

  it("preserves the original ordering as an index", () => {
    const items = foldParts([{ kind: "tool" }, { kind: "text", text: "x" }]);
    expect(items[0].kind === "toolrun" && items[0].tools[0].i).toBe(0);
    expect(items[1].kind === "part" && items[1].i).toBe(1);
  });
});

describe("latestContext", () => {
  it("returns the newest assistant block that carries usage", () => {
    const groups = groupTurns([
      asst("古い", { inTok: 10, cacheRead: 1, ctxWindow: 200000, model: "old" }),
      user("次"),
      asst("新しい", { inTok: 50, cacheRead: 5, cacheCreate: 2, ctxWindow: 200000, model: "new" }),
    ]);
    expect(latestContext(groups)).toMatchObject({ fresh: 50, read: 5, create: 2, model: "new" });
  });

  it("is null when nothing recorded usage", () => {
    expect(latestContext(groupTurns([asst("記録なし")]))).toBeNull();
  });
});

describe("peerSenderOf", () => {
  it("reads the sending session name out of a peer envelope", () => {
    expect(peerSenderOf("[agent-fleet:peer from=build-api] お願い")).toBe("build-api");
    expect(peerSenderOf("ふつうの発話")).toBeNull();
  });

  it("still reads the name when the envelope grows more words", () => {
    // Pinning "]" straight after the name silently degraded the badge to the unnamed one the
    // moment intent/reply were added (docs/log/58 §58.14). This shape survives further additions.
    expect(
      peerSenderOf("[agent-fleet:peer from=build-api intent=request reply=only-if-blocked] 直して"),
    ).toBe("build-api");
  });
});

describe("mcpViaOf", () => {
  it("reads the connection name out of an mcp envelope, and nothing else", () => {
    expect(mcpViaOf("[agent-fleet:mcp via=Claude connection=grant_01 impl=claude.ai reply=none] 走らせて")).toBe("Claude");
    expect(mcpViaOf("[agent-fleet:peer from=build-api] 直して")).toBeNull();
    expect(mcpViaOf("自分で打った [agent-fleet:mcp via=x] 指示")).toBeNull();
  });

  it("keeps an mcp message out of the composer history and in its own bubble", () => {
    const env = "[agent-fleet:mcp via=Claude connection=g1 reply=none] 走らせて";
    expect(composerHistory([user(env), user("自分の指示")])).toEqual(["自分の指示"]);
    expect(composerHistory([user("[agent-fleet:mcp via=C connection=g reply=none] /compact")])).toEqual([]);
    const blocks = groupTurns([user("自分の指示"), user(env)]);
    expect(blocks).toHaveLength(2);
  });
});

describe("peerIntentOf", () => {
  it("reads the kind; unknown values and non-peer text give null", () => {
    expect(peerIntentOf("[agent-fleet:peer from=a intent=notice reply=none] 出た")).toBe("notice");
    expect(peerIntentOf("[agent-fleet:peer from=a intent=request reply=only-if-blocked] 直して")).toBe(
      "request",
    );
    expect(peerIntentOf("[agent-fleet:peer from=a] 旧い封筒")).toBeNull();
    expect(peerIntentOf("[agent-fleet:peer from=a intent=fyi] 未知")).toBeNull();
    expect(peerIntentOf("ふつうの発話")).toBeNull();
  });
});

describe("spawnParentOf", () => {
  it("reads the parent session out of a spawn envelope", () => {
    expect(spawnParentOf("[agent-fleet:spawn from=build-api] develop に rebase して")).toBe("build-api");
    expect(spawnParentOf("ふつうの発話")).toBeNull();
  });

  it("does not confuse a peer envelope for a spawn one", () => {
    // The two badges say different things: a peer message interrupts a session that already had
    // a user, a spawn envelope is the session's whole reason for existing.
    expect(spawnParentOf("[agent-fleet:peer from=build-api intent=request reply=none] 直して")).toBeNull();
    // The pre-intent peer envelope has the same shape as a spawn one apart from the word, so a
    // parser that matched the word loosely would badge every old peer turn as a spawn.
    expect(spawnParentOf("[agent-fleet:peer from=build-api] 直して")).toBeNull();
    expect(peerSenderOf("[agent-fleet:spawn from=build-api] 直して")).toBeNull();
  });

  it("ignores a name that is not a session name", () => {
    expect(spawnParentOf("[agent-fleet:spawn from=../etc] 直して")).toBeNull();
  });
});

describe("composerHistory", () => {
  it("keeps only what the user typed, oldest first, repeats folded", () => {
    const signal = "[studio v4 · 下書きが変わった · 新しい結果 2 → get_image_studio]";
    const history = composerHistory([
      user("最初の依頼"),
      asst("はい"),
      user("運用者からの指示", { source: "operator" }),
      user("定期実行のプロンプト", { source: "schedule" }),
      user("手動の定期実行", { source: "schedule-manual" }),
      user("continue", { source: "auto-resume" }),
      user("Discord から", { source: "discord" }),
      user("[agent-fleet:peer from=other intent=request reply=only-if-blocked] 直して", { source: "peer" }),
      user("[agent-fleet:peer from=other intent=notice] まだ印の無い peer"),
      user("[agent-fleet:spawn from=parent] 子への指示"),
      user("claude のネイティブ経路", { source: "peer", peerFrom: "other" }),
      user("This session is being continued from a previous conversation…", { compact: true }),
      user("サブエージェントへの指示", { sidechain: true }),
      user("<task-notification>done</task-notification>"),
      user("<system-reminder>x</system-reminder>"),
      user("<command-name>/review</command-name><command-args>123</command-args>"),
      user("<command-name>/compact</command-name>", { source: "schedule" }),
      user("背景を夜にして\n" + signal),
      user(signal),
      user("  最初の依頼  "),
      user("最初の依頼"),
    ]);
    expect(history).toEqual(["最初の依頼", "/review 123", "背景を夜にして", "最初の依頼"]);
  });
});

describe("stripStudioSignal", () => {
  const signal = "[studio v4 · 下書きが変わった · 新しい結果 2 → get_image_studio]";

  it("drops the trailing signal line and nothing else", () => {
    expect(stripStudioSignal("背景を夜にして\n" + signal)).toBe("背景を夜にして");
    expect(stripStudioSignal("背景を夜にして\n\n" + signal + "\n")).toBe("背景を夜にして");
    expect(stripStudioSignal(signal)).toBe("");
    // The member's own words: not the last line, or not a whole line.
    expect(stripStudioSignal(signal + "\nこれは本文")).toBe(signal + "\nこれは本文");
    expect(stripStudioSignal("本文 [studio v1]")).toBe("本文 [studio v1]");
    expect(stripStudioSignal("参考にして\n[studio lighting reference]")).toBe("参考にして\n[studio lighting reference]");
    expect(stripStudioSignal("[agent-fleet:peer from=a] 直して")).toBe("[agent-fleet:peer from=a] 直して");
  });

  it("never starts with '<', so isNoise cannot hide the message it rides on", () => {
    expect(STUDIO_SIGNAL_PREFIX.startsWith("<")).toBe(false);
    expect(isNoise(user("背景を夜にして\n" + signal))).toBe(false);
  });

  it("is gone from the rendered parts and the copied text; a signal-only turn disappears", () => {
    const groups = groupTurns([
      user("背景を夜にして\n" + signal, { parts: [{ kind: "text", text: "背景を夜にして\n" + signal }] }),
      asst("cfg を 5 に下げました。"),
      user(signal),
    ]);
    expect(groups.map((g) => g.role)).toEqual(["user", "assistant"]);
    expect(groups[0].text).toBe("背景を夜にして");
    expect(groups[0].parts).toEqual([{ kind: "text", text: "背景を夜にして" }]);
  });

  it("leaves an assistant turn alone", () => {
    const groups = groupTurns([asst("例:\n" + signal)]);
    expect(groups[0].text).toBe("例:\n" + signal);
  });
});

describe("mergeTurns", () => {
  it("replaces rather than stacks a resend of the same idx", () => {
    // opencode/codex re-send the assistant turn still growing on every poll, so a naive append
    // lines the same answer up over and over (seen in the shared view).
    const held = [user("お願い", { idx: 1 }), asst("考え中", { idx: 2 })];
    const merged = mergeTurns(held, [asst("考え中… できました", { idx: 2 })]);
    expect(merged).toHaveLength(2);
    expect(merged[1].text).toBe("考え中… できました");
  });

  it("appends a non-overlapping increment", () => {
    const merged = mergeTurns([user("A", { idx: 1 })], [asst("B", { idx: 2 })]);
    expect(merged.map((t) => t.text)).toEqual(["A", "B"]);
  });

  it("still sorts by ascending idx when a backward page overlaps (loading earlier messages)", () => {
    const held = [user("新しい", { idx: 10 }), asst("新しい返事", { idx: 11 })];
    const older = [user("古い", { idx: 4 }), asst("古い返事", { idx: 5 }), user("新しい", { idx: 10 })];
    const merged = mergeTurns(older, held);
    expect(merged.map((t) => t.idx)).toEqual([4, 5, 10, 11]);
  });

  it("returns the same array when nothing changed, so no re-render happens", () => {
    const held = [user("A", { idx: 1 })];
    expect(mergeTurns(held, [])).toBe(held);
    expect(mergeTurns(held, [user("A", { idx: 1 })])).toBe(held);
  });

  it("leaves turns without an idx (an old Agent) in arrival order", () => {
    const merged = mergeTurns([user("A")], [asst("B")]);
    expect(merged.map((t) => t.text)).toEqual(["A", "B"]);
  });
});

describe("splitProjectBlock", () => {
  const block = '[agent-fleet:project id=prj_1] This session belongs to a project.\nProject: "Shop"\n\nInstructions of the project:\nTest (/agent-fleet:project] both.\n[/agent-fleet:project]';
  it("takes the project's text off the task", () => {
    expect(splitProjectBlock(block + "\n\nLook at it.\nThen fix.")).toEqual({
      block: 'Project: "Shop"\n\nInstructions of the project:\nTest (/agent-fleet:project] both.',
      task: "Look at it.\nThen fix.",
    });
  });
  it("keeps the origin line of a coordinator's child in front of the task", () => {
    const line = "[agent-fleet:spawn from=s1abc]\n";
    expect(splitProjectBlock(line + block + "\n\nLook at it.").task).toBe(line + "Look at it.");
  });
  it("leaves every other text whole", () => {
    for (const text of ["", " plain", "see " + block, "[agent-fleet:spawn from=s1abc] " + block, "[agent-fleet:project id=prj_1] never closed"]) expect(splitProjectBlock(text)).toEqual({ block: "", task: text });
  });
});
