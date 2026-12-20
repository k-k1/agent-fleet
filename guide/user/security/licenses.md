---
audience: "members and administrators who need to find the licence notices of what Agent Fleet ships"
source_of_truth: "console/scripts/afLicenses.js for the Console; workspace/Dockerfile and NOTICE for the image"
---

# Where the licences are

English | [日本語](licenses.ja.md)

Agent Fleet includes open-source software. Most of its licences ask that the copyright notice and licence text stay with the copies you receive. This page says where to find them. It is not legal advice.

## Console

The Console is a web app, and its npm dependencies reach your browser inside the bundle. A build step collects the notice of every package that is actually in the bundle: package name, version, licence id, the copyright line and the full licence text. A text shared by many packages is stored once.

- Open **⚙ Settings** → "**About**" → "**Open the licence notices**". The notices open in a Markdown pane.
- The same file is served at `third-party-licenses.md` and, as plain text, at `third-party-licenses.txt`, both next to the Console's own address. The `.txt` is the one to use if your browser downloads the `.md`.
- The build fails if a package under GPL or AGPL would ship, unless the recipient may choose another licence (for example `MIT OR GPL-3.0`, which counts as MIT).
- These are not refused but are listed in the build log for a person to review: a GPL licence with a recognised exception, weak-copyleft licences (LGPL, MPL, EPL), unknown licences, and licence expressions the check cannot read. An expression that cannot be read but names a GPL or AGPL licence still fails the build. The Liberation Sans font that pdf.js uses for PDFs without embedded fonts is GPL-2.0 with a font exception, so it is one of the listed ones.

Components copied into the repository rather than installed from npm, such as the draw.io viewer and some icons, are named in the `NOTICE` file at the root of the source tree.

## Workspace image and native rootfs

- The tools in the image and their licences are listed in [Workspace image](../../ref/workspace-image.md).
- The `LICENSE` of the `bkt` and `tea` binaries is installed at `/usr/local/share/doc/<tool>/copyright`.
- `NOTICE` at the root of the source tree names the components Agent Fleet bundles and where their full texts are.

The licence notices of the Go modules linked into these binaries are not collected yet. This page will give their location when they are.
