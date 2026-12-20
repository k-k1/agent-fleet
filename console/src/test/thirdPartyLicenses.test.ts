// The Console's third-party licence file (scripts/afLicenses.js). The plugin is what makes the
// shipped bundle carry its dependencies' notices and what stops a GPL package from shipping, so the
// pieces that decide those are tested directly and the plugin once through a real build.
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";
import { pathToFileURL } from "node:url";
import { afterAll, describe, expect, it } from "vitest";
import { build } from "vite";
import * as lic from "../../scripts/afLicenses.js";

const MIT = (who: string) =>
  `MIT License\n\nCopyright (c) ${who}\n\nPermission is hereby granted, free of charge, to any person obtaining a copy\nof this software, to deal in the Software without restriction.\n\nTHE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND.\n`;

describe("licence classification", () => {
  it.each([
    ["MIT", "permitted"],
    ["(MPL-2.0 OR Apache-2.0)", "permitted"],
    ["(MIT OR GPL-3.0)", "permitted"],
    ["Apache-2.0 WITH LLVM-exception", "permitted"],
    ["GPL-3.0-only", "forbidden"],
    ["AGPL-3.0-or-later", "forbidden"],
    ["MIT AND GPL-2.0+", "forbidden"],
    ["(MIT AND (Apache-2.0 OR GPL-3.0))", "permitted"],
    // Not forbidden, but a person decides: the weak-copyleft and unknown ones.
    ["LGPL-3.0", "review"],
    ["MPL-2.0", "review"],
    ["EPL-2.0", "review"],
    ["WTFPL", "review"],
    ["MIT OR", "review"],
  ])("%s is %s", (expr, want) => {
    expect(lic.classifyExpression(expr)).toBe(want);
  });

  it("reads a package's declared licence in its old shapes", () => {
    expect(lic.declaredLicense({ license: "ISC" })).toBe("ISC");
    expect(lic.declaredLicense({ license: { type: "MIT" } })).toBe("MIT");
    expect(lic.declaredLicense({ licenses: [{ type: "MIT" }, { type: "Apache-2.0" }] })).toBe("MIT OR Apache-2.0");
    expect(lic.declaredLicense({})).toBe("");
  });
});

describe("package directories", () => {
  it("finds the package root, scoped or not, and ignores files outside node_modules", () => {
    expect(lic.packageDirOf("/p/node_modules/react/index.js")).toBe("/p/node_modules/react");
    expect(lic.packageDirOf("/p/node_modules/@scope/pkg/dist/x.js?v=1")).toBe("/p/node_modules/@scope/pkg");
    expect(lic.packageDirOf("/p/node_modules/a/node_modules/b/x.js")).toBe("/p/node_modules/a/node_modules/b");
    expect(lic.packageDirOf("/p/src/main.ts")).toBeNull();
  });
});

