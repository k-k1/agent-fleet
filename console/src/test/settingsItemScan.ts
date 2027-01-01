// Finds the controls of the settings dialogs in the source, and whether each one sits under an element
// that names an entry of the settings list (features/settings/items). The coverage test runs it over
// the real tree; it takes the source through a reader so a test can hand it a changed copy.
//
// Read from the source, not from a rendered page: most controls are drawn only in some state (a
// connection, a running workspace, a deployment feature), and a test that renders one state would
// call the others covered.
//
// How it follows the page: a control or a component use inside an element with `data-settings-item`
// is covered. One outside is the enclosing component's, and is covered only if every way from the
// dialog to that component passes such an element. Markup kept in a local (`const form = <div>…`, a
// render helper) counts where the local is used, not where it is written.
import ts from "typescript-ast";
import { dirname, join } from "node:path/posix";

export const ITEM_ATTR = "data-settings-item";

const NATIVE = new Set(["input", "select", "textarea", "button"]);
// The shared on/off, choice, slider and order controls. Each is a setting with a value, so an entry
// that stands for a whole form (values "none") does not cover it: a new switch dropped into a
// connection card still needs its own entry.
const VALUE_CONTROLS = "features/settings/parts/controls.tsx";
// Shared parts are reported where they are used, not inside their own file.
const isShared = (file: string) => file.startsWith("ui/") || file.startsWith("features/settings/parts/");

/** What an entry covers: "value" is one setting and so one control, "list" one setting edited with
 *  several, "area" a form or action. */
export type Cover = "value" | "list" | "area";

export interface Finding {
  /** `<file>#<top-level declaration>`, with `/<local>` for markup kept in a local; the file is
   *  relative to src/. */
  at: string;
  line: number;
  /** The control's opening tag as written, whitespace collapsed. */
  source: string;
  /** The declarations from the page's component down to `at`. */
  path: string[];
}

export interface ScanOptions {
  read: (file: string) => string | undefined;
  /** The files that switch between pages by section; pages() takes one of them. All are named up
   *  front, because a file is read once and its pages have to be told apart then. */
  dialogs: ReadonlySet<string>;
  /** What the entry (or entries, for a pattern) behind an id covers; undefined for an unknown id. */
  coverOf: (id: RegExp) => Cover | undefined;
  /** Files whose controls are not part of settings: a dialog's own buttons, a viewer. */
  skip: ReadonlySet<string>;
  /** Components (`file#name`) that edit one value with several controls. */
  single: ReadonlySet<string>;
  /** Files loaded on demand that draw nothing. Any other `import()` is a problem: it can bring a
   *  component the scan does not see. */
  loads: ReadonlySet<string>;
}

interface Anchor {
  id: RegExp;
  text: string;
  at: string;
}

interface Edge {
  to: string;
  cover: Cover | null;
  line: number;
  source: string;
  jsx: boolean;
}

/** An element whose entry is one value. */
interface ValueSpot {
  el: ts.JsxElement | ts.JsxSelfClosingElement;
  sf: ts.SourceFile;
  names: ReadonlyMap<string, string>;
  text: string;
  at: string;
}

interface Decl {
  body: ts.Node;
  sf: ts.SourceFile;
  names: ReadonlyMap<string, string>;
  leaves: { line: number; source: string; cover: Cover | null }[];
  edges: Edge[];
  anchors: Anchor[];
}

interface Module {
  decls: Map<string, Decl>;
  /** Exported name -> `file#name` for a re-export. */
  reexports: Map<string, string>;
  anchors: Anchor[];
  problems: string[];
  values: ValueSpot[];
}

/** A shared part handing its own prop down; the id is checked where the part is used. */
const handsDown = (file: string, attr: ts.JsxAttribute) =>
  isShared(file) && !!attr.initializer && ts.isJsxExpression(attr.initializer) && !!attr.initializer.expression && ts.isIdentifier(attr.initializer.expression);

/** Parsed files, by name and text: a test scans the tree several times with one file changed. */
const parsed = new Map<string, { text: string; sf: ts.SourceFile }>();
function parse(file: string, text: string): ts.SourceFile {
  const known = parsed.get(file);
  if (known?.text === text) return known.sf;
  const sf = ts.createSourceFile(file, text, ts.ScriptTarget.Latest, true, file.endsWith("x") ? ts.ScriptKind.TSX : ts.ScriptKind.TS);
  parsed.set(file, { text, sf });
  return sf;
}

