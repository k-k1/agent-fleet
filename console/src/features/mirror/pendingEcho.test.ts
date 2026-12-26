import { describe, expect, it } from "vitest";
import { echoLanded, echoNeedsResync, ECHO_RESYNC_MS, newMessageID, withoutDiscarded, withoutRemoved, withoutStoppedEcho } from "./pendingEcho.ts";

const notNoise = () => false;

describe("echoLanded", () => {
  it("a normal send resolves against the real turn that follows it", () => {
    expect(echoLanded({ text: "確認して", sinceIdx: 10 }, [{ role: "user", text: "確認して", idx: 11 }], notNoise)).toBe(true);
  });

  it("a pasted send resolves against claude's copy with the invisible characters removed", () => {
    const sent = "AAC と同じ規則にして\r\n\u00a0\r\n今の状態\t求められる\u200b確認";
    const logged = "AAC と同じ規則にして\n\u00a0\n今の状態\t求められる確認";
    const turns = [{ role: "user", text: logged, idx: 11 }];
    expect(echoLanded({ text: sent, sinceIdx: 10, cleansInvisible: true }, turns, notNoise)).toBe(true);
  });

  it("an echo of a CLI that keeps invisible characters needs them in the turn", () => {
    // codex logs "a\u2028b" as sent: the second, still pending "ab" must not land on it.
    const turns = [{ role: "user", text: "a\u2028b", idx: 11 }];
    expect(echoLanded({ text: "a\u2028b", sinceIdx: 10 }, turns, notNoise)).toBe(true);
    expect(echoLanded({ text: "ab", sinceIdx: 10 }, turns, notNoise)).toBe(false);
  });

  it("a turn does not land the echo of a prompt that differs from it only in whitespace", () => {
    // Sends made before the transcript moves share one sinceIdx; only "a b" has been logged.
    const turns = [{ role: "user", text: "a b", idx: 11 }];
    expect(echoLanded({ text: "a b", sinceIdx: 10, cleansInvisible: true }, turns, notNoise)).toBe(true);
    for (const other of ["ab", "a\nb", "a  b", " a\tb"]) {
      expect(echoLanded({ text: other, sinceIdx: 10, cleansInvisible: true }, turns, notNoise)).toBe(false);
    }
  });

  it("an image studio send resolves against its turn, which still carries the studio signal line", () => {
    const signal = "[studio v4 · draft changed → get_image_studio]";
    const turn = { role: "user", text: `1-b, 2 発光する感じ\n\n${signal}`, idx: 11 };
    expect(echoLanded({ text: "1-b, 2 発光する感じ", sinceIdx: 10 }, [turn], notNoise)).toBe(true);
  });

  it("a managed Codex image marker resolves via the attachment path", () => {
    const path = "/home/dev/.cache/agent-fleet/pasted/sid/paste-1.png";
    const actual = `確認して <image name=[Image #1] path="${path}">`;
    // Even when app-server materializes the image in a separate response_item, an echo must
    // not stay Pending once the real turn is visible.
    expect(echoLanded({ text: "確認して", sinceIdx: 99, attachmentPaths: [path] }, [{ role: "user", text: actual, idx: 42 }], notNoise)).toBe(true);
  });

  it("a managed muse image send resolves against its turn, which carries the bare paths", () => {
    const path = "/home/dev/.cache/agent-fleet/pasted/sid/paste-1.png";
    const turn = { role: "user", text: `確認して ${path}`, idx: 11 };
    expect(echoLanded({ text: "確認して", sinceIdx: 10, attachmentPaths: [path] }, [turn], notNoise)).toBe(true);
  });

  it("does not resolve on a different attachment or an earlier turn with the same text", () => {
    expect(
      echoLanded(
        { text: "確認して", sinceIdx: 99, attachmentPaths: ["/pasted/sid/paste-new.png"] },
        [{ role: "user", text: "確認して <image path=\"/pasted/sid/paste-old.png\">", idx: 42 }],
        notNoise,
      ),
    ).toBe(false);
  });

  // A slash command is recorded not as the raw "/model opus" but as <command-name>…</command-name>,
  // which isNoise hides. Text matching would leave it Pending forever, so commandTurnName resolves it.
  const cmdNoise = (t: { text?: string }) => (t.text || "").replace(/^\s+/, "").startsWith("<command-name>");

  it("a slash command resolves against its <command-name> turn", () => {
    expect(
      echoLanded(
        { text: "/model opus", sinceIdx: 10 },
        [{ role: "user", text: "<command-name>/model</command-name><command-args>opus</command-args>", idx: 11 }],
        cmdNoise,
      ),
    ).toBe(true);
  });

  it("resolves by command name even when a sentence follows the slash-command line", () => {
    // A prompt whose first line is the command and whose real turn carries only <command-name>.
    expect(
      echoLanded(
        { text: "/model opus\n続けて", sinceIdx: 10 },
        [{ role: "user", text: "<command-name>/model</command-name><command-args>opus</command-args>", idx: 11 }],
        cmdNoise,
      ),
    ).toBe(true);
  });

  it("resolves against a skill-shaped command turn (<command-message> first)", () => {
    // A skill invocation reverses the tag order and puts <command-message> first (measured on
    // 2.1.215); assuming name-first leaves the echo Pending forever.
    expect(
      echoLanded(
        { text: "/scout", sinceIdx: 10 },
        [{ role: "user", text: "<command-message>scout</command-message>\n<command-name>/scout</command-name>", idx: 11 }],
        (t) => (t.text || "").replace(/^\s+/, "").startsWith("<command-message>"),
      ),
    ).toBe(true);
  });

  it("does not resolve against a command turn from before the send", () => {
    expect(
      echoLanded(
        { text: "/model opus", sinceIdx: 20 },
        [{ role: "user", text: "<command-name>/model</command-name>", idx: 11 }],
        cmdNoise,
      ),
    ).toBe(false);
  });

  it("does not resolve against a turn for a different command", () => {
    expect(
      echoLanded(
        { text: "/model opus", sinceIdx: 10 },
        [{ role: "user", text: "<command-name>/clear</command-name>", idx: 11 }],
        cmdNoise,
      ),
    ).toBe(false);
  });

  it("text starting with '/' with no real command turn falls back to the plain text match", () => {
    // Plain text that merely starts with "/" (not a command) must not be hidden by mistake.
    expect(echoLanded({ text: "/etc/hosts を見て", sinceIdx: 10 }, [], notNoise)).toBe(false);
  });

  // When codex managed refuses turn/start with an error (measured with the usage limit
  // exhausted), no turn is created at all and the user's prompt never reaches the rollout. The
  // synthetic error turn (driver.go managedEnrich) therefore also resolves the echo on the
  // assistant side.
  it("resolves against an assistant error turn after the send (turn/start refused, so there is no user turn)", () => {
    expect(
      echoLanded(
        { text: "続けて", sinceIdx: 10 },
        [{ role: "assistant", idx: 11, parts: [{ kind: "error" }] }],
        notNoise,
      ),
    ).toBe(true);
  });

  it("does not resolve against an error turn from before the send", () => {
    expect(
      echoLanded({ text: "続けて", sinceIdx: 20 }, [{ role: "assistant", idx: 11, parts: [{ kind: "error" }] }], notNoise),
    ).toBe(false);
  });

  it("keeps an echo pending when an Antigravity failure is backfilled after the send", () => {
    const error = { role: "assistant", idx: 11, parts: [{ kind: "error", cause: "agy_executor_failure" }] };
    const echo = { text: "continue", sinceIdx: 10 };
    expect(echoLanded(echo, [error], notNoise)).toBe(false);
    expect(echoLanded(echo, [error, { role: "user", idx: 18, text: echo.text }], notNoise)).toBe(true);
  });

  // claude logs a mistyped slash command only as a CLI warning (errors.go cliWarning). It settles
  // that command's echo, but not a plain prompt sent in the same window, which is still coming.
  it("resolves a slash-command echo against a CLI warning, and only that", () => {
    const warning = [
      { role: "assistant", idx: 11, parts: [{ kind: "error", cause: "cli_warning" }] },
      { role: "assistant", idx: 12, parts: [{ kind: "error", cause: "cli_warning" }] },
    ];
    expect(echoLanded({ text: "/issue_to_pr 通しで2827", sinceIdx: 10 }, warning, notNoise)).toBe(true);
    expect(echoLanded({ text: "続けて", sinceIdx: 10 }, warning, notNoise)).toBe(false);
  });

  it("does not resolve against an assistant turn whose parts are not errors", () => {
    expect(
      echoLanded({ text: "続けて", sinceIdx: 10 }, [{ role: "assistant", idx: 11, parts: [{ kind: "text" }] }], notNoise),
    ).toBe(false);
  });
});

