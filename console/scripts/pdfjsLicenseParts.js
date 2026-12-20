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
// Liberation Sans is GPL-2.0 with a font exception, which SPDX names Liberation-exception-1.1. The
// licence check files that under "review" rather than "forbidden" or "permitted" (#6704).

/** @param {string} packageDir the pdfjs-dist package directory */
export function pdfjsLicenseParts(packageDir) {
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
        {
          name: "standard fonts, Liberation",
          file: "standard_fonts/LICENSE_LIBERATION",
          license: "GPL-2.0-only WITH Liberation-exception-1.1",
          notice: ["Copyright © 2007-2011 Red Hat, Inc. All rights reserved."],
        },
      ],
    },
  ];
}

