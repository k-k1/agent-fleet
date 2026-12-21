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
- Every tool that ships its own licence files has a directory `/usr/local/share/doc/<tool>/`. The layout is the same in the container image and in the native rootfs, which are built from the same Dockerfile. The rootfs is the lean variant (no optional tools, no baked agent CLIs), so of the downloaded tools below it holds only `gh` and `glab`; `rtk` is in images built with `BAKE_AGENT_CLIS=1` and `BAKE_RTK=1`, when it runs on the build host.
- For a tool downloaded as a release archive (`gh`, `glab`, `mcp-grafana`, `rtk`, the AWS CLI, the Session Manager plugin, the Go and Rust toolchains), the directory holds the `LICENSE`, `NOTICE`, `COPYING` and similar files from the top of the archive, unchanged. The notices of the modules inside such a tool stay with its upstream. The Rust installer also places the notices of its components under `/usr/local/share/doc/`.
- The AWS CLI archive carries no licence file of its own, so its directory also holds the project's `LICENSE.txt` and the Apache License 2.0 text, with a `SOURCE` file that says where they come from.
- The Go tools built from source (`bkt`, `tea`, `jira`, `gitleaks`) and `workspace-agent` have `/usr/local/share/doc/<tool>/licenses/` as well, with the licence and `NOTICE` texts of the Go modules linked into the binary and a `modules.tsv` that lists them. The `LICENSE` of `bkt` and `tea` is also installed at `/usr/local/share/doc/<tool>/copyright`.
- The agent CLIs that are only baked into an image you build yourself with `BAKE_AGENT_CLIS=1` (Antigravity, Cursor, Grok, Kiro, Muse) are vendor software under the vendor's own terms. Their archives have no licence file of the tool at the top, so none is shipped for them. Notices bundled inside an archive stay in its install directory. The Docker images that are distributed do not contain them.
- `NOTICE` at the root of the source tree names the components Agent Fleet bundles and where their full texts are.

The packages Debian installs keep their licences where Debian puts them, in `/usr/share/doc/<package>/copyright`.

Control Plane: the licence notices of the Go modules linked into `af-cp` are at `/usr/local/share/doc/af-cp/licenses/` in the Control Plane image and at `share/doc/af-cp/licenses/` in the native package.