describe("echoNeedsResync", () => {
  // When the real turn never reaches the client (e.g. the Agent counted a half-written line as
  // one line and moved the cursor past it), there is nothing to match the text against and the
  // echo stays Pending forever. After a fixed delay, ask for one full re-read to fill the hole so
  // the echo can resolve.
  const now = 1_000_000;

  it("does not re-read right after the send", () => {
    expect(echoNeedsResync({ text: "x", sinceIdx: 0, at: now - 1000 }, now)).toBe(false);
  });

  it("re-reads once the echo has been unresolved for the whole window", () => {
    expect(echoNeedsResync({ text: "x", sinceIdx: 0, at: now - ECHO_RESYNC_MS }, now)).toBe(true);
  });

  it("re-reads only once, not on every poll", () => {
    expect(echoNeedsResync({ text: "x", sinceIdx: 0, at: now - 60000, resyncedAt: now - 30000 }, now)).toBe(false);
  });

  it("an older echo with no send time is out of scope", () => {
    expect(echoNeedsResync({ text: "x", sinceIdx: 0 }, now)).toBe(false);
  });
});

describe("the first instruction at launch (launchSeed's display echo)", () => {
  // Delivery happens on the Agent side (create's initial_prompt / when_ready) and the mirror only
  // shows the text that was sent, so by the time the echo appears the real turn may already be in
  // the transcript (fast delivery, or the pane opened later). Taking the anchor from newestIdx()
  // then never satisfies idx > sinceIdx and the echo stays Pending until a reload - which showed
  // up as the same instruction appearing twice with one stuck Pending, because a pane is keyed by
  // cell, so the session can be swapped while the previous session's transcript is still held and
  // the anchor becomes another session's last idx. sinceIdx=-1 always resolves.
  it("resolves even against a real turn that was already there before the echo", () => {
    expect(echoLanded({ text: "検討して", sinceIdx: -1 }, [{ role: "user", text: "検討して", idx: 7 }], notNoise)).toBe(true);
  });

  it("cannot resolve when the anchor came from a previous session (the regression shape)", () => {
    expect(echoLanded({ text: "検討して", sinceIdx: 500 }, [{ role: "user", text: "検討して", idx: 7 }], notNoise)).toBe(false);
  });

  // The first turn's text need not equal what was sent: a delivery retry once typed the prompt
  // a second time behind a draft claude had held, and the doubled turn left this echo Pending
  // forever — read as a third send.
  it("resolves against a first turn whose text differs from the sent one", () => {
    const doubled = [{ role: "user", text: "検討して\n検討して", idx: 3 }];
    expect(echoLanded({ text: "検討して", sinceIdx: -1, launch: true }, doubled, notNoise)).toBe(true);
    expect(echoLanded({ text: "検討して", sinceIdx: -1 }, doubled, notNoise)).toBe(false);
  });

  it("does not resolve on a noise turn or before any user turn", () => {
    const e = { text: "検討して", sinceIdx: -1, launch: true };
    expect(echoLanded(e, [{ role: "user", text: "<command-name>/model</command-name>", idx: 1 }], () => true)).toBe(false);
    expect(echoLanded(e, [{ role: "assistant", text: "…", idx: 1 }], notNoise)).toBe(false);
  });
});