const escape = (s: string) => s.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");

/** The ids an attribute value can take: literals exactly, `${…}` as a wildcard. */
function idPatterns(e: ts.Expression): RegExp[] | null {
  if (ts.isStringLiteral(e) || ts.isNoSubstitutionTemplateLiteral(e)) return [new RegExp(`^${escape(e.text)}$`)];
  if (ts.isTemplateExpression(e)) {
    return [new RegExp(`^${escape(e.head.text)}${e.templateSpans.map((s) => ".+" + escape(s.literal.text)).join("")}$`)];
  }
  if (ts.isConditionalExpression(e)) {
    const a = idPatterns(e.whenTrue);
    const b = idPatterns(e.whenFalse);
    return a && b && [...a, ...b];
  }
  if (ts.isParenthesizedExpression(e)) return idPatterns(e.expression);
  if (ts.isIdentifier(e) && e.text === "undefined") return [];
  return null;
}

export class SettingsScan {
  private modules = new Map<string, Module>();
  private opts: ScanOptions;

  constructor(opts: ScanOptions) {
    this.opts = opts;
  }

  /** What each page draws: section key -> the branches of the dialog behind `section === "<key>"`, as
   *  references to walk. The key "" is the dialog around them, and "isAgentPage",
   *  "isProviderPage" and "isConnectPage" the branches that draw the page of every agent, shared provider and
   *  connected service. */
  pages(dialog: string): Map<string, string[]> {
    if (!this.opts.dialogs.has(dialog)) throw new Error(`${dialog} is not one of the dialogs`);
    const out = new Map<string, string[]>();
    for (const name of this.module(dialog)!.decls.keys()) {
      const key = /\/page:([\w-]+):\d+$/.exec(name)?.[1];
      if (key) out.set(key, [...(out.get(key) ?? []), `${dialog}#${name}`]);
    }
    const frames = new Set([...out.values()].flat().map((ref) => `${dialog}#${ref.slice(dialog.length + 1).split("/")[0]}`));
    out.set("", [...frames]);
    return out;
  }

  /** Every control reachable from `root` (`file#name`) that no entry covers. With `valuesOnly`, as if
   *  an entry for the whole page stood around it: only a control that needs its own entry counts. */
  uncovered(root: string, valuesOnly = false): Finding[] {
    const out = new Map<string, Finding>();
    const seen = new Set<string>();
    const walk = (ref: string, valuesOnly: boolean, path: string[]) => {
      const key = `${ref} ${valuesOnly}`;
      if (seen.has(key)) return;
      seen.add(key);
      const d = this.decl(ref);
      if (!d) return;
      const [file] = ref.split("#");
      const add = (line: number, source: string) => {
        const id = `${ref}:${line}:${source}`;
        if (!out.has(id)) out.set(id, { at: ref, line, source, path });
      };
      for (const l of d.leaves) if (l.cover === null && !valuesOnly) add(l.line, l.source);
      for (const e of d.edges) {
        const target = this.resolve(e.to);
        if (!target && e.jsx) this.unfollowed.add(`${file}:${e.line}: cannot follow ${e.source.slice(0, 80)} to its source`);
        // What a value's element holds is that value's control; crowded() counts them.
        if (e.cover === "value" || e.cover === "list") continue;
        if (!target || this.opts.skip.has(target.split("#")[0])) continue;
        const only = valuesOnly || e.cover === "area";
        const to = target.split("#")[0];
        if (to === VALUE_CONTROLS && file !== VALUE_CONTROLS) {
          if (e.jsx && this.open(target)) add(e.line, e.source);
        } else if (isShared(to) && !isShared(file)) {
          // A shared part that draws no control of its own (a row, a card) is no finding; what is
          // put inside it is found at its own place.
          // Under a form's entry the part is searched for the controls that entry does not cover.
          if (only) walk(target, only, [...path, target]);
          else if (e.jsx && this.open(target)) add(e.line, e.source);
        } else {
          walk(target, only, [...path, target]);
        }
      }
    };
    walk(root, valuesOnly, [root]);
    return [...out.values()];
  }

