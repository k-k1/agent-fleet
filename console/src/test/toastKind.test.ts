// toast() defaults to the error kind, so a success or a plain notice raised without one is drawn
// as a failure: error icon, role="alert", a longer stay, an entry in the notification center.
// The default is kept (a forgotten failure must not pass for good news); this check holds the
// other side: a call that names no kind has to read as a failure from its own message. Anything
// else states its kind, "error" included.
import { describe, expect, it } from "vitest";
// `typescript-ast` is the alias of typescript@6 that still ships the compiler API (see siblingKeys.test.ts).
import ts from "typescript-ast";
import { readFileSync, readdirSync } from "node:fs";
import path from "node:path";

const SRC = path.resolve(__dirname, "..");

// The names a toast sink goes by. notify and say are how helpers outside React receive it.
const SINKS = new Set(["toast", "showToast", "notify", "say"]);
// Files where one of those names is something else (the OS notification).
const NOT_TOAST = new Set(["features/sessions/useSessionNotifications.ts"]);

// The failure word ends the key (give or take a variant suffix): "common.error_cleared" is news
// of a recovery, not a failure.
const FAILURE_KEY = /^err\.|(^|[._])(error|fail|failed|unreadable)(_msg|_network|_net|_http|_to)?$|(^|[._])err_$/;
// errText(), errDetail(), inboxErrorText(), restoreFailText(), takeRefusal() and the like.
const FAILURE_HELPER = /^err(Text|Detail)$|[Ee]rror|[Ff]ail|[Rr]efusal/;
const TRANSLATORS = new Set(["t", "tr", "tCount"]);


const MENTIONS_SINK = new RegExp(`\\b(${[...SINKS].join("|")})\\s*(\\?\\.)?\\(|\\buseToast\\b`);

const calleeName = (e: ts.Expression): string =>
  ts.isIdentifier(e) ? e.text : ts.isPropertyAccessExpression(e) ? e.name.text : "";

// A variable or property that says what it holds: failMsg, failedKey, provider.authFailed.
const FAILURE_NAME = /fail|error/i;

function keyReadsAsFailure(e: ts.Expression): boolean {
  if (ts.isStringLiteralLike(e)) return FAILURE_KEY.test(e.text);
  if (ts.isIdentifier(e)) return FAILURE_NAME.test(e.text);
  if (ts.isPropertyAccessExpression(e)) return FAILURE_NAME.test(e.name.text);
  if (ts.isParenthesizedExpression(e) || ts.isAsExpression(e)) return keyReadsAsFailure(e.expression);
  if (ts.isConditionalExpression(e)) return keyReadsAsFailure(e.whenTrue) && keyReadsAsFailure(e.whenFalse);
  if (ts.isBinaryExpression(e)) return keyReadsAsFailure(e.left) || keyReadsAsFailure(e.right);
  if (ts.isTemplateExpression(e)) {
    return FAILURE_KEY.test(e.head.text) || e.templateSpans.some((s) => FAILURE_KEY.test(s.literal.text));
  }
  return false;
}

/** Whether every message this expression can produce is visibly a failure. */
function readsAsFailure(e: ts.Expression): boolean {
  if (ts.isParenthesizedExpression(e) || ts.isAsExpression(e) || ts.isAwaitExpression(e)) {
    return readsAsFailure(e.expression);
  }
  if (ts.isConditionalExpression(e)) return readsAsFailure(e.whenTrue) && readsAsFailure(e.whenFalse);
  if (ts.isBinaryExpression(e)) {
    // A concatenation is a failure when any part says so. A fallback chain (`a || b`) is judged
    // by the fallback: it names what the message is about when the reply carried no text.
    if (e.operatorToken.kind === ts.SyntaxKind.PlusToken) return readsAsFailure(e.left) || readsAsFailure(e.right);
    return readsAsFailure(e.right);
  }
  if (ts.isIdentifier(e)) return FAILURE_NAME.test(e.text);
  if (ts.isTemplateExpression(e)) return e.templateSpans.some((s) => readsAsFailure(s.expression));
  if (ts.isCallExpression(e)) {
    const name = calleeName(e.expression);
    if (TRANSLATORS.has(name)) return e.arguments.length > 0 && keyReadsAsFailure(e.arguments[0]);
    return FAILURE_HELPER.test(name);
  }
  return false;
}

/** Whether the message and options of one call say what is being reported. */
function saysWhat(msg: ts.Expression, opts: ts.Expression | undefined): boolean {
  if (opts && ts.isParenthesizedExpression(opts)) return saysWhat(msg, opts.expression);
  // Every branch counts: `ok ? undefined : { kind: "success" }` leaves the success to the default.
  if (opts && ts.isConditionalExpression(opts)) return saysWhat(msg, opts.whenTrue) && saysWhat(msg, opts.whenFalse);
  if (opts && ts.isObjectLiteralExpression(opts)) {
    const kind = opts.properties.find(
      (p) => p.name && (ts.isIdentifier(p.name) || ts.isStringLiteral(p.name)) && p.name.text === "kind",
    );
    if (kind && (!ts.isPropertyAssignment(kind) || isDefined(kind.initializer))) return true;
  } else if (opts && !isUndefined(opts)) {
    return true; // options built elsewhere
  }
  return readsAsFailure(msg);
}

const isUndefined = (e: ts.Expression) => ts.isIdentifier(e) && e.text === "undefined";

