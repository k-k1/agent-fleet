import { createRequire } from "node:module";
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { execSync } from "node:child_process";
import { defineConfig, searchForWorkspaceRoot } from "vite";
import { configDefaults } from "vitest/config";
import react from "@vitejs/plugin-react";
import { afKindTokens } from "./scripts/afKindTokens.js";
import { afDrawioFrames } from "./scripts/afDrawioFrames.js";
import { afThirdPartyLicenses } from "./scripts/afLicenses.js";
import { isPdfjsLiberationFile, LIBERATION_SANS_FILES, pdfjsLicenseParts } from "./scripts/pdfjsLicenseParts.js";

// marp-core statically requires mathjax-full (~43MB) and katex for its math
// feature. We render with { math: false } and verified those modules are never
// touched at runtime in that mode, so we alias them to a tiny stub to keep them
// out of the bundle — otherwise the production build hangs at minification.
const mathStub = fileURLToPath(new URL("./marp-math-stub.js", import.meta.url));

// Build stamp injected into the client (see src/lib/version.ts). The ISO timestamp is
// always available and is the canonical build id the running app compares against
// dist/version.json to detect a newer deploy and offer a reload; the short git SHA is
// best-effort for display (empty if the image build context has no .git — harmless).
function afBuildStamp() {
  const time = new Date().toISOString();
  let sha = process.env.AF_BUILD_SHA || "";
  if (!sha) {
    try {
      sha = execSync("git rev-parse --short HEAD", { stdio: ["ignore", "pipe", "ignore"] })
        .toString()
        .trim();
    } catch {
      /* no git in the build context — the timestamp alone identifies the build */
    }
  }
  return { time, sha };
}
const AF_BUILD = afBuildStamp();

// Emit dist/version.json (stable, unhashed path) so the running client can poll the
// server's current build id with cache:'no-store' and prompt a reload when it moves —
// the fix for a phone PWA that kept running old code after a deploy.
function afVersionManifest(build) {
  return {
    name: "af-version-manifest",
    generateBundle() {
      this.emitFile({ type: "asset", fileName: "version.json", source: JSON.stringify(build) });
    },
  };
}

// pdf.js の cMap（CID 符号化表）と標準14フォントは、パッケージの中にディレクトリごと
// 入っていてバンドラが辿れない。dist/assets/pdfjs/<version>/ へ丸ごと複製し、実行時は
// src/features/viewer/pdfjs.ts がその URL を組み立てる（docs/82 §82.4）。
//
// - **同梱しないと日本語 PDF が壊れる**: フォントを埋め込んでいない PDF（UniJIS-UCS2-H
//   などの符号化）は、cMap 無しでは文字が出ない。
// - パスに版を入れるのは、assets/ 配下が CP から immutable で配られるため。版を上げると
//   URL ごと変わるので、古い cMap が居座らない。
const pdfjsVersion = createRequire(import.meta.url)("pdfjs-dist/package.json").version;

// The four LiberationSans-*.ttf that pdf.js ships are GPL-2.0 with a font exception. The
// Console serves the SIL OFL 1.1 build of the same family from vendor/liberation-sans/ under the
// same file names, which is where pdf.js looks for them (vendor/liberation-sans/README.md, #6704).
// The copy from pdfjs-dist is skipped, together with its licence file, so no GPL text or font
// reaches dist/.
function afPdfjsAssets(version) {
  const from = fileURLToPath(new URL("./node_modules/pdfjs-dist", import.meta.url));
  const liberation = fileURLToPath(new URL("./vendor/liberation-sans", import.meta.url));
  return {
    name: "af-pdfjs-assets",
    apply: "build",
    closeBundle() {
      const to = path.join(fileURLToPath(new URL("./dist", import.meta.url)), "assets", "pdfjs", version);
      for (const dir of ["cmaps", "standard_fonts"]) {
        const src = path.join(from, dir);
        if (!fs.existsSync(src)) {
          this.warn(`pdfjs-dist/${dir} is missing — PDFs without embedded fonts will render wrong`);
          continue;
        }
        fs.cpSync(src, path.join(to, dir), {
          recursive: true,
          filter: (file) => !isPdfjsLiberationFile(path.basename(file)),
        });
      }
      // A missing font is a build error, not a warning: without it Helvetica / Arial text in a
      // PDF with no embedded face is drawn from nothing.
      fs.mkdirSync(path.join(to, "standard_fonts"), { recursive: true });
      for (const name of LIBERATION_SANS_FILES) {
        const file = path.join(liberation, name);
        if (!fs.existsSync(file)) this.error(`vendor/liberation-sans/${name} is missing — see vendor/liberation-sans/README.md`);
        fs.cpSync(file, path.join(to, "standard_fonts", name));
      }
    },
  };
}