describe("withoutStoppedEcho (issue #3290)", () => {
  const e = (id: number, text: string, launch = false) => ({ id, text, sinceIdx: 0, launch });
  it("drops the stopped prompt's echo that existed at the stop", () => {
    const out = withoutStoppedEcho([e(1, "a"), e(2, "P")], "P", new Set([1, 2]));
    expect(out.map((x) => x.id)).toEqual([1]);
  });
  it("keeps an echo of the same text sent while the stop was in flight", () => {
    const echoes = [e(5, "P")];
    expect(withoutStoppedEcho(echoes, "P", new Set([1, 2]))).toBe(echoes);
  });
  it("drops only the newest matching echo from before the stop", () => {
    const out = withoutStoppedEcho([e(1, "P"), e(2, "P"), e(3, "P")], "P", new Set([1, 2]));
    expect(out.map((x) => x.id)).toEqual([1, 3]);
  });
  it("leaves the launch echo alone", () => {
    const echoes = [e(1, "P", true)];
    expect(withoutStoppedEcho(echoes, "P", new Set([1]))).toBe(echoes);
  });
});

describe("picking the echo when two differ only in what claude strips", () => {
  const e = (id: number, text: string, cleansInvisible = true) => ({ id, text, sinceIdx: 0, cleansInvisible });
  it("a discard sweeps the echo with exactly its text, not the first lenient match", () => {
    const out = withoutDiscarded([e(1, "x\u200by"), e(2, "xy")], [{ id: "q", text: "xy" }]);
    expect(out.map((x) => x.id)).toEqual([1]);
  });
  it("a discard still sweeps an echo it matches only leniently", () => {
    expect(withoutDiscarded([e(1, "x\u200by")], [{ id: "q", text: "xy" }])).toEqual([]);
  });
  it("a stop drops the echo with exactly its text, not the newer lenient match", () => {
    const out = withoutStoppedEcho([e(1, "xy"), e(2, "x\u200by")], "xy", new Set([1, 2]));
    expect(out.map((x) => x.id)).toEqual([2]);
  });
  it("a stop takes back claude's cleaned copy of a pasted prompt", () => {
    expect(withoutStoppedEcho([e(1, "x\u200by")], "xy", new Set([1]))).toEqual([]);
  });
  it("a discard leaves an echo of another CLI that differs only in invisible characters", () => {
    const echoes = [e(1, "x\u2028y", false)];
    expect(withoutDiscarded(echoes, [{ id: "q", text: "xy" }])).toBe(echoes);
  });
});

