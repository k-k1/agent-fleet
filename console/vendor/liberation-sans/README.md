# Liberation Sans (bundled)

The four Liberation Sans faces that pdf.js draws Helvetica / Arial text with when a PDF does not
embed the font. They are served from `dist/assets/pdfjs/<pdf.js version>/standard_fonts/` under the
names pdf.js looks up, in place of the copies inside `pdfjs-dist` (`afPdfjsAssets` in
`vite.config.js` skips those).

| | |
|---|---|
| Files | `LiberationSans-Regular.ttf`, `-Bold.ttf`, `-Italic.ttf`, `-BoldItalic.ttf`, unmodified |
| Version | **2.1.5** (released 2021-09-30) |
| Source | `https://github.com/liberationfonts/liberation-fonts/files/7261482/liberation-fonts-ttf-2.1.5.tar.gz` (the "ttf" asset of the 2.1.5 release) |
| Archive SHA-256 | `7191c669bf38899f73a2094ed00f7b800553364f90e2637010a69c0e268f25d0` |
| Licence | SIL Open Font License 1.1 (`LICENSE`, as shipped in the archive) |

| File | SHA-256 |
|---|---|
| `LiberationSans-Regular.ttf` | `76d04c18ea243f426b7de1f3ad208e927008f961dc5945e5aad352d0dfde8ee8` |
| `LiberationSans-Bold.ttf` | `788abee4c806d660e8aee46689dd8540cd4bb98da03dcc9d171ce3efd99a9173` |
| `LiberationSans-Italic.ttf` | `e5bae5c4cde31f22142753855f4f8fb86da6ff39955ed3c0a11248b0d16948b0` |
| `LiberationSans-BoldItalic.ttf` | `698da70fc191cc5f33ad4d6d3fe830fe4624b898ea2e3169955928b7c491f1ee` |

## Why these and not the files in pdfjs-dist

`pdfjs-dist/standard_fonts/` ships Liberation Sans 1.x under the GPL v2 with a font exception, and
the Console's licence check lists that for review on every build (#6704). Liberation Sans 2.x is
the same family under the SIL OFL 1.1, with the same metrics as Arial / Helvetica. The Foxit fonts
(BSD-3-Clause) and the cMaps in `pdfjs-dist` are still copied as they are.

## Reserved Font Name

The licence reserves the name "Liberation". The files are redistributed **unmodified**, so the
name stays as it is. Do not subset, convert or edit them here: a modified version would have to
drop the name, and pdf.js looks the fonts up by file name only, not by the name inside.

`AUTHORS` is the archive's file, kept with the licence. `package.json` only gives
`scripts/afLicenses.js` a name, a version and a licence to list the fonts in
`third-party-licenses.md` with; the text listed is `LICENSE`.

## Updating

```sh
# read the new release's LICENSE before changing the tables above, then:
curl -sSL -o /tmp/lib.tar.gz "<the release's ttf asset URL>"
tar xzf /tmp/lib.tar.gz   # copy the four LiberationSans-*.ttf, LICENSE and AUTHORS here
sha256sum *.ttf           # update the tables above and the version in package.json
npm --prefix console test -- thirdPartyLicenses   # the licence parts still read LICENSE's notices
npm --prefix console run pdf:check                # text still renders without embedded fonts
```
