// The Console's third-party licence file (scripts/afLicenses.js). The plugin is what makes the
// shipped bundle carry its dependencies' notices and what stops a GPL package from shipping, so the
// pieces that decide those are tested directly and the plugin through real builds.
import { mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { createHash } from "node:crypto";
import { tmpdir } from "node:os";
import path from "node:path";
import { pathToFileURL } from "node:url";
import { afterAll, describe, expect, it } from "vitest";
import { build } from "vite";
import * as lic from "../../scripts/afLicenses.js";
import { isPdfjsLiberationFile, LIBERATION_SANS_FILES, pdfjsLicenseParts } from "../../scripts/pdfjsLicenseParts.js";

// The standard MIT text, grant through disclaimer, as a LICENSE file has it.
const MIT_TERMS = `Permission is hereby granted, free of charge, to any person obtaining a copy of this software and associated documentation files (the "Software"), to deal in the Software without restriction, including without limitation the rights to use, copy, modify, merge, publish, distribute, sublicense, and/or sell copies of the Software, and to permit persons to whom the Software is furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY, FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM, OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE SOFTWARE.`;
const MIT = (who: string) => `MIT License\n\nCopyright (c) ${who}\n\n${MIT_TERMS}\n`;

// The standard MIT text as a README quotes it (fastdom's), with straight quotes.
const FULL_MIT = `(The MIT License)

Copyright (c) 2016 R. Eadme

Permission is hereby granted, free of charge, to any person obtaining a copy of this software and associated documentation files (the 'Software'), to deal in the Software without restriction, including without limitation the rights to use, copy, modify, merge, publish, distribute, sublicense, and/or sell copies of the Software, and to permit persons to whom the Software is furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED 'AS IS', WITHOUT WARRANTY OF ANY KIND, EXPRESS OR IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY, FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM, OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE SOFTWARE.`;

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
    // A missing operator hides the rest from the parser, not from the check.
    ["MIT GPL-3.0-only", "forbidden"],
    ["MIT OR ??? OR GPL-3.0-only", "forbidden"],
    ["GPL-3.0-only MIT", "forbidden"],
    ["MIT Apache-2.0", "review"],
    // Not an SPDX id: no reason to pass, and no reason to lower the bar for a forbidden one.
    ["MIT OR ???", "review"],
    ["MIT WITH ???", "review"],
    ["GPL-3.0-only WITH ???", "forbidden"],
    // A broken expression that read a forbidden term is no evidence the recipient may choose another.
    ["GPL-3.0-only OR ???", "forbidden"],
    ["(MIT OR GPL-3.0-only", "forbidden"],
    ["MIT WITH made-up-exception", "review"],
    ["Apache-2.0 WITH made-up-exception", "review"],
    ["GPL-3.0-only WITH made-up-exception", "forbidden"],
    ["SSPL-1.0 WITH Classpath-exception-2.0", "forbidden"],
    ["GPL-2.0-only WITH Liberation-exception-1.1", "review"],
    // The SIL Open Font License is permitted (decided on #6679); a GPL font exception stays a review.
    ["OFL-1.1", "permitted"],
    ["MIT AND OFL-1.1", "permitted"],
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

  it("recognises the standard MIT text across line wraps, and nothing less", () => {
    const wrapped = `MIT License\n\nCopyright (c) X\n\n${MIT_TERMS.replace(/ /g, "\n")}\n`;
    expect(lic.isFullMit(MIT("X"))).toBe(true);
    expect(lic.isExactMit(MIT("X"))).toBe(true);
    expect(lic.isFullMit(wrapped)).toBe(true);
    expect(lic.isExactMit(wrapped)).toBe(true);
    expect(lic.isFullMit("Do what you like.")).toBe(false);
    expect(lic.isExactMit("Do what you like.")).toBe(false);
    // Extra terms: still contains the standard text, but is not exactly it.
    expect(lic.isFullMit(MIT("X") + "\nNo evil.\n")).toBe(true);
    expect(lic.isExactMit(MIT("X") + "\nNo evil.\n")).toBe(false);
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

  it("says which holder goes with which text when a package has files of different holders", () => {
    const mpl = "Mozilla Public License Version 2.0\n\n1. Definitions\n";
    const dir = make("two-holders", { license: "(MPL-2.0 OR Apache-2.0)" }, {
      LICENSE: "Copyright 2020 Alpha Org\n\nApache License\nVersion 2.0, January 2004\n\nTERMS\n",
      "LICENSE-MPL": "Copyright 2019 Beta Org\n\n" + mpl,
    });
    const other = make("shares-mpl", { license: "MPL-2.0" }, { LICENSE: mpl });
    const md = lic.renderMarkdown(lic.readPackages([dir, other]));
    expect(md).toMatch(
      /### two-holders[\s\S]*?- Licence text: LICENSE \(Apache-2\.0\): text (\d+) below, Copyright 2020 Alpha Org; LICENSE-MPL \(MPL-2\.0\): text (\d+) below, Copyright 2019 Beta Org/,
    );
    // The package that has only the MPL text points at the same number, and it is stored once.
    const mplNo = /LICENSE-MPL \(MPL-2\.0\): text (\d+) below/.exec(md)![1];
    expect(md).toMatch(new RegExp(`### shares-mpl[\\s\\S]*?- Licence text: text ${mplNo} below`));
    expect(md.match(/Mozilla Public License Version 2\.0/g)).toHaveLength(1);
  });

  it("uses the README's License section when the package ships no licence file", () => {
    const dir = make("readme-only", { license: "MIT", author: "Someone Else" }, {
      "README.md": `# readme-only\n\n## Usage\n\nuse it\n\n## License\n\n${FULL_MIT}\n\n## Credits\n\nthanks\n`,
    });
    const [p] = lic.readPackages([dir]);
    expect(p.noText).toBe(false);
    expect(p.notice).toEqual(["Copyright (c) 2016 R. Eadme"]);
    expect(p.files[0].body).toContain("Permission is hereby granted");
    expect(p.files[0].body).not.toContain("thanks");
  });

  it("does not take a README that only names a licence", () => {
    const dir = make("says-mit", { license: "MIT", author: "A. Uthor" }, { "README.md": "# x\n\n## License\n\nMIT\n" });
    const [p] = lic.readPackages([dir]);
    expect(p.noText).toBe(true);
    expect(p.notice).toEqual(["by A. Uthor (as named in package.json)"]);
  });

  it("does not take a README that quotes only part of the MIT text, however many of its phrases it has", () => {
    const abridged =
      "Permission is hereby granted, free of charge, to any person obtaining a copy of this software, to deal in it.\n\nThe above copyright notice and this permission notice shall be included in all copies.\n\nTHE SOFTWARE IS PROVIDED 'AS IS', WITHOUT WARRANTY OF ANY KIND.\n";
    const dir = make("grant-only", { license: "MIT" }, { "README.md": `# x\n\n## License\n\n${abridged}` });
    expect(lic.readPackages([dir])[0].noText).toBe(true);
    expect(lic.isFullMit(abridged)).toBe(false);
    // Quotes and line breaks do not matter.
    expect(lic.isFullMit(FULL_MIT.replace(/'/g, '"').replace(/ /g, "\n"))).toBe(true);
  });

  it("keeps a NOTICE file apart from the licence: it neither replaces the README's text nor counts as one", () => {
    const readme = `# x\n\n## License\n\n${FULL_MIT}\n`;
    const both = make("notice-and-readme", { license: "MIT" }, { "README.md": readme, NOTICE: "Thanks to Third Party for the parser.\n" });
    const onlyNotice = make("notice-only", { license: "Apache-2.0" }, { NOTICE: "Thanks to Third Party for the parser.\n" });
    const [a, b] = lic.readPackages([both, onlyNotice]);
    expect(a.noText).toBe(false);
    expect(a.files.map((f: { label: string }) => f.label)).toEqual(["README.md (License section)"]);
    expect(a.extra.map((f: { label: string }) => f.label)).toEqual(["NOTICE"]);
    // Only an acknowledgement: still "no licence text", and still reported as such.
    expect(b.noText).toBe(true);
    expect(b.files).toEqual([]);
    const md = lic.renderMarkdown([a, b]);
    expect(md).toMatch(/### notice-and-readme[\s\S]*?- Licence text: text \d+ below\n- Notice file: NOTICE: text \d+ below/);
    expect(md).toMatch(/### notice-only[\s\S]*?- Licence text: the package ships no licence file/);
  });

  it("keeps a NOTICE that is only a copyright line, and shows its holder when LICENSE names none", () => {
    const apache = "Apache License\nVersion 2.0, January 2004\n\nTERMS AND CONDITIONS\n";
    const dir = make("notice-copyright", { license: "Apache-2.0" }, { LICENSE: apache, NOTICE: "Copyright (c) 2024 Example Authors\n" });
    const [p] = lic.readPackages([dir]);
    expect(p.notice).toEqual(["Copyright (c) 2024 Example Authors"]);
    expect(p.extra).toHaveLength(1);
    expect(p.extra[0].body).toBe("Copyright (c) 2024 Example Authors");
    const md = lic.renderMarkdown([p]);
    expect(md).toContain("- Copyright: Copyright (c) 2024 Example Authors");
    expect(md).toMatch(/- Notice file: NOTICE: text \d+ below/);
    expect(md).toMatch(/```text\nCopyright \(c\) 2024 Example Authors\n```/);
  });

  it("tells the 3-clause and 4-clause BSD licences apart", () => {
    const bsd3 = "Copyright (c) 2010 A\n\nRedistribution and use in source and binary forms, with or without modification, are permitted provided that:\n1. Redistributions of source code retain the notice.\n2. Redistributions in binary form reproduce the notice.\n3. Neither the name of the author nor the names of contributors may be used to endorse products.\n";
    const bsd4 = bsd3.replace("3. Neither", "3. All advertising materials mentioning features of this software must display an acknowledgement.\n4. Neither");
    const bsd2 = bsd3.replace(/3\. Neither.*\n/, "");
    const dirs = [make("bsd-three", {}, { LICENSE: bsd3 }), make("bsd-four", {}, { LICENSE: bsd4 }), make("bsd-two", {}, { LICENSE: bsd2 })];
    const ids = Object.fromEntries(lic.readPackages(dirs).map((p: { name: string; files: Array<{ id: string }> }) => [p.name, p.files[0].id]));
    expect(ids).toEqual({ "bsd-three": "BSD-3-Clause", "bsd-four": "BSD-4-Clause", "bsd-two": "BSD-2-Clause" });
  });

  it("keeps the package's own header notice when a NOTICE file adds another holder's", () => {
    const apache = "Apache License\nVersion 2.0, January 2004\n\nTERMS AND CONDITIONS\n";
    const dir = make("own-and-bundled", { license: "Apache-2.0", main: "index.js" }, {
      LICENSE: apache,
      "index.js": "/*! Copyright 2024 Package Author A */\n",
      NOTICE: "Copyright (c) 2020 Bundled Part Author B\n",
    });
    expect(lic.readPackages([dir])[0].notice).toEqual(["Copyright 2024 Package Author A", "Copyright (c) 2020 Bundled Part Author B"]);
  });

  it("infers MIT for a package with no licence field only from the whole standard text", () => {
    const abridged = "Permission is hereby granted, free of charge, to any person obtaining a copy of this software.\n\nThe above copyright notice and this permission notice shall be included.\n\nTHE SOFTWARE IS PROVIDED \"AS IS\", WITHOUT WARRANTY OF ANY KIND.\n";
    const modified = MIT("Mod Authors") + "\nAdditionally, you may not use this software for evil.\n";
    const dirs = [
      make("infer-full", {}, { LICENSE: MIT("Full Authors") }),
      make("infer-abridged", {}, { LICENSE: abridged }),
      // The whole standard text plus a condition of its own is not MIT's terms.
      make("infer-modified", {}, { LICENSE: modified }),
    ];
    const byName = Object.fromEntries(lic.readPackages(dirs).map((p: { name: string; files: Array<{ body: string }> }) => [p.name, p]));
    expect(byName["infer-full"]).toMatchObject({ license: "MIT", class: "permitted" });
    expect(byName["infer-abridged"]).toMatchObject({ license: "UNKNOWN", class: "review" });
    expect(byName["infer-modified"]).toMatchObject({ license: "UNKNOWN", class: "review" });
    // ...but its text is still listed, not hidden.
    expect(byName["infer-modified"].files[0].body).toContain("evil");
  });

  it("infers an id for a package with several licence files only when every one is exactly MIT", () => {
    const worded = "Copyright (c) 2020 Other\n\nYou may use this software for anything except evil.\n";
    const dirs = [
      make("infer-two-mit", {}, { LICENSE: MIT("One Authors"), "LICENSE-CODE": MIT("Two Authors") }),
      // An exact MIT file next to a differently worded one: the second file's terms must not be hidden
      // behind a confident "MIT".
      make("infer-mixed", {}, { LICENSE: MIT("One Authors"), "LICENSE-DATA": worded }),
    ];
    const byName = Object.fromEntries(lic.readPackages(dirs).map((p: { name: string; files: Array<{ label: string }> }) => [p.name, p]));
    expect(byName["infer-two-mit"]).toMatchObject({ license: "MIT", class: "permitted" });
    expect(byName["infer-mixed"]).toMatchObject({ license: "UNKNOWN", class: "review" });
    expect(byName["infer-mixed"].files.map((f: { label: string }) => f.label).sort()).toEqual(["LICENSE", "LICENSE-DATA"]);
  });

  it("does not infer an id for an undeclared package that ships no licence file", () => {
    // `[].every(...)` is true: without the explicit non-empty check, no files would read as "all MIT".
    const dirs = [make("infer-none", {}, {}), make("infer-notice-only", {}, { NOTICE: "Thanks to Third Party.\n" })];
    for (const p of lic.readPackages(dirs)) {
      expect(p).toMatchObject({ license: "UNKNOWN", class: "review", noText: true });
    }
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

describe("cssReferences", () => {
  it.each([
    ["quoted, single-quoted and bare url()", `url("../a/f.woff2"), url('pkg/g.png'), url(~alias/i.svg)`, ["../a/f.woff2", "pkg/g.png", "~alias/i.svg"]],
    ["inner spaces", `url( "../a/f.woff2" )`, ["../a/f.woff2"]],
    ["image-set() strings, one per candidate, not the descriptor or type()", `image-set("a.png" 1x, 'b.png' 2x type("image/png"))`, ["a.png", "b.png"]],
    ["a prefixed image-set() with an unquoted candidate", `-webkit-image-set(../a.png 1x)`, ["../a.png"]],
    ["url() and functions inside image-set()", `image-set(url(a.png) 1x, var(--x) 2x, linear-gradient(red, blue) 3x, "b.png" 4x)`, ["a.png", "b.png"]],
    ["CSS escapes are removed", `url("a\\ b.png") url(c\\)d.png)`, ["a b.png", "c)d.png"]],
    ["an escaped ) in a url() does not end the image-set() around it", `image-set(url(a\\)b.png) 1x, "c.png" 2x)`, ["a)b.png", "c.png"]],
    ["data:, http(s):, protocol-relative and fragment-only name nothing", `url(data:image/png;base64,AAAA) url(https://x.invalid/f) url(//x.invalid/f) url(#frag) image-set("data:image/png;base64,AAAA" 1x)`, []],
    ["a function inside url() names nothing", `url(var(--x))`, []],
    ["what Vite does not rewrite names nothing", `URL("a.png") my-url("b.png") IMAGE-SET("c.png" 1x) image-set("d element(1).png" 1x)`, []],
    ["an unclosed image-set( in a string names nothing", `"use image-set(100%"`, []],
    ["a value with no reference", `"Fira Code", monospace`, []],
  ])("%s", (_name, value, want) => {
    expect(lic.cssReferences(value as string)).toEqual(want);
  });

  it("the PostCSS companion does nothing outside a build, where no resolver was configured", async () => {
    const companion = lic.afThirdPartyLicenses().postcssPlugin();
    const css = { walkDecls: () => expect.fail("no declaration is read without a resolver") };
    await companion.OnceExit(css, { result: { messages: [], opts: { from: "/x/a.css" } } });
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

  // `inline`: keep Vite's default `assetsInlineLimit` (4 kB) instead of 0, so a small file is inlined into the CSS.
  // `worker`: pass the plugin's worker half to `worker.plugins`, the way vite.config.js does.
  async function run(entry: string, opts: { components?: unknown[]; inline?: boolean; worker?: boolean; plugin?: any; alias?: Record<string, string> } = {}) {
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
    const licenses = opts.plugin ?? afThirdPartyLicenses({ components: opts.components });
    await build({
      root,
      configFile: false,
      customLogger: logger,
      resolve: opts.alias ? { alias: opts.alias } : undefined,
      plugins: [licenses],
      worker: opts.worker ? { plugins: () => [licenses.workerPlugin()] } : undefined,
      css: { postcss: { plugins: [licenses.postcssPlugin()] } },
      // 0: a fixture font is a few bytes, and Vite inlines anything under 4 kB into the CSS instead of emitting it.
      build: { outDir: out, emptyOutDir: true, minify: true, ...(opts.inline ? {} : { assetsInlineLimit: 0 }) },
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

  it("lists packages reached only through bare and nested relative CSS @imports", async () => {
    fakePkg("css-imported", "MIT", MIT("CSS Import Authors"), { "style.css": "body{color:red}" });
    fakePkg("@fixture/css-nested", "ISC", ISC, { "style.css": "p{color:blue}" });
    mkdirSync(path.join(root, "src"), { recursive: true });
    writeFileSync(path.join(root, "src", "imports.css"), '@import "css-imported/style.css";\n@import "./nested.css";');
    writeFileSync(path.join(root, "src", "nested.css"), '@import url("../node_modules/@fixture/css-nested/style.css") print;');

    const plugin = lic.afThirdPartyLicenses();
    const entry = 'import "./src/imports.css";';
    const r = await run(entry, { plugin });
    expect(r.md()).toContain("### css-imported 2.0.0");
    expect(r.md()).toContain("Copyright (c) CSS Import Authors");
    expect(r.md()).toContain("### @fixture/css-nested 2.0.0");

    writeFileSync(path.join(root, "src", "imports.css"), "body{color:black}");
    const rebuilt = await run(entry, { plugin });
    expect(rebuilt.md()).not.toContain("css-imported");
    expect(rebuilt.md()).not.toContain("@fixture/css-nested");
  });

  it("fails on a forbidden licence from a CSS @import when the stylesheet ships", async () => {
    fakePkg("css-imported-gpl", "GPL-3.0-only", "GNU GENERAL PUBLIC LICENSE", { "style.css": "p{color:green}" });
    writeFileSync(path.join(root, "forbidden.css"), '@import "css-imported-gpl/style.css";');
    const forbidden = /forbidden licence.*css-imported-gpl@2\.0\.0/;
    await expect(run('import "./forbidden.css";')).rejects.toThrow(forbidden);

    const unused = await run('import css from "./forbidden.css?inline";\nconsole.log(1);');
    expect(unused.md()).not.toContain("css-imported-gpl");
    await expect(run('import css from "./forbidden.css?inline";\nconsole.log(css);')).rejects.toThrow(forbidden);
  });

  it("lists a package that only a ?worker entry imports, once the worker build reports its modules", async () => {
    fakePkg("worker-only", "MIT", MIT("Worker Authors"));
    fakePkg("worker-gpl", "GPL-3.0-only", "GNU GENERAL PUBLIC LICENSE");
    writeFileSync(path.join(root, "w.js"), 'import d from "worker-only";\nself.postMessage(d);\n');
    const entry = 'import W from "./w.js?worker";\nconsole.log(W);\n';
    // The worker is bundled by its own build and the main build re-emits it as an asset that names no
    // module: without the worker half of the plugin the package is silently absent.
    const without = await run(entry);
    expect(without.md()).not.toContain("worker-only");
    const r = await run(entry, { worker: true });
    expect(r.md()).toContain("### worker-only 2.0.0");
    expect(r.md()).toContain("Copyright (c) Worker Authors");
    // And the forbidden-licence gate sees it too.
    writeFileSync(path.join(root, "w.js"), 'import d from "worker-gpl";\nself.postMessage(d);\n');
    await expect(run(entry, { worker: true })).rejects.toThrow(/forbidden licence.*worker-gpl@2\.0\.0/);
  });

  it("one plugin instance rebuilt (build --watch): a removed package, main or worker, leaves the list; an unchanged worker's stays", async () => {
    const { afThirdPartyLicenses } = await import(pathToFileURL(path.resolve(__dirname, "../../scripts/afLicenses.js")).href);
    fakePkg("rb-main-a", "MIT", MIT("Main A"));
    fakePkg("rb-main-b", "MIT", MIT("Main B"));
    fakePkg("rb-worker-a", "MIT", MIT("Worker A"));
    fakePkg("rb-worker-b", "MIT", MIT("Worker B"));
    const plugin = afThirdPartyLicenses();
    writeFileSync(path.join(root, "w.js"), 'import d from "rb-worker-a";\nself.postMessage(d);\n');
    const entry = (m: string) => `import W from "./w.js?worker";\nimport d from "${m}";\nconsole.log(W, d);\n`;
    const first = await run(entry("rb-main-a"), { worker: true, plugin });
    expect(first.md()).toContain("### rb-main-a 2.0.0");
    expect(first.md()).toContain("### rb-worker-a 2.0.0");
    // The main entry changes, the worker does not.
    const second = await run(entry("rb-main-b"), { worker: true, plugin });
    expect(second.md()).toContain("### rb-main-b 2.0.0");
    expect(second.md()).not.toContain("rb-main-a");
    expect(second.md()).toContain("### rb-worker-a 2.0.0");
    // The worker changes: its old package is replaced, not kept.
    writeFileSync(path.join(root, "w.js"), 'import d from "rb-worker-b";\nself.postMessage(d);\n');
    const third = await run(entry("rb-main-b"), { worker: true, plugin });
    expect(third.md()).toContain("### rb-worker-b 2.0.0");
    expect(third.md()).not.toContain("rb-worker-a");
    // The worker bundle is cached by Vite and its plugins do not run (a main-only rebuild stands in for
    // that): the packages it reported earlier must stay listed while the main entry still imports it.
    const cached = await run(entry("rb-main-a"), { worker: false, plugin });
    expect(cached.md()).toContain("### rb-main-a 2.0.0");
    expect(cached.md()).not.toContain("rb-main-b");
    expect(cached.md()).toContain("### rb-worker-b 2.0.0");
  });

  it("lists a package whose font or image a stylesheet inlines (under assetsInlineLimit), and not one it only mentions in a comment", async () => {
    fakePkg("inlined-font", "MIT", MIT("Inlined Authors"), { "f.woff2": "wOF2-tiny" });
    fakePkg("inlined-img", "ISC", ISC, { "i.svg": "<svg/>" });
    fakePkg("commented-out", "GPL-3.0-only", "GNU GENERAL PUBLIC LICENSE", { "c.woff2": "wOF2-tiny" });
    mkdirSync(path.join(root, "src"), { recursive: true });
    writeFileSync(
      path.join(root, "src", "inline.css"),
      [
        '/* url("../node_modules/commented-out/c.woff2") */',
        '@font-face{font-family:F;src:url("../node_modules/inlined-font/f.woff2?v=1#x") format("woff2")}',
        "body{background:url(../node_modules/inlined-img/i.svg)}",
        'i{background:url("data:image/png;base64,AAAA");cursor:url(https://example.invalid/c.cur)}',
        "",
      ].join("\n"),
    );
    const r = await run('import "./src/inline.css";\nconsole.log(1);\n', { inline: true });
    // Inlined: no asset was emitted for the font and the CSS carries it as a data URI, so only the
    // stylesheet's own url() names the package.
    const assets = readdirSync(path.join(r.out, "assets"));
    expect(assets.filter((f) => !f.endsWith(".js") && !f.endsWith(".css"))).toEqual([]);
    const css = assets.filter((f) => f.endsWith(".css")).map((f) => readFileSync(path.join(r.out, "assets", f), "utf8")).join("\n");
    expect(css).toContain("data:");
    expect(css).not.toContain("node_modules");
    // Control: with inlining off the same stylesheet is found through the emitted asset instead.
    const emitted = await run('import "./src/inline.css";\nconsole.log(1);\n');
    expect(readdirSync(path.join(emitted.out, "assets")).some((f) => f.endsWith(".woff2"))).toBe(true);
    expect(emitted.md()).toContain("### inlined-font 2.0.0");
    expect(r.md()).toContain("### inlined-font 2.0.0");
    expect(r.md()).toContain("Copyright (c) Inlined Authors");
    expect(r.md()).toContain("### inlined-img 2.0.0");
    expect(r.md()).not.toContain("commented-out");
  });

  it("lists a package whose inlined asset is referenced only by an @imported stylesheet, resolved from that file", async () => {
    fakePkg("imported-inline-font", "MIT", MIT("Imported Inline Authors"), { "f.woff2": "wOF2-tiny" });
    fakePkg("imported-inline-img", "ISC", ISC, { "i.svg": "<svg/>" });
    fakePkg("imported-inline-set", "MIT", MIT("Image Set Authors"), { "s.png": "tiny" });
    // The stylesheet of one package pointing at a file of another: only the second url() names it.
    fakePkg("imported-theme", "MIT", MIT("Theme Authors"), { "style.css": 'i{background:url("../imported-inline-img/i.svg")}' });
    mkdirSync(path.join(root, "src", "deep"), { recursive: true });
    writeFileSync(path.join(root, "src", "outer.css"), '@import "./deep/nested.css";\n@import "imported-theme/style.css";');
    // One level below the importing stylesheet: the reference resolves only from this file's directory.
    writeFileSync(
      path.join(root, "src", "deep", "nested.css"),
      '@font-face{font-family:F;src:url("../../node_modules/imported-inline-font/f.woff2")}\nbody{font-family:F}\ni{background-image:image-set("../../node_modules/imported-inline-set/s.png" 1x)}',
    );
    const r = await run('import "./src/outer.css";\nconsole.log(1);\n', { inline: true });
    const assets = readdirSync(path.join(r.out, "assets"));
    expect(assets.filter((f) => !f.endsWith(".js") && !f.endsWith(".css"))).toEqual([]);
    expect(r.md()).toContain("### imported-inline-font 2.0.0");
    expect(r.md()).toContain("Copyright (c) Imported Inline Authors");
    expect(r.md()).toContain("### imported-inline-img 2.0.0");
    expect(r.md()).toContain("### imported-inline-set 2.0.0");
  });

  it("fails on a forbidden licence on an asset inlined from an @imported stylesheet, only when the stylesheet ships", async () => {
    fakePkg("imported-gpl-font", "GPL-3.0-only", "GNU GENERAL PUBLIC LICENSE", { "f.woff2": "wOF2-tiny" });
    writeFileSync(path.join(root, "gpl-outer.css"), '@import "./gpl-nested.css";');
    writeFileSync(path.join(root, "gpl-nested.css"), '@font-face{font-family:G;src:url("./node_modules/imported-gpl-font/f.woff2")}');
    const forbidden = /forbidden licence.*imported-gpl-font@2\.0\.0/;
    await expect(run('import "./gpl-outer.css";', { inline: true })).rejects.toThrow(forbidden);

    const unused = await run('import css from "./gpl-outer.css?inline";\nconsole.log(1);', { inline: true });
    expect(unused.md()).not.toContain("imported-gpl-font");
    await expect(run('import css from "./gpl-outer.css?inline";\nconsole.log(css);', { inline: true })).rejects.toThrow(forbidden);
  });

  it.each([
    ["a package specifier in url()", "spec", (pkg: string) => `url("${pkg}/f.png")`],
    ["a scoped specifier with query and fragment", "scoped", (pkg: string) => `url(${pkg}/f.png?v=1#x/y)`],
    ["a resolve alias in url()", "aliased", () => `url("@assets/f.png")`],
    ["an image-set() string", "imageset", (pkg: string) => `image-set("./node_modules/${pkg}/f.png" 1x)`],
    ["a package specifier as an image-set() string", "imageset-spec", (pkg: string) => `image-set("${pkg}/f.png" 1x)`],
    ["a root-absolute url()", "rooted", (pkg: string) => `url(/node_modules/${pkg}/f.png)`],
    ["a relative url() without ./", "relative", (pkg: string) => `url(node_modules/${pkg}/f.png)`],
    ["a percent-encoded url()", "encoded", (pkg: string) => `url("${pkg}/f%20g.png")`],
  ])("finds an inlined asset referenced by %s, imported or not, and fails on a GPL one", async (_name, kind, ref) => {
    const scope = kind === "scoped" ? "@fixture/" : "";
    const ok = `${scope}ref-${kind}`;
    const gpl = `${scope}ref-${kind}-gpl`;
    const files = { "f.png": "tiny", "f g.png": "tiny" };
    fakePkg(ok, "MIT", MIT("Ref Authors"), files);
    fakePkg(gpl, "GPL-3.0-only", "GNU GENERAL PUBLIC LICENSE", files);
    const alias = (pkg: string) => ({ "@assets": path.join(root, "node_modules", pkg) });
    const entry = `import "./${kind}.css";`;
    for (const imported of [false, true]) {
      const write = (pkg: string) => {
        const rule = `body{background-image:${ref(pkg)}}`;
        writeFileSync(path.join(root, `${kind}.css`), imported ? `@import "./${kind}-part.css";` : rule);
        writeFileSync(path.join(root, `${kind}-part.css`), rule);
      };
      write(ok);
      const r = await run(entry, { inline: true, alias: alias(ok) });
      const assets = readdirSync(path.join(r.out, "assets"));
      expect(assets.filter((f) => !f.endsWith(".js") && !f.endsWith(".css"))).toEqual([]);
      expect(assets.filter((f) => f.endsWith(".css")).map((f) => readFileSync(path.join(r.out, "assets", f), "utf8")).join("")).toContain("data:");
      expect(r.md()).toContain(`### ${ok} 2.0.0`);

      write(gpl);
      const escaped = gpl.replace("/", "\\/");
      await expect(run(entry, { inline: true, alias: alias(gpl) })).rejects.toThrow(new RegExp(`forbidden licence.*${escaped}@2\\.0\\.0`));
    }
  });

  it("does not fail a build on text Vite leaves alone, however much it looks like a reference", async () => {
    fakePkg("ref-ignored-gpl", "GPL-3.0-only", "GNU GENERAL PUBLIC LICENSE", { "f.png": "tiny" });
    const value = [
      'URL("ref-ignored-gpl/f.png")',
      'my-url("ref-ignored-gpl/f.png")',
      "my-url(100%)",
      'IMAGE-SET("ref-ignored-gpl/f.png" 1x)',
      '"use image-set(100%"',
      '"image-set(ref-ignored-gpl/f.png"',
    ];
    writeFileSync(path.join(root, "ignored.css"), `body{${value.map((v, i) => `--v${i}:${v}`).join(";")}}`);
    const r = await run('import "./ignored.css";', { inline: true });
    expect(r.md()).not.toContain("ref-ignored-gpl");
  });

  it("finds an inlined asset of a stylesheet imported with ?direct, which PostCSS sees without the query", async () => {
    fakePkg("ref-direct", "MIT", MIT("Direct Ref"), { "f.png": "tiny", "style.css": "p{color:blue}" });
    fakePkg("ref-direct-import", "ISC", ISC, { "style.css": "p{color:red}" });
    writeFileSync(path.join(root, "direct.css"), '@import "ref-direct-import/style.css";\nbody{background:url("ref-direct/f.png")}');
    const r = await run('import "./direct.css?direct";', { inline: true });
    expect(r.md()).toContain("### ref-direct 2.0.0");
    expect(r.md()).toContain("### ref-direct-import 2.0.0");
  });

  it("forgets a stylesheet reference that a rebuild of the same plugin instance no longer has", async () => {
    fakePkg("ref-removed", "MIT", MIT("Removed Ref"), { "f.png": "tiny" });
    writeFileSync(path.join(root, "removed.css"), 'body{background:url("ref-removed/f.png")}');
    const plugin = lic.afThirdPartyLicenses();
    const first = await run('import "./removed.css";', { inline: true, plugin });
    expect(first.md()).toContain("### ref-removed 2.0.0");
    writeFileSync(path.join(root, "removed.css"), "body{color:black}");
    const second = await run('import "./removed.css";', { inline: true, plugin });
    expect(second.md()).not.toContain("ref-removed");
  });

  it("does not list, or fail on, a package whose only trace is a loaded JSON file that tree-shaking dropped", async () => {
    fakePkg("gpl-json", "GPL-3.0-only", "GNU GENERAL PUBLIC LICENSE");
    fakePkg("json-user", "MIT", MIT("Json User"));
    // package.json is loaded by Vite as a module, but the unused import leaves nothing in the output.
    const r = await run('import unused from "gpl-json/package.json";\nimport d from "json-user";\nconsole.log(d);\n');
    expect(r.md()).toContain("### json-user 2.0.0");
    expect(r.md()).not.toContain("gpl-json");
  });

  it("treats a stylesheet imported as a string by what it renders: unused ?inline ships nothing, used ?inline ships its package", async () => {
    fakePkg("gpl-inline", "GPL-3.0-only", "GNU GENERAL PUBLIC LICENSE", { "style.css": "body{color:red}\n" });
    fakePkg("inline-user", "MIT", MIT("Inline User"), { "style.css": "body{color:green}\n" });
    const unused = await run('import unused from "gpl-inline/style.css?inline";\nconsole.log(1);\n');
    expect(unused.md()).not.toContain("gpl-inline");
    const used = await run('import css from "inline-user/style.css?inline";\nconsole.log(css);\n');
    expect(used.md()).toContain("### inline-user 2.0.0");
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

it("wires the CSS import collector into the Console's PostCSS pipeline", async () => {
  const { default: config } = await import("../../vite.config.js");
  const postcss = config.css?.postcss;
  const plugins = typeof postcss === "object" ? postcss.plugins : undefined;
  expect(plugins).toContainEqual(
    expect.objectContaining({ postcssPlugin: "af-css-import-licenses" }),
  );
});

// The real thing: what the production build ships from pdfjs-dist and from the vendored Liberation
// Sans, through the same definition the build reads (scripts/pdfjsLicenseParts.js) and the same
// plugin code path.
describe("pdfjs-dist's copied assets", () => {
  const dir = path.resolve(__dirname, "../../node_modules/pdfjs-dist");
  const liberationDir = path.resolve(__dirname, "../../vendor/liberation-sans");
  const components = pdfjsLicenseParts(dir, liberationDir) as Array<{ packageDir: string; parts: Array<{ name: string; file: string; license: string; notice: string[] }> }>;
  const squash = (t: string) =>
    t
      .split("\n")
      .map((l) => l.replace(/^\s*(?:\/\/|%%Copyright:|\*)/, ""))
      .join(" ")
      .replace(/\s+/g, " ");

  it("is what vite.config.js passes to the plugin", () => {
    const cfg = readFileSync(path.resolve(__dirname, "../../vite.config.js"), "utf8");
    expect(cfg).toMatch(/afThirdPartyLicenses\(\{ components: pdfjsLicenseParts\(/);
  });

  it("is also what vite.config.js puts in worker.plugins, so a new ?worker import needs no other step", () => {
    const cfg = readFileSync(path.resolve(__dirname, "../../vite.config.js"), "utf8");
    expect(cfg).toMatch(/\bplugins:\s*\[[^\]]*\blicenses\s*,?\s*\]/);
    expect(cfg).toMatch(/\bworker:\s*\{\s*plugins:\s*\(\)\s*=>\s*\[\s*licenses\.workerPlugin\(\)\s*,?\s*\]/);
  });

  it("lists the parts with their own ids, notices and texts, and files nothing for review", () => {
    expect(components.flatMap((c) => c.parts.map((p) => p.name))).toEqual(["cMaps", "standard fonts, Foxit", "Liberation Sans, standard fonts"]);
    const ps = lic.readPackages([], components);
    expect(ps).toHaveLength(3);
    const byName = Object.fromEntries(ps.map((p: { name: string }) => [p.name, p]));
    expect(byName["pdfjs-dist (cMaps)"]).toMatchObject({ license: "BSD-3-Clause", class: "permitted" });
    expect(byName["pdfjs-dist (standard fonts, Foxit)"]).toMatchObject({ license: "BSD-3-Clause", class: "permitted" });
    expect(byName["liberation-fonts (Liberation Sans, standard fonts)"]).toMatchObject({ version: "2.1.5", license: "OFL-1.1", class: "permitted" });
    // No "pdfjs-dist (standard fonts, Liberation)" and no GPL entry: the build lists nothing for review (#6704).
    expect(ps.map((p: { name: string }) => p.name).filter((n: string) => /GPL|pdfjs-dist \(standard fonts, Liberation\)/.test(n))).toEqual([]);
    expect(lic.judge(ps).review).toEqual([]);
    expect(lic.judge(ps).forbidden).toEqual([]);
    const md = lic.renderMarkdown(ps);
    for (const p of ps) expect(p.noText, p.name).toBe(false);
    // Each entry carries its own holder, not "not stated" and not the GPL's.
    expect(md).toContain("Copyright 1990-2009 Adobe Systems Incorporated. All rights reserved.");
    expect(md).toContain("Copyright 2014 PDFium Authors. All rights reserved.");
    expect(md).toContain("Copyright (c) 2012 Red Hat, Inc.");
    expect(md).toContain("SIL OPEN FONT LICENSE Version 1.1");
    expect(md).not.toContain("GNU GENERAL PUBLIC LICENSE");
    expect(md).not.toContain("not stated in the package");
  });

  it("states only notices that its file still contains (a pdf.js upgrade that changes one fails here)", () => {
    for (const c of components) {
      for (const part of c.parts) {
        const text = squash(readFileSync(path.join(c.packageDir, part.file), "utf8"));
        for (const n of part.notice) expect(text, part.file).toContain(n);
      }
    }
  });

  // The build leaves out every Liberation file pdfjs-dist ships and serves the vendored ones. If a
  // pdf.js upgrade adds another Liberation face (or drops one), the vendored set has to follow:
  // a face that is filtered out and not replaced would be a 404 for pdf.js, and one that is
  // replaced and no longer asked for is a dead file.
  it("replaces exactly the Liberation files pdf.js ships, under the same names", () => {
    const shipped = readdirSync(path.join(dir, "standard_fonts")).filter(isPdfjsLiberationFile).filter((n: string) => n.endsWith(".ttf"));
    expect([...shipped].sort()).toEqual([...LIBERATION_SANS_FILES].sort());
    const vendored = readdirSync(liberationDir).filter((n: string) => n.endsWith(".ttf"));
    expect([...vendored].sort()).toEqual([...LIBERATION_SANS_FILES].sort());
  });

  it("vendors the SIL OFL build: TrueType files, with a licence that names the family and the Reserved Font Name", () => {
    for (const name of LIBERATION_SANS_FILES) {
      const head = readFileSync(path.join(liberationDir, name)).subarray(0, 4);
      // 0x00010000 is the sfnt version of a TrueType-flavoured font; "OTTO" would be CFF.
      expect([...head], name).toEqual([0, 1, 0, 0]);
    }
    // The bytes themselves, not just their shape: a GPL 1.x file committed under the same name would
    // pass every check above and the rendering check's comparison with the GPL files. The README
    // table is the record of what was taken from the upstream release; the name table of each file
    // carries the version and the licence statement.
    const readme = readFileSync(path.join(liberationDir, "README.md"), "utf8");
    const recorded = Object.fromEntries([...readme.matchAll(/\|\s*`(LiberationSans-[A-Za-z]+\.ttf)`\s*\|\s*`([0-9a-f]{64})`/g)].map((m) => [m[1], m[2]]));
    expect(Object.keys(recorded).sort()).toEqual([...LIBERATION_SANS_FILES].sort());
    for (const name of LIBERATION_SANS_FILES) {
      const bytes = readFileSync(path.join(liberationDir, name));
      expect(createHash("sha256").update(bytes).digest("hex"), name).toBe(recorded[name]);
      expect(bytes.includes("Version 2.1.5"), `${name} says Version 2.1.5`).toBe(true);
      expect(bytes.includes("SIL Open Font License"), `${name} carries the OFL statement`).toBe(true);
    }
    const text = squash(readFileSync(path.join(liberationDir, "LICENSE"), "utf8"));
    expect(text).toContain("This Font Software is licensed under the SIL Open Font License, Version 1.1.");
    expect(text).toContain("with Reserved Font Name Liberation");
    expect(text).not.toContain("GNU General Public License");
  });
});
