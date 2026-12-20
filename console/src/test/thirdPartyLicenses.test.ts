// The Console's third-party licence file (scripts/afLicenses.js). The plugin is what makes the
// shipped bundle carry its dependencies' notices and what stops a GPL package from shipping, so the
// pieces that decide those are tested directly and the plugin through real builds.
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";
import { pathToFileURL } from "node:url";
import { afterAll, describe, expect, it, vi } from "vitest";
import { build } from "vite";
import * as lic from "../../scripts/afLicenses.js";

const MIT = (who: string) =>
  `MIT License\n\nCopyright (c) ${who}\n\nPermission is hereby granted, free of charge, to any person obtaining a copy\nof this software, to deal in the Software without restriction.\n\nTHE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND.\n`;

// The ISC text as picocolors ships it: the permission paragraph wraps so that a line starts with
// "copyright notice".
const ISC = `ISC License

Copyright (c) 2021 Some Author

Permission to use, copy, modify, and/or distribute this software for any
purpose with or without fee is hereby granted, provided that the above
copyright notice and this permission notice appear in all copies.

THE SOFTWARE IS PROVIDED "AS IS" AND THE AUTHOR DISCLAIMS ALL WARRANTIES.
`;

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
    // A copyleft licence with an exception is the case a person must read: "review", not "pass".
    ["GPL-2.0-only WITH Classpath-exception-2.0", "review"],
    // Not forbidden, but a person decides: the weak-copyleft and unknown ones.
    ["LGPL-3.0", "review"],
    ["MPL-2.0", "review"],
    ["EPL-2.0", "review"],
    ["WTFPL", "review"],
    // An expression that does not parse to its end never passes.
    ["MIT OR", "review"],
    ["MIT WITH", "review"],
    ["(MIT", "review"],
    ["MIT OR )", "review"],
    ["MIT AND", "review"],
    ["MIT MIT", "review"],
    ["", "review"],
  ])("%j is %s", (expr, want) => {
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

describe("splitNotice", () => {
  it("takes the copyright lines at the head and leaves a template line in the body", () => {
    const apache = "Apache License\n\nTERMS\n\nAPPENDIX\n\nCopyright [yyyy] [name of copyright owner]\n";
    expect(lic.splitNotice(apache).notice).toEqual([]);
    expect(lic.splitNotice(apache).body).toContain("Copyright [yyyy]");
    const bsd = "Copyright (c) 2012, Someone\nAll rights reserved.\n\nRedistribution and use…";
    expect(lic.splitNotice(bsd).notice).toEqual(["Copyright (c) 2012, Someone", "All rights reserved."]);
  });

  it("stops at the permission paragraph: ISC's wrapped 'copyright notice' line stays in the text", () => {
    const { notice, body } = lic.splitNotice(ISC);
    expect(notice).toEqual(["Copyright (c) 2021 Some Author"]);
    expect(body).toContain("provided that the above\ncopyright notice and this permission notice appear in all copies.");
    expect(body.startsWith("ISC License")).toBe(true);
  });

  it("keeps several copyright lines, blank lines between them, and ends before the text", () => {
    const text = "Copyright (c) 2017 A\n\nCopyright (c) 2014 B\nCopyright (c) 2012 C\n\nPermission is granted.\n";
    const { notice, body } = lic.splitNotice(text);
    expect(notice).toEqual(["Copyright (c) 2017 A", "Copyright (c) 2014 B", "Copyright (c) 2012 C"]);
    expect(body).toBe("Permission is granted.");
  });

  it("recognises an MIT text across line wraps", () => {
    expect(lic.looksLikeMit(MIT("X"))).toBe(true);
    expect(lic.looksLikeMit("Do what you like.")).toBe(false);
  });
});

describe("reading packages from disk", () => {
  const root = mkdtempSync(path.join(tmpdir(), "af-licenses-pkgs-"));
  afterAll(() => rmSync(root, { recursive: true, force: true }));
  const make = (name: string, pkg: object, files: Record<string, string>) => {
    const dir = path.join(root, "node_modules", name);
    mkdirSync(dir, { recursive: true });
    writeFileSync(path.join(dir, "package.json"), JSON.stringify({ name, version: "1.0.0", ...pkg }));
    for (const [f, text] of Object.entries(files)) {
      mkdirSync(path.dirname(path.join(dir, f)), { recursive: true });
      writeFileSync(path.join(dir, f), text);
    }
    return dir;
  };

  it("does not take a script named after the licence for a licence text", () => {
    const dir = make("scripted", { license: "MIT" }, {
      LICENSE: MIT("Scripted Authors"),
      "license-update.mjs": 'import fs from "fs";\nfs.writeFileSync("LICENSE", "x");\n',
    });
    const [p] = lic.readPackages([dir]);
    expect(p.files.map((f: { label: string }) => f.label)).toEqual(["LICENSE"]);
    expect(p.files[0].body).not.toContain("writeFileSync");
  });

  it("keeps each licence file's id, notice and text apart, and numbers equal texts across packages once", () => {
    const a = make("two-files", { license: "CC-BY-4.0" }, {
      LICENSE: "Attribution 4.0 International\n\nCreative Commons text.\n",
      "LICENSE-CODE": MIT("Code Authors"),
    });
    const b = make("one-file", { license: "MIT" }, { LICENSE: MIT("Other Authors") });
    const md = lic.renderMarkdown(lic.readPackages([a, b]));
    expect(md).toMatch(/### two-files 1\.0\.0[\s\S]*?- Licence text: LICENSE \(CC-BY-4\.0\): text \d+ below; LICENSE-CODE \(MIT\): text (\d+) below/);
    // The MIT text that "one-file" also has is the same numbered text, stored once.
    expect(md.match(/Permission is hereby granted/g)).toHaveLength(1);
    expect(md).toContain("Copyright (c) Code Authors");
    expect(md).toContain("Copyright (c) Other Authors");
  });

  it("uses the README's License section when the package ships no licence file", () => {
    const dir = make("readme-only", { license: "MIT", author: "Someone Else" }, {
      "README.md": `# readme-only\n\n## Usage\n\nuse it\n\n## License\n\n(The MIT License)\n\nCopyright (c) 2016 Wilson Page\n\nPermission is hereby granted, free of charge, to any person obtaining a copy of this software.\n\nTHE SOFTWARE IS PROVIDED 'AS IS', WITHOUT WARRANTY OF ANY KIND.\n\n## Credits\n\nthanks\n`,
    });
    const [p] = lic.readPackages([dir]);
    expect(p.noText).toBe(false);
    expect(p.notice).toEqual(["Copyright (c) 2016 Wilson Page"]);
    expect(p.files[0].body).toContain("Permission is hereby granted");
    expect(p.files[0].body).not.toContain("thanks");
  });

  it("does not take a README that only names a licence", () => {
    const dir = make("says-mit", { license: "MIT", author: "A. Uthor" }, { "README.md": "# x\n\n## License\n\nMIT\n" });
    const [p] = lic.readPackages([dir]);
    expect(p.noText).toBe(true);
    expect(p.notice).toEqual(["by A. Uthor (as named in package.json)"]);
  });

  it("falls back to the entry file's header when the licence files carry no copyright line", () => {
    const apache = "Apache License\nVersion 2.0, January 2004\n\nTERMS AND CONDITIONS\n";
    const purify = make("purify-like", { license: "(MPL-2.0 OR Apache-2.0)", module: "./dist/p.mjs", author: "Someone <a@b.c>" }, {
      LICENSE: apache,
      "dist/p.mjs": "/*! @license Purify 3.5.1 | (c) Cure53 and other contributors | Released under the Apache license 2.0 | x */\nfunction f(){}\n",
    });
    const pdf = make("pdf-like", { license: "Apache-2.0", main: "build/pdf.mjs" }, {
      LICENSE: apache,
      "build/pdf.mjs": "/**\n * @licstart The following is the entire license notice\n *\n * Copyright 2024 Mozilla Foundation\n *\n * Licensed under the Apache License\n */\n",
    });
    const [pdfEntry, purifyEntry] = lic.readPackages([purify, pdf]);
    expect(pdfEntry.notice).toEqual(["Copyright 2024 Mozilla Foundation"]);
    expect(purifyEntry.notice).toEqual(["(c) Cure53 and other contributors"]);
  });

  it("lists the parts of a package that carry their own licence file, with the id the build gives them", () => {
    const dir = make("parted", { license: "Apache-2.0" }, {
      LICENSE: MIT("Parted"),
      "fonts/LICENSE_FONT": "Copyright (c) 2007 Font Vendor\n\nFont licence text.\n",
    });
    const ps = lic.readPackages([dir], [
      { packageDir: dir, parts: [{ name: "fonts", file: "fonts/LICENSE_FONT", license: "GPL-2.0-only WITH Font-exception-2.0" }] },
    ]);
    const part = ps.find((p: { name: string }) => p.name === "parted (fonts)");
    expect(part).toMatchObject({ license: "GPL-2.0-only WITH Font-exception-2.0", class: "review", notice: ["Copyright (c) 2007 Font Vendor"] });
  });
});

describe("rendering", () => {
  const pkg = (name: string, who: string, body: string, license = "MIT") => ({
    name,
    version: "1.0.0",
    license,
    class: "permitted",
    notice: [`Copyright (c) ${who}`],
    files: body ? [{ label: "LICENSE", id: "", notice: [], body }] : [],
    noText: body === "",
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
    const md = lic.renderMarkdown([{ ...pkg("@s/n_ame", "A", body), notice: ["Copyright (c) A <a@b.c> *and* co"] }]);
    expect(md).toContain("### @s/n\\_ame 1.0.0");
    expect(md).toContain("Copyright (c) A \\<a@b.c\\> \\*and\\* co");
    expect(md).toContain("````text\n" + body + "\n````");
  });

  it("says so when a package ships no licence file", () => {
    const md = lic.renderMarkdown([{ ...pkg("n", "x", ""), notice: [] }]);
    expect(md).toContain("not stated in the package");
    expect(md).toContain("ships no licence file");
  });

  it("is deterministic: no timestamp, so a rebuild of the same tree is byte-identical", () => {
    const ps = [pkg("a", "A", "T")];
    expect(lic.renderMarkdown(ps)).toBe(lic.renderMarkdown(ps));
  });
});

describe("the plugin in a real build", () => {
  const root = mkdtempSync(path.join(tmpdir(), "af-licenses-"));
  afterAll(() => rmSync(root, { recursive: true, force: true }));

  function fakePkg(name: string, license: string | undefined, text: string | null, extra: Record<string, string> = {}) {
    const dir = path.join(root, "node_modules", name);
    mkdirSync(dir, { recursive: true });
    writeFileSync(
      path.join(dir, "package.json"),
      JSON.stringify({ name, version: "2.0.0", main: "index.js", ...(license ? { license } : {}) }),
    );
    writeFileSync(path.join(dir, "index.js"), `export default "${name}-marker";\n`);
    if (text !== null) writeFileSync(path.join(dir, "LICENSE"), text);
    for (const [f, body] of Object.entries(extra)) writeFileSync(path.join(dir, f), body);
  }

  async function run(entry: string, opts: { components?: unknown[] } = {}) {
    const out = path.join(root, "dist-" + Math.random().toString(36).slice(2));
    writeFileSync(path.join(root, "index.html"), '<script type="module" src="/main.js"></script>');
    writeFileSync(path.join(root, "main.js"), entry);
    const { afThirdPartyLicenses } = await import(pathToFileURL(path.resolve(__dirname, "../../scripts/afLicenses.js")).href);
    const warnings: string[] = [];
    const logger = {
      info() {},
      warn: (m: string) => warnings.push(m),
      warnOnce: (m: string) => warnings.push(m),
      error() {},
      clearScreen() {},
      hasErrorLogged: () => false,
      hasWarned: false,
    };
    await build({
      root,
      configFile: false,
      customLogger: logger,
      plugins: [afThirdPartyLicenses(opts)],
      // 0: a fixture font is a few bytes, and Vite inlines anything under 4 kB into the CSS instead of emitting it.
      build: { outDir: out, emptyOutDir: true, minify: true, assetsInlineLimit: 0 },
    });
    return { out, warnings, md: () => readFileSync(path.join(out, "third-party-licenses.md"), "utf8") };
  }

  it("writes the file for the packages that are in the bundle, and not for the ones that are not", async () => {
    fakePkg("in-bundle", "MIT", MIT("In Bundle Authors"));
    fakePkg("not-imported", "MIT", MIT("Nobody"));
    const r = await run('import d from "in-bundle";\nconsole.log(d);\n');
    expect(r.md()).toContain("### in-bundle 2.0.0");
    expect(r.md()).toContain("Copyright (c) In Bundle Authors");
    expect(r.md()).not.toContain("not-imported");
    // The .txt is the same bytes, for a deployment that downloads unknown extensions.
    expect(readFileSync(path.join(r.out, "third-party-licenses.txt"), "utf8")).toBe(r.md());
  });

  it("lists a package that is only a side-effect stylesheet import (no JS rendered), and fails on a GPL one", async () => {
    fakePkg("styles-only", "ISC", ISC, { "style.css": "body{color:red}\n" });
    const r = await run('import "styles-only/style.css";\nconsole.log(1);\n');
    expect(r.md()).toContain("### styles-only 2.0.0");
    expect(r.md()).toContain("Copyright (c) 2021 Some Author");

    fakePkg("styles-gpl", "GPL-3.0-only", "GNU GENERAL PUBLIC LICENSE", { "style.css": "body{color:blue}\n" });
    await expect(run('import "styles-gpl/style.css";\nconsole.log(1);\n')).rejects.toThrow(/forbidden licence.*styles-gpl@2\.0\.0/);
  });

  it("lists a package that only ships a font the stylesheet refers to, from a real node_modules directory", async () => {
    // The emitted asset's originalFileNames are relative to the project root ("node_modules/…"):
    // that must still name the package.
    fakePkg("font-only", "MIT", MIT("Font Authors"), { "f.woff2": "wOF2-fake-font-bytes" });
    mkdirSync(path.join(root, "src"), { recursive: true });
    writeFileSync(
      path.join(root, "src", "app.css"),
      '@font-face{font-family:F;src:url("../node_modules/font-only/f.woff2") format("woff2")}\nbody{font-family:F}\n',
    );
    const r = await run('import "./src/app.css";\nconsole.log(1);\n');
    expect(r.md()).toContain("### font-only 2.0.0");
    expect(r.md()).toContain("Copyright (c) Font Authors");
  });

  it("fails the build on a GPL package", async () => {
    fakePkg("copyleft", "GPL-3.0-only", "GNU GENERAL PUBLIC LICENSE");
    await expect(run('import d from "copyleft";\nconsole.log(d);\n')).rejects.toThrow(/forbidden licence.*copyleft@2\.0\.0/);
  });

  it("builds, lists, and warns by name for a package whose licence needs a review", async () => {
    fakePkg("weak", "MPL-2.0", "Mozilla Public License");
    const r = await run('import d from "weak";\nconsole.log(d);\n');
    expect(r.md()).toContain("- Licence: MPL-2.0");
    expect(r.warnings.join("\n")).toMatch(/need a review[^\n]*weak@2\.0\.0 \(MPL-2\.0\)/);
  });

  it("warns by name for a package that ships no licence file", async () => {
    fakePkg("textless", "MIT", null);
    const r = await run('import d from "textless";\nconsole.log(d);\n');
    expect(r.md()).toContain("the package ships no licence file");
    expect(r.warnings.join("\n")).toMatch(/ship no licence file[^\n]*textless@2\.0\.0/);
  });

  it("lists the copied-in parts of a package outside the bundle graph", async () => {
    fakePkg("copied", "Apache-2.0", MIT("Copied"), {});
    const dir = path.join(root, "node_modules", "copied");
    mkdirSync(path.join(dir, "fonts"), { recursive: true });
    writeFileSync(path.join(dir, "fonts", "LICENSE_X"), "Copyright (c) 2007 Part Vendor\n\nPart licence text.\n");
    const r = await run('console.log(1);\n', {
      components: [{ packageDir: dir, parts: [{ name: "fonts", file: "fonts/LICENSE_X", license: "GPL-2.0-only WITH Font-exception-2.0" }] }],
    });
    expect(r.md()).toContain("### copied (fonts) 2.0.0");
    expect(r.md()).toContain("Copyright (c) 2007 Part Vendor");
    expect(r.warnings.join("\n")).toMatch(/need a review[^\n]*copied \(fonts\)@2\.0\.0/);
  });
});

// The real thing, once: what the production build is configured to ship from pdfjs-dist must have
// a licence file each, with the licence the vite config states, so a pdf.js upgrade that moves or
// renames one fails here instead of dropping a notice.
describe("pdfjs-dist's copied assets", () => {
  it("each copied part has a licence file", async () => {
    const cfg = readFileSync(path.resolve(__dirname, "../../vite.config.js"), "utf8");
    const parts = [...cfg.matchAll(/file: "([^"]+)"/g)].map((m) => m[1]);
    expect(parts).toEqual(["cmaps/LICENSE", "standard_fonts/LICENSE_FOXIT", "standard_fonts/LICENSE_LIBERATION"]);
    const dir = path.resolve(__dirname, "../../node_modules/pdfjs-dist");
    const ps = lic.readPackages([], [
      { packageDir: dir, parts: parts.map((file) => ({ name: file, file, license: "BSD-3-Clause" })) },
    ]);
    expect(ps).toHaveLength(3);
    for (const p of ps) expect(p.noText, p.name).toBe(false);
    vi.restoreAllMocks();
  });
});