describe("rendering", () => {
  const pkg = (name: string, who: string, body: string, license = "MIT") => ({
    name,
    version: "1.0.0",
    license,
    class: "permitted",
    notice: [`Copyright (c) ${who}`],
    body,
    noText: false,
  });

  it("stores a licence text shared by several modules once and keeps each notice", () => {
    const { body } = lic.splitNotice(MIT("A"));
    const md = lic.renderMarkdown([pkg("a", "A", body), pkg("b", "B", body), pkg("c", "C", "Other terms.")]);
    expect(md.match(/^### Licence text \d+$/gm)).toHaveLength(2);
    expect(md.match(/Permission is hereby granted/g)).toHaveLength(1);
    expect(md).toContain("- Copyright: Copyright (c) A");
    expect(md).toContain("- Copyright: Copyright (c) B");
    expect(md).toMatch(/### a 1\.0\.0\n\n- Licence: MIT\n.*\n- Licence text: text 1 below/);
    expect(md).toMatch(/### c 1\.0\.0[\s\S]*text 2 below/);
  });

  it("keeps markup in a licence text and in a copyright line from being interpreted", () => {
    const body = "Use of `x` is *free*; <b>no</b> _warranty_\n```\ninner fence\n```";
    const md = lic.renderMarkdown([
      { ...pkg("@s/n_ame", "A <a@b.c> *and* co", body), notice: ["Copyright (c) A <a@b.c> *and* co"] },
    ]);
    // Entry text is escaped; the licence text sits in a fence longer than any run it contains.
    expect(md).toContain("### @s/n\\_ame 1.0.0");
    expect(md).toContain("Copyright (c) A \\<a@b.c\\> \\*and\\* co");
    expect(md).toContain("````text\n" + body + "\n````");
  });

  it("says so when a package ships no licence file", () => {
    const md = lic.renderMarkdown([{ ...pkg("n", "x", ""), notice: [], noText: true }]);
    expect(md).toContain("not stated in the package");
    expect(md).toContain("ships no licence file");
  });

  it("is deterministic: no timestamp, so a rebuild of the same tree is byte-identical", () => {
    const ps = [pkg("a", "A", "T")];
    expect(lic.renderMarkdown(ps)).toBe(lic.renderMarkdown(ps));
  });
});

describe("splitNotice", () => {
  it("takes the copyright lines at the head and leaves a template line in the body", () => {
    const apache = "Apache License\n\nTERMS\n\nAPPENDIX\n\nCopyright [yyyy] [name of copyright owner]\n";
    expect(lic.splitNotice(apache).notice).toEqual([]);
    expect(lic.splitNotice(apache).body).toContain("Copyright [yyyy]");
    const bsd = "Copyright (c) 2012, Someone\nAll rights reserved.\n\nRedistribution and use…";
    expect(lic.splitNotice(bsd).notice).toEqual(["Copyright (c) 2012, Someone", "All rights reserved."]);
  });
  it("recognises an MIT text across line wraps", () => {
    expect(lic.looksLikeMit(MIT("X"))).toBe(true);
    expect(lic.looksLikeMit("Do what you like.")).toBe(false);
  });
});

describe("the plugin in a real build", () => {
  const root = mkdtempSync(path.join(tmpdir(), "af-licenses-"));
  afterAll(() => rmSync(root, { recursive: true, force: true }));

  function fakePkg(name: string, license: string | undefined, text: string | null) {
    const dir = path.join(root, "node_modules", name);
    mkdirSync(dir, { recursive: true });
    writeFileSync(
      path.join(dir, "package.json"),
      JSON.stringify({ name, version: "2.0.0", main: "index.js", ...(license ? { license } : {}) }),
    );
    writeFileSync(path.join(dir, "index.js"), `export default "${name}-marker";\n`);
    if (text !== null) writeFileSync(path.join(dir, "LICENSE"), text);
  }

  async function run(deps: string[]) {
    const out = path.join(root, "dist-" + deps.join("-").replace(/\W/g, ""));
    writeFileSync(path.join(root, "index.html"), '<script type="module" src="/main.js"></script>');
    writeFileSync(path.join(root, "main.js"), deps.map((d, i) => `import d${i} from "${d}";\nconsole.log(d${i});\n`).join(""));
    const { afThirdPartyLicenses } = await import(pathToFileURL(path.resolve(__dirname, "../../scripts/afLicenses.js")).href);
    await build({
      root,
      configFile: false,
      logLevel: "silent",
      plugins: [afThirdPartyLicenses()],
      build: { outDir: out, emptyOutDir: true, minify: true },
    });
    return out;
  }

  it("writes the file for the packages that are in the bundle, and not for the ones that are not", async () => {
    fakePkg("in-bundle", "MIT", MIT("In Bundle Authors"));
    fakePkg("not-imported", "MIT", MIT("Nobody"));
    const out = await run(["in-bundle"]);
    const md = readFileSync(path.join(out, "third-party-licenses.md"), "utf8");
    expect(md).toContain("### in-bundle 2.0.0");
    expect(md).toContain("Copyright (c) In Bundle Authors");
    expect(md).not.toContain("not-imported");
    // The .txt is the same bytes, for a deployment that downloads unknown extensions.
    expect(readFileSync(path.join(out, "third-party-licenses.txt"), "utf8")).toBe(md);
  });

  it("fails the build on a GPL package", async () => {
    fakePkg("copyleft", "GPL-3.0-only", "GNU GENERAL PUBLIC LICENSE");
    await expect(run(["copyleft"])).rejects.toThrow(/forbidden licence.*copyleft@2\.0\.0/);
  });

  it("builds, and still lists, a package whose licence needs a review", async () => {
    fakePkg("weak", "MPL-2.0", "Mozilla Public License");
    const out = await run(["weak"]);
    expect(readFileSync(path.join(out, "third-party-licenses.md"), "utf8")).toContain("- Licence: MPL-2.0");
  });
});
