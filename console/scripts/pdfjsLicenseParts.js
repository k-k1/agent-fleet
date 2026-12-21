// The parts of pdfjs-dist that afPdfjsAssets (vite.config.js) copies into dist/ outside the module
// graph, each with the licence file it ships and the licence and notice that file states. One
// definition, read by the build and by src/test/thirdPartyLicenses.test.ts, so a pdf.js upgrade that
// moves a file or changes a notice fails a test instead of dropping or misstating an attribution.
//
// Why the notices are written here: the files open with a `//` comment block, a PostScript
// `%%Copyright:` header, or a licence agreement whose own copyright line comes after eight lines of
// prose and is followed by the GPL's (the Free Software Foundation's, not the font's). No generic
// rule reads all three, and the test checks that each string below still occurs in its file.
//
// pdf.js ships Liberation Sans 1.x, which is GPL-2.0 with a font exception. The Console does not copy
// those files: it serves the unmodified SIL OFL 1.1 Liberation Sans 2.x from vendor/liberation-sans/
// under the same names (#6704), and that directory is the second component below.

/** The Liberation files in pdfjs-dist's standard_fonts/ that the build leaves out (GPL fonts and their licence). */
export const isPdfjsLiberationFile = (/** @type {string} */ name) => name.startsWith("Liberation") || name === "LICENSE_LIBERATION";

/** The four faces pdf.js resolves for Helvetica / Arial; vendor/liberation-sans/ holds a file of each name. */
export const LIBERATION_SANS_FILES = ["LiberationSans-Regular.ttf", "LiberationSans-Bold.ttf", "LiberationSans-Italic.ttf", "LiberationSans-BoldItalic.ttf"];

/**
 * @param {string} packageDir the pdfjs-dist package directory
 * @param {string} liberationDir the vendored Liberation Sans directory (console/vendor/liberation-sans)
 */
export function pdfjsLicenseParts(packageDir, liberationDir) {
  return [
    {
      packageDir,
      parts: [
        {
          name: "cMaps",
          file: "cmaps/LICENSE",
          license: "BSD-3-Clause",
          notice: ["Copyright 1990-2009 Adobe Systems Incorporated. All rights reserved."],
        },
        {
          name: "standard fonts, Foxit",
          file: "standard_fonts/LICENSE_FOXIT",
          license: "BSD-3-Clause",
          notice: ["Copyright 2014 PDFium Authors. All rights reserved."],
        },
      ],
    },
    {
      packageDir: liberationDir,
      parts: [
        {
          name: "Liberation Sans, standard fonts",
          file: "LICENSE",
          license: "OFL-1.1",
          notice: ["Digitized data copyright (c) 2010 Google Corporation", "Copyright (c) 2012 Red Hat, Inc."],
        },
      ],
    },
  ];
}