// A worktree usually shares the parent clone's console/node_modules through a symlink
// (AGENTS.md). Vite resolves an `import … from "pkg/file?url"` to the link's *target*,
// and the default `server.fs.allow` is this project root alone — so every asset the
// viewer imports by URL came back as `Error: Denied ID …` and read as a broken viewer.
// Allowing node_modules' real path as well is a no-op for a real install (it is already
// inside the root) and makes the shared tree behave like one.
function afFsAllow() {
  const root = fileURLToPath(new URL(".", import.meta.url));
  // searchForWorkspaceRoot is what Vite itself defaults to, so a real install keeps
  // exactly the stock bounds.
  const allow = [searchForWorkspaceRoot(root)];
  try {
    allow.push(fs.realpathSync(path.join(root, "node_modules")));
  } catch {
    /* no node_modules yet — nothing to allow beyond the root */
  }
  return allow;
}

// One instance for both builds: the worker half of the plugin reports the packages a `?worker`
// entry bundles, which the main build's generateBundle cannot see.
const licenses = afThirdPartyLicenses({ components: pdfjsLicenseParts(fileURLToPath(new URL("./node_modules/pdfjs-dist", import.meta.url)), fileURLToPath(new URL("./vendor/liberation-sans", import.meta.url))) });

// The Console is served as static files by the Control Plane and may live behind
// a path-stripping proxy (Tailscale Funnel + Caddy strips /agent-fleet). All asset
// URLs must therefore be *relative*, so we set base:'./'. The app additionally
// resolves API/WS URLs via document.baseURI (see src/api.js).
//
// Output goes to dist/, which the CP serves from registerStatic: files under assets/
// as immutable, everything else (index.html, version.json, sw.js) no-store. Run
// `npm run dev` (vite build --watch) during development: edits rebuild dist/ and a
// browser reload reflects them — keeping the CP as the single origin so the
// oauth2-proxy / tenant-header chain behaves exactly as in production.
export default defineConfig({
  base: "./",
  // Build id available to the client as a compile-time constant (src/lib/version.ts).
  define: { __AF_BUILD__: JSON.stringify(AF_BUILD), __AF_PDFJS_VERSION__: JSON.stringify(pdfjsVersion) },
  plugins: [react(), afKindTokens(), afVersionManifest(AF_BUILD), afDrawioFrames(), afPdfjsAssets(pdfjsVersion), licenses],
  worker: { plugins: () => [licenses.workerPlugin()] },
  css: { postcss: { plugins: [licenses.postcssPlugin()] } },
  server: { fs: { allow: afFsAllow() } },
  resolve: {
    alias: [
      { find: /^mathjax-full(\/.*)?$/, replacement: mathStub },
      { find: /^katex$/, replacement: mathStub },
      { find: /^katex\/package\.json$/, replacement: mathStub },
    ],
  },
  build: {
    outDir: "dist",
    emptyOutDir: true,
    // No sourcemaps: mermaid is large and sourcemap generation blew the Node heap
    // on this RAM-constrained host. Re-enable locally if you need to debug.
    sourcemap: false,
    chunkSizeWarningLimit: 1500,
  },
  // vitest — two projects, because a jsdom environment costs ~1.3s to build per
  // test FILE. Running everything under jsdom measured 10.8s -> 51.3s here, and
  // the worker cap below (the shared-host memory rule, workspace notes) means
  // that cannot be parallelised away. So the default stays node, and only tests
  // that genuinely mount components opt in via the *.dom.test.tsx suffix.
  test: {
    maxWorkers: 2,
    minWorkers: 1,
    projects: [
      {
        extends: true,
        test: {
          name: "node",
          // Pure logic (layout ops, parsers, stores). .tsx is included so
          // component tests that assert on renderToStaticMarkup output run too:
          // CommitGraph.test.tsx sat here silently unexecuted under a .ts-only
          // glob while the graph it covers shipped with broken merge edges.
          environment: "node",
          include: ["src/**/*.test.{ts,tsx}"],
          exclude: [...configDefaults.exclude, "src/**/*.dom.test.tsx"],
          setupFiles: ["./src/test/prefsTimersSetup.ts"],
        },
      },
      {
        extends: true,
        test: {
          // Render tests: a real component tree over the real DOM. Vitest 4
          // dropped the per-file `@vitest-environment` docblock, so the split
          // has to be a project.
          name: "dom",
          environment: "jsdom",
          include: ["src/**/*.dom.test.tsx"],
          setupFiles: ["./src/test/domSetup.ts", "./src/test/prefsTimersSetup.ts"],
        },
      },
    ],
  },
});
