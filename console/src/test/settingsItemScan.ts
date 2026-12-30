// Finds the controls of personal settings in the source, and whether each one sits under an element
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

/** What an entry covers: "value" is one setting, "area" a form or list the member manages. */
export type Cover = "value" | "area";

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
  /** What the entry (or entries, for a pattern) behind an id covers; undefined for an unknown id. */
  coverOf: (id: RegExp) => Cover | undefined;
  /** Files whose controls are not part of settings: a dialog's own buttons, a viewer. */
  skip: ReadonlySet<string>;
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

interface Decl {
  leaves: { line: number; source: string; cover: Cover | null }[];
  edges: Edge[];
}

interface Module {
  decls: Map<string, Decl>;
  /** Exported name -> `file#name` for a re-export. */
  reexports: Map<string, string>;
  anchors: Anchor[];
  problems: string[];
}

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

  /** The components a page draws: section key -> the declarations its branch of the dialog uses. */
  pages(dialog: string): Map<string, string[]> {
    const text = this.opts.read(dialog)!;
    const sf = parse(dialog, text);
    const names = this.names(sf, dialog);
    const out = new Map<string, string[]>();
    const visit = (n: ts.Node) => {
      if (ts.isBinaryExpression(n) && n.operatorToken.kind === ts.SyntaxKind.AmpersandAmpersandToken) {
        const key = /\bsection === "(\w+)"/.exec(n.left.getText(sf))?.[1];
        const used: string[] = [];
        const tags = (m: ts.Node) => {
          if (ts.isJsxOpeningElement(m) || ts.isJsxSelfClosingElement(m)) {
            const to = names.get(m.tagName.getText(sf));
            if (to) used.push(to);
          }
          ts.forEachChild(m, tags);
        };
        tags(n.right);
        if (key && used.length) out.set(key, used);
      }
      ts.forEachChild(n, visit);
    };
    visit(sf);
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
        if (e.cover === "value") continue;
        const target = this.resolve(e.to);
        if (!target || this.opts.skip.has(target.split("#")[0])) continue;
        const only = valuesOnly || e.cover === "area";
        const to = target.split("#")[0];
        if (to === VALUE_CONTROLS && file !== VALUE_CONTROLS) {
          if (e.jsx && this.open(target)) add(e.line, e.source);
        } else if (isShared(to) && !isShared(file)) {
          // A shared part that draws no control of its own (a row, a card) is no finding; what is
          // put inside it is found at its own place.
          if (!only && e.jsx && this.open(target)) add(e.line, e.source);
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
    return { anchors: mods.flatMap((m) => m.anchors), problems: mods.flatMap((m) => m.problems) };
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

  private path(from: string, spec: string): string | undefined {
    if (!spec.startsWith(".")) return undefined;
    return join(dirname(from), spec);
  }

  /** Local name -> `file#name`, for everything a file imports or declares at its top level. */
  private names(sf: ts.SourceFile, file: string): Map<string, string> {
    const names = new Map<string, string>();
    for (const s of sf.statements) {
      if (ts.isImportDeclaration(s) && s.importClause && s.importClause.phaseModifier !== ts.SyntaxKind.TypeKeyword) {
        const to = this.path(file, (s.moduleSpecifier as ts.StringLiteral).text);
        if (!to || !/\.tsx?$/.test(to)) continue;
        if (s.importClause.name) names.set(s.importClause.name.text, `${to}#default`);
        const b = s.importClause.namedBindings;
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
    const m: Module = { decls: new Map(), reexports: new Map(), anchors: [], problems: [] };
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
      const localBodies = new Set<ts.Node>(locals.map(([, b]) => b));
      const d: Decl = { leaves: [], edges: [] };
      // What the attribute on this element covers; null when it carries none (or one that does nothing).
      const coverOn = (el: ts.JsxOpeningLikeElement): Cover | null => {
        const attr = el.attributes.properties.find((p): p is ts.JsxAttribute => ts.isJsxAttribute(p) && p.name.getText(sf) === ITEM_ATTR);
        if (!attr) return null;
        const where = `${file}:${line(attr)}`;
        const tag = el.tagName.getText(sf);
        if (!/^[a-z]/.test(tag)) {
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
        // A shared part handing its own prop down; the id is checked where the part is used.
        if (isShared(file) && init && ts.isJsxExpression(init) && init.expression && ts.isIdentifier(init.expression)) return null;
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
            m.anchors.push({ id, text: src(attr), at: where });
            if (cover !== "area") cover = c;
          }
        }
        return cover;
      };
      const visit = (n: ts.Node, cover: Cover | null): void => {
        if (ts.isTypeNode(n) || localBodies.has(n)) return;
        if (ts.isJsxElement(n) || ts.isJsxSelfClosingElement(n)) {
          const open = ts.isJsxElement(n) ? n.openingElement : n;
          const inner = coverOn(open) ?? cover;
          const tag = open.tagName.getText(sf);
          if (/^[a-z]/.test(tag)) {
            const clicks = open.attributes.properties.some((p) => ts.isJsxAttribute(p) && p.name.getText(sf) === "onClick");
            // A bare <a> or a container that stops propagation is no control; a click on any other
            // element is a button by another name.
            if (NATIVE.has(tag) || (clicks && !/stopPropagation/.test(src(open)))) d.leaves.push({ line: line(open), source: src(open), cover: inner });
          } else {
            const to = names.get(tag);
            if (to) d.edges.push({ to, cover: inner, line: line(open), source: src(open), jsx: true });
          }
          visit(open.attributes, inner);
          if (ts.isJsxElement(n)) n.children.forEach((c) => visit(c, inner));
          return;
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