  /** Every `data-settings-item` in the files read so far, and what is wrong with one. */
  anchors(): { anchors: Anchor[]; problems: string[] } {
    const mods = [...this.modules.values()];
    return { anchors: mods.flatMap((m) => m.anchors), problems: [...mods.flatMap((m) => m.problems), ...this.unfollowed, ...this.crowded()] };
  }

  /** Every `data-settings-item` that `root` (`file#name`) can draw, through what it uses. */
  anchorsFrom(root: string): Anchor[] {
    const out: Anchor[] = [];
    const seen = new Set<string>();
    const walk = (ref: string) => {
      const target = this.resolve(ref);
      if (!target || seen.has(target)) return;
      seen.add(target);
      const d = this.decl(target)!;
      out.push(...d.anchors);
      for (const e of d.edges) walk(e.to);
    };
    walk(root);
    return out;
  }

  /** Components whose source was not found: what they draw is unknown, so the test cannot vouch for it. */
  private unfollowed = new Set<string>();

  /** Elements whose entry is one value but that hold more than one control: a second setting put into
   *  the row of the first. */
  private crowded(): string[] {
    const out: string[] = [];
    // Counting can read further files, whose own values join the walk.
    for (const m of this.modules.values()) {
      for (const v of m.values) {
        const n = this.count(v.el, v.el, v.sf, v.names);
        if (n > 1) out.push(`${v.at}: ${n} controls under one value, ${v.text}`);
      }
    }
    return out;
  }

  private countMemo = new Map<string, number>();
  private countRef(ref: string): number {
    const target = this.resolve(ref);
    if (!target) return 0;
    const file = target.split("#")[0];
    if (this.opts.skip.has(file)) return 0;
    const known = this.countMemo.get(target);
    if (known !== undefined) return known;
    this.countMemo.set(target, 0); // a cycle adds nothing
    const d = this.decl(target)!;
    const n = this.opts.single.has(target) ? 1 : file === VALUE_CONTROLS ? (this.open(target) ? 1 : 0) : this.count(d.body, null, d.sf, d.names);
    this.countMemo.set(target, n);
    return n;
  }

  /** The value controls `n` can show at once. Buttons are not counted: a value often has one beside
   *  it that installs, resets or tries it. */
  private count(n: ts.Node, self: ts.Node | null, sf: ts.SourceFile, names: ReadonlyMap<string, string>): number {
    if (ts.isTypeNode(n)) return 0;
    const of = (c: ts.Node) => this.count(c, self, sf, names);
    let own = 0;
    if (ts.isConditionalExpression(n)) return of(n.condition) + Math.max(of(n.whenTrue), of(n.whenFalse));
    if (ts.isPropertyAccessExpression(n)) return of(n.expression);
    if (ts.isIdentifier(n)) {
      const to = names.get(n.text);
      return to?.endsWith("/" + n.text) ? this.countRef(to) : 0;
    }
    if (ts.isJsxElement(n) || ts.isJsxSelfClosingElement(n)) {
      const open = ts.isJsxElement(n) ? n.openingElement : n;
      // An element with an entry of its own is counted there. One a shared part hands its caller's id
      // to is still the caller's.
      const attr = open.attributes.properties.find((p): p is ts.JsxAttribute => ts.isJsxAttribute(p) && p.name.getText(sf) === ITEM_ATTR);
      if (n !== self && attr && !handsDown(sf.fileName, attr)) return 0;
      const tag = open.tagName.getText(sf);
      if (/^(input|select|textarea)$/.test(tag)) own = 1;
      else if (names.has(tag)) own = this.countRef(names.get(tag)!);
      let sum = own + of(open.attributes);
      if (ts.isJsxElement(n)) for (const c of n.children) sum += of(c);
      return sum;
    }
    // A local's markup counts where the local is used.
    if ((ts.isVariableDeclaration(n) || ts.isFunctionDeclaration(n)) && n.name && ts.isIdentifier(n.name) && names.get(n.name.text)?.endsWith("/" + n.name.text)) return 0;
    let sum = 0;
    ts.forEachChild(n, (c) => {
      sum += of(c);
    });
    return sum;
  }

  private openMemo = new Map<string, boolean>();
  /** Whether a declaration draws any control outside an entry, itself or through what it uses. */
  private open(ref: string): boolean {
    const known = this.openMemo.get(ref);
    if (known !== undefined) return known;
    this.openMemo.set(ref, false); // a cycle adds nothing
    const d = this.decl(ref);
    const yes =
      !!d &&
      (d.leaves.some((l) => l.cover === null) ||
        d.edges.some((e) => {
          const t = e.cover === null && this.resolve(e.to);
          return !!t && !this.opts.skip.has(t.split("#")[0]) && this.open(t);
        }));
    this.openMemo.set(ref, yes);
    return yes;
  }