describe("a Pi /skill: echo", () => {
  const block = (name: string) => `<skill name="${name}" location="/s/${name}/SKILL.md">\nReferences are relative to /s/${name}.\n\nbody\n</skill>`;
  const echo = { text: "/skill:af-aws list the profiles", sinceIdx: 0 };
  it("lands on the turn Pi logs: the skill file's text, then the args", () => {
    for (const text of [block("af-aws") + "\n\nlist the profiles", block("af-aws")]) {
      expect(echoLanded(echo, [{ role: "user", text, idx: 1 }], notNoise)).toBe(true);
    }
  });
  it("does not land on another skill's turn, or on a message that only quotes a block", () => {
    expect(echoLanded(echo, [{ role: "user", text: block("af-gcp"), idx: 1 }], notNoise)).toBe(false);
    expect(echoLanded(echo, [{ role: "user", text: "see " + block("af-aws"), idx: 1 }], notNoise)).toBe(false);
  });
});

describe("echoes and queue entries under a Console id", () => {
  const e = (id: number, messageID: string, extra: object = {}) => ({ id, text: "look", sinceIdx: 0, messageID, ...extra });
  const [a, b] = [newMessageID(), newMessageID()];
  it("a discard sweeps the echo with that id, not the first with the same text", () => {
    expect(withoutDiscarded([e(1, a), e(2, b)], [{ id: b, text: "look" }]).map((x) => x.id)).toEqual([1]);
  });
  it("a discard sweeps an unconfirmed echo it names by id: it did arrive", () => {
    expect(withoutDiscarded([e(1, a, { resend: { prompt: "look" } })], [{ id: a, text: "look" }])).toEqual([]);
  });
  it("another tab's entry with the same text takes nothing", () => {
    const echoes = [e(1, a)];
    expect(withoutDiscarded(echoes, [{ id: b, text: "look" }])).toBe(echoes);
    expect(withoutRemoved(echoes, { id: b, text: "look" })).toBe(echoes);
  });
  it("removing an entry drops the echo with its id", () => {
    expect(withoutRemoved([e(1, a), e(2, b)], { id: b, text: "look" }).map((x) => x.id)).toEqual([1]);
  });
});