/** Whether a kind's value names one in every branch. */
function isDefined(e: ts.Expression): boolean {
  if (ts.isParenthesizedExpression(e) || ts.isAsExpression(e)) return isDefined(e.expression);
  if (ts.isConditionalExpression(e)) return isDefined(e.whenTrue) && isDefined(e.whenFalse);
  if (ts.isBinaryExpression(e)) {
    // `ready && "success"` is undefined whenever `ready` is.
    const fallback = [ts.SyntaxKind.BarBarToken, ts.SyntaxKind.QuestionQuestionToken].includes(e.operatorToken.kind);
    return fallback && isDefined(e.right);
  }
  return !isUndefined(e) && !ts.isVoidExpression(e);
}

/** The names a file binds the hook's sink to, on top of the usual ones. */
function sinkNames(sf: ts.SourceFile): Set<string> {
  const names = new Set(SINKS);
  const walk = (n: ts.Node) => {
    if (
      ts.isVariableDeclaration(n) &&
      ts.isIdentifier(n.name) &&
      n.initializer &&
      ts.isCallExpression(n.initializer) &&
      calleeName(n.initializer.expression) === "useToast"
    ) {
      names.add(n.name.text);
    }
    ts.forEachChild(n, walk);
  };
  walk(sf);
  return names;
}

/** Lines of the calls in `text` that would be drawn as errors without saying they are failures. */
function offendersIn(file: string, text: string): string[] {
  // A file that mentions no sink has nothing to parse; parsing every source took longer than the
  // default test timeout on a loaded host.
  if (!MENTIONS_SINK.test(text)) return [];
  const sf = ts.createSourceFile(file, text, ts.ScriptTarget.Latest, true);
  const names = sinkNames(sf);
  const out: string[] = [];
  const walk = (n: ts.Node) => {
    if (ts.isCallExpression(n)) {
      const bare = ts.isIdentifier(n.expression);
      const name = calleeName(n.expression);
      // `deps.say(…)` and `x.notify()` are other things; only toast travels as a member.
      const sink = bare ? names.has(name) : name === "toast" || name === "showToast";
      const [msg, opts] = n.arguments;
      if (sink && msg && !ts.isSpreadElement(msg) && !saysWhat(msg, opts)) {
        const line = sf.getLineAndCharacterOfPosition(n.getStart()).line + 1;
        out.push(`${file}:${line} ${n.getText().replace(/\s+/g, " ")}`);
      }
    }
    ts.forEachChild(n, walk);
  };
  walk(sf);
  return out;
}

function sources(dir: string, out: string[] = []): string[] {
  for (const e of readdirSync(dir, { withFileTypes: true })) {
    const p = path.join(dir, e.name);
    if (e.isDirectory()) sources(p, out);
    else if (/\.tsx?$/.test(e.name) && !/\.test\.tsx?$/.test(e.name)) out.push(p);
  }
  return out;
}

describe("toast kinds", () => {
  it("tells a kindless failure from a kindless success", () => {
    const bad = [
      `toast(tr("limits.saved"));`,
      `toast(msg);`,
      `toast(failed ? t("clean.run_done", { done }) : t("clean.run_done_ok", { done }));`,
      `notify(t("handoff.launch_recovered", { name }));`,
      `say(t("memo.start_draft_saved"), { duration: 0 });`,
      `toast(t(ok ? "memo.copied" : "common.copy_failed"));`,
      `toast(t(ok ? "memo.copied" : "common.copy_failed"), ok ? undefined : { kind: "success" });`,
      `toast(tr("limits.saved"), undefined);`,
      `toast(tr("limits.saved"), { kind: undefined });`,
      `toast?.(tr("limits.saved"));`,
      `const announce = useToast(); announce(tr("limits.saved"));`,
      `toast(t("common.error_cleared"));`,
      `toast(tr("limits.saved"), { kind: ok ? undefined : "error" });`,
      `toast(tr("limits.saved"), { kind: (undefined) });`,
      `toast(tr("limits.saved"), { kind: ready && "success" });`,
      `const announce: ReturnType<typeof useToast> = useToast(); announce(tr("limits.saved"));`,
    ];
    for (const src of bad) expect(offendersIn("x.ts", src), src).toHaveLength(1);
    const good = [
      `toast(tr("common.save_failed"));`,
      `toast(errText(res.error));`,
      `toast(res.message || tr("mirror.send_failed"));`,
      `toast(failMsg + err.message);`,
      `toast(tr(\`agents.\${kind}_install_failed\`));`,
      `toast(tr("common.save_failed_msg", { msg }), { duration: 0 });`,
      `toast(why ? \`\${tr("common.save_failed")}: \${why}\` : tr("common.save_failed"));`,
      `toast(tr("limits.saved"), { kind: "success" });`,
      `deps.say(feedback);`,
      `toast(tr("limits.saved"), { "kind": "success" });`,
      `toast(tr("x.saved"), ok ? { kind: "success" } : { kind: "warn" });`,
      `toast(tr("x.saved"), { kind: ok ? "success" : "warn" });`,
    ];
    for (const src of good) expect(offendersIn("x.ts", src), src).toEqual([]);
  });

  it("finds no call under src that states no kind for something other than a failure", () => {
    const files = sources(SRC);
    expect(files.length).toBeGreaterThan(500);
    const offenders = files.flatMap((f) => {
      const rel = path.relative(SRC, f);
      return NOT_TOAST.has(rel) ? [] : offendersIn(rel, readFileSync(f, "utf8"));
    });
    expect(offenders).toEqual([]);
  }, 60_000);
});