  private decl(ref: string): Decl | undefined {
    const [file, name] = ref.split("#");
    return this.module(file)?.decls.get(name);
  }

  /** Follows re-exports to where the name is declared. */
  private resolve(ref: string): string | undefined {
    for (let i = 0; i < 5; i++) {
      const [file, name] = ref.split("#");
      const m = this.module(file);
      if (!m) return undefined;
      if (m.decls.has(name)) return ref;
      const next = m.reexports.get(name);
      if (!next) return undefined;
      ref = next;
    }
    return undefined;
  }

  /** The source file an import names, with or without its extension; a stylesheet or a package has none. */
  private path(from: string, spec: string): string | undefined {
    if (!spec.startsWith(".")) return undefined;
    const to = join(dirname(from), spec);
    if (/\.tsx?$/.test(to)) return to;
    return [".tsx", ".ts", "/index.tsx", "/index.ts"].map((x) => to + x).find((f) => this.opts.read(f) !== undefined);
  }

  /** Local name -> `file#name`, for everything a file imports or declares at its top level. */
  private names(sf: ts.SourceFile, file: string): Map<string, string> {
    const names = new Map<string, string>();
    for (const s of sf.statements) {
      if (ts.isImportDeclaration(s) && s.importClause && s.importClause.phaseModifier !== ts.SyntaxKind.TypeKeyword) {
        const to = this.path(file, (s.moduleSpecifier as ts.StringLiteral).text);
        if (!to) continue;
        if (s.importClause.name) names.set(s.importClause.name.text, `${to}#default`);
        const b = s.importClause.namedBindings;
        if (b && ts.isNamespaceImport(b)) names.set(b.name.text, `${to}#*`);
        if (b && ts.isNamedImports(b)) {
          for (const el of b.elements) if (!el.isTypeOnly) names.set(el.name.text, `${to}#${(el.propertyName ?? el.name).text}`);
        }
      }
      if (ts.isFunctionDeclaration(s) && s.name) names.set(s.name.text, `${file}#${s.name.text}`);
      if (ts.isClassDeclaration(s) && s.name) names.set(s.name.text, `${file}#${s.name.text}`);
      if (ts.isVariableStatement(s)) {
        for (const d of s.declarationList.declarations) if (ts.isIdentifier(d.name)) names.set(d.name.text, `${file}#${d.name.text}`);
      }
    }
    return names;
  }

