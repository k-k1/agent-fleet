import { describe, expect, it } from "vitest";
import { codeOnly, hasCodeLiteral, importsRawClient } from "./sourcePins.ts";

const C = '"../../../core/api/client.ts"';

describe("importsRawClient", () => {
  it.each([
    [`import { api } from ${C};`, true],
    [`import { apiJSON as j } from ${C};`, true],
    [`import {\n  raw,\n  api,\n} from ${C};`, true],
    [`import * as client from ${C};`, true],
    [`export * from ${C};`, true],
    [`export { api } from ${C};`, true],
    [`const m = await import(${C});`, true],
    [`import { raw } from ${C};`, false],
    [`import { apiBase } from ${C};`, false],
    [`import type { api } from ${C};`, false],
    [`import { type api, raw } from ${C};`, false],
    [`// import { api } from ${C};\nconst x = 1;`, false],
    [`/* import * as c from ${C}; */`, false],
    [`import { x } from "./other.ts";`, false],
    // Declarations without semicolons must not be read across each other.
    [`export type Foo = string\nimport { api } from ${C}`, true],
    [`export { a }\nimport { api } from ${C}`, true],
    [`export const x = 1\nimport { raw } from ${C}`, false],
    // Example text in a string or template is not an import.
    ["const example = `import { api } from " + C + "`;", false],
    [`const example = 'import { api } from ${C}';`, false],
    [`const s = \`\${ 1 }\`;\nimport { api } from ${C}`, true],
    [`const m = "import(" + ${C};`, false],
    // A quote inside a regex literal does not open a string.
    [`const re = /"/;\nimport { api } from ${C};`, true],
    [`const re = /[/"]+/g;\nimport { api } from ${C};`, true],
    [`const half = a / b;\nimport { api } from ${C};`, true],
    // An interpolation-free template is a plain specifier.
    ["const m = await import(`../../../core/api/client.ts`);", true],
    ["const m = await import(`../../../core/api/${x}.ts`);", false],
    // A type reference or someone else's require() loads nothing.
    [`type Client = typeof import(${C});`, false],
    [`export type Client = typeof import(${C});`, false],
    [`let c: typeof import(${C});`, false],
    [`function f(c: typeof import(${C})) {}`, false],
    [`type M = Partial<typeof import(${C})>;`, false],
    [`type T = (typeof import(${C}));`, false],
    [`type F = () => (typeof import(${C}));`, false],
    [`declare const c: (typeof import(${C}));`, false],
    [`interface Box<T = typeof import(${C})> { value: T }`, false],
    [`import { readFile } from "node:fs"\ntype T = typeof import(${C})`, false],
    // In a value position `typeof import()` still loads the module.
    [`const x = typeof import(${C});`, true],
    [`const x = 1;\ntypeof import(${C});`, true],
    [`function f() { return typeof import(${C}); }`, true],
    [`type T = string\nconst x = typeof import(${C})`, true],
    [`const x = 1\ntypeof import(${C})`, true],
    [`if (ready) typeof import(${C});`, true],
    [`const x: Extract<string, string> = typeof import(${C});`, true],
    [`const m = typeof import(${C}).then;`, true],
    [`typeof import(${C}).then((m) => m.api);`, true],
    [`const x = typeof import((${C}));`, true],
    [`const n = <number>1;\nconst x = typeof import(${C});`, true],
    [`const n = <number>1;\nconst m = await import(${C});`, true],
    [`const sample = <code>typeof import(${C})</code>;`, false],
    [`const el = <div>{typeof import(${C})}</div>;`, true],
    [`type A = (typeof import(${C}))["api"];`, false],
    [`log(typeof import(${C}));`, true],
    [`type T = 1; const x = typeof import(${C});`, true],
    [`custom.require(${C});`, false],
    [`const x = typeof require(${C});`, true],
    // A division after a number is not a regex.
    [`const half = 1 / 2; require(${C});`, true],
    [`const half = 1 / 2; // "\nrequire(${C});`, true],
    [`const m = require(${C});`, true],
  ])("%s", (src, want) => {
    expect(importsRawClient(src)).toBe(want);
  });
});

describe("codeOnly / hasCodeLiteral", () => {
  it("drops a path that only a comment mentions", () => {
    expect(hasCodeLiteral('// "api/x"\nconst a = 1;', "api/x")).toBe(false);
    expect(hasCodeLiteral("/* api/x */ const a = 1;", "api/x")).toBe(false);
    expect(hasCodeLiteral('const a = "api/x";', "api/x")).toBe(true);
    expect(hasCodeLiteral("const a = `api/x/${id}`;", "api/x/${id}")).toBe(true);
  });
  it("drops a comment inside a template expression", () => {
    expect(hasCodeLiteral("const a = `hello ${ /* api/old */ v }`;", "api/old")).toBe(false);
    expect(hasCodeLiteral("const a = `hello ${ v // api/old\n }`;", "api/old")).toBe(false);
    expect(hasCodeLiteral("const a = `x/${ v }/api/new`;", "api/new")).toBe(true);
    expect(hasCodeLiteral("const a = `x/${ `n/${ w }` }/api/new`;", "${ w }")).toBe(true);
  });
  it("reads the comment after a numeric division as a comment", () => {
    expect(hasCodeLiteral("const half = 1 / 2; // api/old", "api/old")).toBe(false);
  });
  it("keeps a // inside a string", () => {
    expect(codeOnly('const u = "http://x"; // tail')).toContain("http://x");
    expect(codeOnly('const u = "http://x"; // tail')).not.toContain("tail");
  });

  // The extension picks the grammar: the same text is JSX display text in .tsx and code in .ts.
  it.each([
    [`const sample = <code>typeof import(${C})</code>; // example`, "a.tsx", false],
    [`const el = <div>{typeof import(${C})}</div>; // example`, "a.tsx", true],
    [`const n = <number>1;\nconst x = typeof import(${C});`, "a.ts", true],
  ])("%s as %s", (src, name, want) => {
    expect(importsRawClient(src, name)).toBe(want);
  });
});