  private module(file: string): Module | undefined {
    const known = this.modules.get(file);
    if (known) return known;
    const text = this.opts.read(file);
    if (text === undefined) return undefined;
    const sf = parse(file, text);
    const top = this.names(sf, file);
    const m: Module = { decls: new Map(), reexports: new Map(), anchors: [], problems: [], values: [] };
    this.modules.set(file, m);
    const line = (n: ts.Node) => sf.getLineAndCharacterOfPosition(n.getStart(sf)).line + 1;
    const src = (n: ts.Node) => n.getText(sf).replace(/\s+/g, " ");

    const drawsJsx = (n: ts.Node): boolean =>
      ts.isJsxElement(n) || ts.isJsxSelfClosingElement(n) || ts.isJsxFragment(n) || !!ts.forEachChild(n, (c) => drawsJsx(c) || undefined);

    const collect = (name: string, body: ts.Node, outer: Map<string, string>) => {
      const at = `${file}#${name}`;
      const names = new Map(outer);
      // The locals of this declaration that hold markup become declarations of their own.
      const locals: [string, ts.Node][] = [];
      const findLocals = (n: ts.Node): void => {
        const local =
          ts.isVariableDeclaration(n) && ts.isIdentifier(n.name) && n.initializer
            ? ([n.name.text, n.initializer] as const)
            : ts.isFunctionDeclaration(n) && n.name && n.body
              ? ([n.name.text, n.body] as const)
              : undefined;
        if (local && drawsJsx(local[1])) {
          names.set(local[0], `${at}/${local[0]}`);
          locals.push([local[0], local[1]]);
          return;
        }
        if (!ts.isJsxElement(n) && !ts.isJsxSelfClosingElement(n)) ts.forEachChild(n, findLocals);
      };
      findLocals(body);
      // The dialog's page branches too, so that a page is walked by itself and not from the dialog:
      // `section === "x" && <X />` or `if (section === "x") return <X />`. A page after the last `if`
      // has no branch and is walked with the dialog.
      const inLocals = new Set<ts.Node>(locals.map(([, b]) => b));
      const pageKey = (test: ts.Expression) => /\b(?:\w*S|s)ection === "([\w-]+)"|^(isAgentPage|isProviderPage|isConnectPage)\(section\)$/.exec(test.getText(sf))?.slice(1).find(Boolean);
      const findPages = (n: ts.Node): void => {
        if (inLocals.has(n)) return;
        const branch =
          ts.isBinaryExpression(n) && n.operatorToken.kind === ts.SyntaxKind.AmpersandAmpersandToken
            ? { test: n.left, then: n.right, rest: undefined }
            : ts.isIfStatement(n)
              ? { test: n.expression, then: n.thenStatement, rest: n.elseStatement }
              : undefined;
        const key = branch && pageKey(branch.test);
        if (branch && key && drawsJsx(branch.then)) {
          locals.push([`page:${key}:${line(n)}`, branch.then]);
          if (branch.rest) findPages(branch.rest);
        } else ts.forEachChild(n, findPages);
      };
      if (this.opts.dialogs.has(file) && !name.includes("/page:")) findPages(body);
      const localBodies = new Set<ts.Node>(locals.map(([, b]) => b));
      const d: Decl = { body, sf, names, leaves: [], edges: [], anchors: [] };
      // What the attribute on this element covers; null when it carries none (or one that does nothing).
      const coverOn = (el: ts.JsxOpeningLikeElement): Cover | null => {
        const attr = el.attributes.properties.find((p): p is ts.JsxAttribute => ts.isJsxAttribute(p) && p.name.getText(sf) === ITEM_ATTR);
        if (!attr) return null;
        const where = `${file}:${line(attr)}`;
        const tag = el.tagName.getText(sf);
        if (!/^[a-z][^.]*$/.test(tag)) {
          // TypeScript accepts any hyphenated attribute on a component, so one that is dropped there
          // compiles and leaves nothing on the page.
          const target = names.get(tag) && this.resolve(names.get(tag)!);
          const passes = target && this.opts.read(target.split("#")[0])?.includes(`"${ITEM_ATTR}"`);
          if (!passes) {
            m.problems.push(`${where}: <${tag}> does not put ${ITEM_ATTR} on an element`);
            return null;
          }
        }
        const init = attr.initializer;
        if (handsDown(file, attr)) return null;
        const expr = init && (ts.isJsxExpression(init) ? init.expression : ts.isStringLiteral(init) ? init : undefined);
        const ids = expr ? idPatterns(expr) : null;
        if (!ids) {
          m.problems.push(`${where}: ${ITEM_ATTR} is not a literal or a template: ${src(attr)}`);
          return null;
        }
        let cover: Cover | null = null;
        for (const id of ids) {
          const c = this.opts.coverOf(id);
          if (!c) m.problems.push(`${where}: no entry for ${src(attr)}`);
          else {
            const anchor = { id, text: src(attr), at: where };
            m.anchors.push(anchor);
            d.anchors.push(anchor);
            if (cover !== "area") cover = cover === "list" ? cover : c;
          }
        }
        return cover;
      };
      const visit = (n: ts.Node, cover: Cover | null): void => {
        if (ts.isTypeNode(n) || localBodies.has(n)) return;
        if (ts.isJsxElement(n) || ts.isJsxSelfClosingElement(n)) {
          const open = ts.isJsxElement(n) ? n.openingElement : n;
          const own = coverOn(open);
          if (own === "value") m.values.push({ el: n, sf, names, text: src(open).slice(0, 120), at: `${file}:${line(open)}` });
          const inner = own ?? cover;
          const tag = open.tagName.getText(sf);
          if (/^[a-z][^.]*$/.test(tag)) {
            const clicks = open.attributes.properties.some((p) => ts.isJsxAttribute(p) && p.name.getText(sf) === "onClick");
            // A bare <a> or a container that stops propagation is no control; a click on any other
            // element is a button by another name.
            if (NATIVE.has(tag) || (clicks && !/stopPropagation/.test(src(open)))) d.leaves.push({ line: line(open), source: src(open), cover: inner });
          } else {
            // `ns.Part` of a namespace import has no single declaration to follow, so it is a problem.
            const to = names.get(tag) ?? (names.get(tag.split(".")[0])?.endsWith("#*") ? names.get(tag.split(".")[0]) : undefined);
            if (to) d.edges.push({ to, cover: inner, line: line(open), source: src(open), jsx: true });
          }
          visit(open.attributes, inner);
          if (ts.isJsxElement(n)) n.children.forEach((c) => visit(c, inner));
          return;
        }
        if (ts.isCallExpression(n) && n.expression.kind === ts.SyntaxKind.ImportKeyword) {
          // A package draws none of our controls, loaded on demand or not.
          const spec = ts.isStringLiteral(n.arguments[0]) ? n.arguments[0].text : undefined;
          const known = spec !== undefined && (!spec.startsWith(".") || this.opts.loads.has(this.path(file, spec) ?? ""));
          if (!known) m.problems.push(`${file}:${line(n)}: a component loaded on demand is not followed: ${src(n)}`);
        }
        if (ts.isPropertyAccessExpression(n)) return visit(n.expression, cover);
        if (ts.isPropertyAssignment(n)) return visit(n.initializer, cover);
        if (ts.isVariableDeclaration(n)) return n.initializer && visit(n.initializer, cover);
        if (ts.isIdentifier(n)) {
          const to = names.get(n.text);
          if (to && to !== at) d.edges.push({ to, cover, line: line(n), source: n.text, jsx: false });
          return;
        }
        ts.forEachChild(n, (c) => visit(c, cover));
      };
      visit(body, null);
      m.decls.set(name, d);
      for (const [local, node] of locals) collect(`${name}/${local}`, node, names);
    };

    for (const s of sf.statements) {
      if (ts.isFunctionDeclaration(s) && s.body) {
        const isDefault = s.modifiers?.some((x) => x.kind === ts.SyntaxKind.DefaultKeyword);
        const name = s.name?.text ?? "default";
        collect(name, s.body, top);
        if (isDefault && name !== "default") m.reexports.set("default", `${file}#${name}`);
      } else if (ts.isClassDeclaration(s) && s.name) {
        collect(s.name.text, s, top);
      } else if (ts.isVariableStatement(s)) {
        for (const v of s.declarationList.declarations) if (ts.isIdentifier(v.name) && v.initializer) collect(v.name.text, v.initializer, top);
      } else if (ts.isExportAssignment(s) && ts.isIdentifier(s.expression)) {
        const to = top.get(s.expression.text);
        if (to) m.reexports.set("default", to);
      } else if (ts.isExportDeclaration(s) && s.exportClause && ts.isNamedExports(s.exportClause) && !s.isTypeOnly) {
        const from = s.moduleSpecifier && this.path(file, (s.moduleSpecifier as ts.StringLiteral).text);
        for (const el of s.exportClause.elements) {
          const inner = (el.propertyName ?? el.name).text;
          const to = from ? `${from}#${inner}` : top.get(inner);
          if (to && to !== `${file}#${el.name.text}`) m.reexports.set(el.name.text, to);
        }
      }
    }
    return m;
  }
}

/** A control that sets nothing, and why. `source` is a part of the control's own tag. */
export interface NotItem {
  at: string;
  source: string;
  why: string;
}

/** The controls of `dialog` that no entry covers and `notItems` does not explain, and the
 *  explanations met. `reports` are the pages that one entry stands for as a whole. */
export function unexplained(scan: SettingsScan, dialog: string, reports: ReadonlySet<string>, notItems: readonly NotItem[]): { missing: string[]; used: Set<NotItem> } {
  const used = new Set<NotItem>();
  const missing = new Set<string>();
  for (const [section, roots] of scan.pages(dialog)) {
    for (const root of roots) {
      for (const f of scan.uncovered(root, reports.has(section))) {
        const known = notItems.filter((x) => x.at === f.at && f.source.includes(x.source));
        known.forEach((x) => used.add(x));
        if (!known.length) missing.add(`${f.at.replace("#", `:${f.line} in `)}: ${f.source.slice(0, 160)}`);
      }
    }
  }
  return { missing: [...missing], used };
}
