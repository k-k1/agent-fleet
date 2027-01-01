import { useCallback, useEffect, useState } from "react";
import { useToast } from "../../../ui/ToastProvider.tsx";
import { useConfirm } from "../../../ui/ConfirmProvider.tsx";
import { getTenant } from "../../../core/api/client.ts";
import { useWorkspaceStore } from "../../../core/store/workspace.ts";
import { useSessionsStore } from "../../sessions/store.ts";
import { OnOff, Row } from "../parts/controls.tsx";
import { useHostUpdate } from "../hostUpdate.ts";
import { usePolling } from "../parts/usePolling.ts";
import { useT } from "../../../lib/i18n/index.ts";
import { bootReasonKey } from "../../../core/store/bootInstallReason.ts";
import { pinDrift } from "./pinDrift.ts";
import { relTime } from "../../../lib/intl.ts";
import { fmtGiB } from "../../../lib/bytes.ts";
import { watcherHealth, type CLIRelease } from "../cliRelease.ts";
import { jdkLabel, jdkVendor } from "./jdkLabel.ts";
import {
  getToolchains,
  getToolVersions,
  isOk,
  putToolchains,
  type ToolBin,
  type ToolchainsPatch,
  type Toolchains as ToolchainsData,
  type ToolVersions as ToolVersionsData,
  type WsSettings,
} from "../api.ts";
import { useWsSettings } from "../useWsSettings.ts";
import {
  applyHostUpdate,
  deleteToolchain,
  getJdkInstall,
  getNodeInstall,
  getToolchainInstalls,
  getToolchainLatest,
  startJdkInstall,
  startNodeInstall,
  startLanguageInstall,
  getLanguageInstall,
  type Language,
  type LanguageInstallJob,
} from "./workspaceApi.ts";

// EnvTab (the "toolchains" tab) selects the workspace toolchains: timezone, node (via nvm),
// go, and java (a Temurin or Corretto JDK), plus the read-only bundled-tool versions and
// the agent-CLI self-update opt-in. Reads/writes via the Agent, so the workspace must
// be running. Changes apply to sessions/shells started AFTER the change (the Agent
// injects the selection at launch); already-running ones and the agent process itself
// pick it up on the next Stop → Start. The destructive lifecycle actions (recreate /
// clean home) live in their own "dangerous operations" tab (DangerTab), and the
// preview-subdomain settings are their own "preview subdomain" tab (PreviewTab) — shown
// only where they are issued.
export function EnvTab() {
  const tr = useT();
  const toast = useToast();
  const wsState = useWorkspaceStore((s) => s.state);
  const running = wsState === "running";
  const [d, setD] = useState<ToolchainsData | null>(null);
  // Bumped on every completed toolchains load. A 304 hands back the very same object, so
  // the payload alone cannot tell the Installed versions list to refetch.
  const [gen, setGen] = useState(0);
  const [err, setErr] = useState("");
  // CP-owned per-workspace settings: the agent CLI self-update opt-in + its operator
  // gate. DB-backed, so it loads/saves whether the workspace is running or stopped.
  const { ws: au, save: saveWs } = useWsSettings();

  // Cache the last good toolchains payload per tenant, so while the workspace is
  // stopped (Agent unreachable) we can still SHOW the form — disabled — from the
  // last-known values, instead of only an error. Options are static/host-baked, so
  // a cached copy stays accurate across a Stop → Start.
  const cacheKey = "af.toolchains." + getTenant();
  const load = useCallback(() => {
    setErr("");
    getToolchains()
      .then((res) => {
        if (res && !isOk(res)) throw new Error(res.error.message || "");
        setD(res as ToolchainsData);
        setGen((g) => g + 1);
        try {
          localStorage.setItem(cacheKey, JSON.stringify(res));
        } catch {
          /* storage unavailable — just don't cache */
        }
      })
      .catch(() => {
        let cached: ToolchainsData | null = null;
        try {
          cached = JSON.parse(localStorage.getItem(cacheKey) || "null");
        } catch {
          /* ignore */
        }
        setD(cached);
        if (!cached) setErr(tr("env.load_ws_stopped"));
      });
  }, [cacheKey, tr]);
  useEffect(load, [load]);

  const setAgentUpdate = (on: boolean) => saveWs({ agentUpdate: on });
  const setAutoImageRefresh = (on: boolean) => saveWs({ autoImageRefresh: on });
  const setSigninStart = (on: boolean) => saveWs({ signinStart: on });

  const update = async (patch: Partial<ToolchainsPatch>) => {
    if (!d) return;
    const next: ToolchainsPatch = {
      node: d.node || "",
      java: d.java || "",
      go: d.go || "",
      timezone: d.timezone || "",
      ...patch,
    };
    const res = await putToolchains(next);
    if (res && !isOk(res)) {
      toast(tr("env.save_failed_msg", { msg: res.error.message || "" }));
      return;
    }
    setD(res as ToolchainsData);
    setGen((g) => g + 1);
  };

  return (
    <div className="display-settings">
      <HostUpdateSection />
      {d ? (
        <>
          <Toolchains d={d} update={update} running={running} reload={load} />
          <InstalledVersions gen={gen} running={running} reload={load} />
        </>
      ) : err ? (
        <p className="muted pad">{err}</p>
      ) : (
        <p className="muted pad">{tr("common.loading")}</p>
      )}
      {au && au.allowAgentUpdate && <AgentUpdateRow au={au} onChange={setAgentUpdate} />}
      {au && au.allowSigninStart && <SigninStartRow au={au} onChange={setSigninStart} />}
      {au && <AutoImageRefreshRow au={au} onChange={setAutoImageRefresh} />}
      {/* cliRelease rides on ws-settings, which is already fetched above — so the row costs
          no extra request and is there whether the workspace runs or not. */}
      <ToolVersions running={running} cliRelease={au?.cliRelease} />
    </div>
  );
}

// HostUpdateSection surfaces the native host self-update (docs/log/42). GET
// /api/update/status is native-only; on any other deployment (Docker/ECS, dev)
// the CP does not register the route, api() returns an http_404 error, and this
// renders nothing. When a newer version has been staged on disk (by `af update`
// / the daily timer) the running control-plane still serves the OLD version
// until restarted — so we offer a "restart to apply" that warns how many live
// sessions the restart would interrupt before it fires.
function HostUpdateSection() {
  const tr = useT();
  const toast = useToast();
  const askConfirm = useConfirm();
  const st = useHostUpdate(); // native-only; null on other deployments (or while loading)
  const [busy, setBusy] = useState(false);

  if (!st) return null; // non-native deployment (or status unavailable)

  const apply = async () => {
    const running = useSessionsStore.getState().sessions.filter((s) => s.alive).length;
    const ok = await askConfirm({
      title: tr("env.update_apply_title", { v: st.installed }),
      body: running > 0 ? tr("env.update_apply_warn", { n: running }) : tr("env.update_apply_confirm"),
      confirmLabel: tr("env.update_apply_cta"),
      danger: true,
    });
    if (!ok) return;
    setBusy(true);
    const res = await applyHostUpdate();
    if (res && res.error) {
      toast(tr("env.update_apply_failed"));
      setBusy(false);
      return;
    }
    // The service is restarting; the CP connection will drop and reconnect on the
    // new version. Leave the button disabled and let the reconnect refresh state.
    toast(tr("env.update_applying"), { kind: "info" });
  };

  return (
    <section className="ds-group" data-settings-item="env.update">
      <h4 className="ds-title">{tr("env.update_title")}</h4>
      <Row label={tr("env.update_current")}>
        <span className="muted">v{st.current}</span>
      </Row>
      {st.restartRequired ? (
        <>
          <Row label={tr("env.update_staged")}>
            <span>
              v{st.installed} <span className="tool-ver-badge">{tr("env.update_ready")}</span>
            </span>
          </Row>
          <Row label={tr("env.update_apply_row")}>
            <button className="danger-btn" disabled={busy} onClick={apply}>
              {busy ? tr("env.update_applying") : tr("env.update_apply_cta")}
            </button>
          </Row>
          <p className="muted ds-note">{tr("env.update_apply_note")}</p>
        </>
      ) : (
        <p className="muted ds-note">{tr("env.update_uptodate")}</p>
      )}
    </section>
  );
}

// ToolVersions is a read-only section showing the bundled tools (claude / opencode /
// codex / rtk / gh / go / node / python) from three angles: effective (what PATH
// resolves), baked into the image, and a ~/.local override. ~/.local/bin comes first on
// PATH, so effective ≠ image is possible (the override badge). Drift from the build-time
// pin is coloured by direction (older than the pin = warn, newer = accent; pinDrift).
// Served through the Agent, so it is only available while the workspace is running.
function ToolVersions({ running, cliRelease }: { running: boolean; cliRelease?: CLIRelease | null }) {
  const tr = useT();
  const [tv, setTv] = useState<ToolVersionsData | null>(null);
  const [busy, setBusy] = useState(false);
  const load = useCallback(
    (refresh = false) => {
      if (!running) return;
      setBusy(true);
      getToolVersions(refresh)
        .then((res) => setTv(isOk(res) ? res : null))
        .catch(() => setTv(null))
        .finally(() => setBusy(false));
    },
    [running],
  );
  useEffect(() => load(), [load]);

  const cell = (bin: ToolBin | null | undefined) => {
    if (!bin) return <span className="muted">—</span>;
    return <span title={bin.path + (bin.raw ? "\n" + bin.raw : "")}>{bin.version || bin.raw || "?"}</span>;
  };

  // Pin-drift badge, coloured by direction: older than the pin = warn (an update never
  // arrived — the kiro "stuck" shape), newer = accent (self-update and other expected
  // moves forward). Nothing is shown when the versions match or cannot be compared.
  const pinBadge = (bin: ToolBin | null | undefined, pin: string | undefined) => {
    const d = pinDrift(bin?.version, pin);
    if (d !== "behind" && d !== "ahead") return null;
    return (
      <span
        className={"tool-ver-pin is-" + d}
        title={tr(d === "behind" ? "env.pin_behind_title" : "env.pin_ahead_title")}
      >
        {tr("env.pin_label", { pin: pin ?? "" })}
      </span>
    );
  };

  return (
    <section className="ds-group" data-settings-item="env.tool-versions">
      <h4 className="ds-title">
        {tr("env.tool_versions")}
        {running && (
          <button className="tool-ver-reload" disabled={busy} onClick={() => load(true)}>
            {busy ? tr("env.fetching") : tr("env.refetch")}
          </button>
        )}
      </h4>
      {!running ? (
        <p className="muted ds-note">{tr("env.tv_ws_stopped")}</p>
      ) : !tv ? (
        <p className="muted ds-note">{busy ? tr("common.loading") : tr("env.fetch_failed")}</p>
      ) : (
        <div className="tool-ver-box">
          <table className="tool-ver">
            <thead>
              <tr>
                <th>{tr("env.th_tool")}</th>
                <th>{tr("env.th_effective")}</th>
                <th>{tr("env.th_image")}</th>
                <th>~/.local</th>
              </tr>
            </thead>
            <tbody>
              {(tv.tools || []).map((t) => (
                <tr key={t.name}>
                  <td className="tool-ver-name">
                    {t.title && t.url ? (
                      <a className="tool-ver-title" href={t.url} target="_blank" rel="noopener noreferrer">
                        {t.title}
                      </a>
                    ) : (
                      t.title && <span className="tool-ver-title">{t.title}</span>
                    )}
                    {/* The key stays visible beside the product name so a member can match the row to a shell. */}
                    {t.title && " "}
                    <code className="tool-ver-cmd">{t.name}</code>
                  </td>
                  <td>
                    {cell(t.effective)}
                    {/* What the start-time install said, so a bare "—" is not read as "this kind is
                        not offered" when the install failed (typically a full home). */}
                    {t.bootInstall?.status === "failed" && (
                      <span className="tool-ver-pin is-behind" title={tr("env.boot_failed_title")}>
                        {tr("env.boot_failed", { reason: tr(bootReasonKey(t.bootInstall.reason)) })}
                      </span>
                    )}
                    {t.bootInstall?.status === "skipped" && t.bootInstall.reason === "no_space" && (
                      <span className="tool-ver-pin" title={tr("env.boot_skipped_title")}>
                        {tr("env.boot_skipped")}
                      </span>
                    )}
                    {t.overridden && (
                      <span className="tool-ver-badge" title={tr("env.override_title")}>
                        override
                      </span>
                    )}
                    {/* Drift between effective and the pin, shown for both the lean and the
                        baked variant; pinDrift absorbs version-shape differences such as
                        cursor's sha-suffixed pin. */}
                    {pinBadge(t.effective, t.pin)}
                  </td>
                  {/* The pin comes from versions.json, so it can be shown even with nothing
                      baked: the lean variant (BAKE_AGENT_CLIS=0) bakes no CLI into
                      /usr/local, leaving baked=null, and this column would otherwise be a
                      bare "—" with the pin invisible. Baked: the real version (with a badge
                      when it drifts from the pin). Not baked but pinned: the pin in
                      parentheses, marking that nothing is on disk. */}
                  <td>
                    {!t.baked && t.pin ? (
                      <span className="tool-ver-pin-only" title={tr("env.pin_only_title")}>
                        {tr("env.pin_paren", { pin: t.pin })}
                      </span>
                    ) : (
                      <>
                        {cell(t.baked)}
                        {pinBadge(t.baked, t.pin)}
                      </>
                    )}
                  </td>
                  <td>{cell(t.userLocal)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      <p className="muted ds-note">{tr("env.tv_note")}</p>
      <WatcherRow cr={cliRelease} />
    </section>
  );
}

// WatcherRow says whether the thing that keeps the pins moving is still running. The
// versions above are what this workspace HAS; the upstream watcher is what decides whether
// anyone is still being told that a newer one exists — and a `tested` version that stopped
// moving reads identically whether upstream went quiet or the job fell over (2026-09-09,
// cli-release-watch.yml's header).
//
// Nothing is drawn when the answer is unknown: a deployment whose CP cannot reach GitHub
// must not be told "fine", and must not be nagged either.
function WatcherRow({ cr }: { cr?: CLIRelease | null }) {
  const tr = useT();
  const h = watcherHealth(cr);
  if (h.kind === "unknown") return null;
  const last = isNaN(h.okAt) ? tr("env.watch_never") : relTime(h.okAt);
  return (
    <p className="muted ds-note cli-watch-row">
      {tr("env.watch_line", { when: last })}
      {h.kind !== "ok" && (
        <span className="cli-watch-warn">
          {h.kind === "failed" ? tr("env.watch_failed", { rows: h.rows.join(", ") }) : tr("env.watch_stale")}
        </span>
      )}
    </p>
  );
}

function Toolchains({
  d,
  update,
  running,
  reload,
}: {
  d: ToolchainsData;
  update: (patch: Partial<ToolchainsPatch>) => void;
  running: boolean;
  reload: () => void;
}) {
  const tr = useT();
  const nodeOpts: string[] = d.node_options || ["system"];
  const goOpts: string[] = d.go_options || ["system"];
  const goSelection = d.go || "system";
  const goInstall = goSelection === "system"
    ? (d.go_baked === false ? d.go_version : undefined)
    : (d.go_ready === false ? goSelection : undefined);
  const tz = d.timezone || "Asia/Tokyo";
  const tzOpts: string[] = d.tz_options && d.tz_options.length ? d.tz_options : [tz];
  const tzList = tzOpts.includes(tz) ? tzOpts : [tz, ...tzOpts];

  return (
    <section className="ds-group">
      <h4 className="ds-title">{tr("env.toolchains_title")}</h4>
      <p className="muted ds-note">
        {tr("env.tc_note_1")}
        <strong>{tr("env.tc_note_strong")}</strong>
        {tr("env.tc_note_2")}
      </p>
      {!running && <p className="muted ds-note">{tr("env.tc_ws_stopped")}</p>}
      <Row data-settings-item="env.time-zone" label={tr("env.timezone")}>
        <select value={tz} disabled={!running} onChange={(e) => update({ timezone: e.target.value })}>
          {tzList.map((v) => (
            <option key={v} value={v}>
              {v}
            </option>
          ))}
        </select>
      </Row>
      <NodeRow d={d} update={update} running={running} reload={reload} nodeOpts={nodeOpts} />
      <Row data-settings-item="env.go" label="Go (GOROOT)">
        <span className="env-tool-pick">
          <select value={goSelection} disabled={!running} onChange={(e) => update({ go: e.target.value })}>
            {goOpts.map((v) => (
              <option key={v} value={v}>
                {v === "system"
                  ? tr(d.go_baked === false ? "env.language_uninstalled" : "env.go_default")
                  : "go " + v}
              </option>
            ))}
          </select>
          {goInstall && (
            <LanguageInstallButton key={goInstall} language="go" version={goInstall} running={running} reload={reload} />
          )}
        </span>
      </Row>
      {d.rust_version && (
        <Row data-settings-item="env.rust" label="Rust">
          <span className="env-tool-pick">
            {d.rust_baked || d.rust_ready ? (
              <span>{d.rust_version}</span>
            ) : (
              <>
                <span className="muted">{tr("env.language_uninstalled")}</span>
                <LanguageInstallButton language="rust" version={d.rust_version} running={running} reload={reload} />
              </>
            )}
          </span>
        </Row>
      )}
      <JavaRow d={d} update={update} running={running} reload={reload} />
    </section>
  );
}

function LanguageInstallButton({
  language,
  version,
  running,
  reload,
}: {
  language: Language;
  version: string;
  running: boolean;
  reload: () => void;
}) {
  const tr = useT();
  const poll = usePolling();
  const [installing, setInstalling] = useState(false);
  const [error, setError] = useState("");
  const install = async () => {
    setInstalling(true);
    setError("");
    const finish = (message = "") => {
      setInstalling(false);
      setError(message);
      reload();
    };
    const handle = (reply: LanguageInstallJob | null) => {
      if (reply?.version && reply.version !== version) {
        finish(tr("env.language_install_busy"));
        return true;
      }
      if (reply?.error) {
        finish(typeof reply.error === "string" ? reply.error : reply.error.message);
        return true;
      }
      if (reply?.state === "done") {
        finish();
        return true;
      }
      return false;
    };
    try {
      const reply = await startLanguageInstall(language, version);
      if (!reply) {
        finish(tr("env.language_install_failed"));
        return;
      }
      if (handle(reply)) return;
      poll({
        deadlineMs: 20 * 60 * 1000,
        firstDelayMs: 2000,
        onExpire: () => finish(tr("env.language_install_failed")),
        step: async () => {
          const status = await getLanguageInstall(language).catch(() => null);
          return handle(status) ? { stop: true } : { stop: false, nextMs: 2000 };
        },
      });
    } catch {
      finish(tr("env.language_install_failed"));
    }
  };
  return (
    <>
      <button disabled={!running || installing} onClick={install}>
        {installing ? tr("env.node_installing") : tr("env.java_install_version", { v: version })}
      </button>
      {error && <span role="alert">{error}</span>}
    </>
  );
}

// useToolchainLatest asks the agent (jdk-latest / node-latest) which patch Install would
// fetch for the selected major, and whether that is newer than `current`, the version in
// use ("" = not installed). The agent compares; nothing here parses a version.
//
// Keyed on `current` too, so a finished install or update re-asks. Every lookup starts
// from nothing, and a failed one leaves nothing: an earlier "newer patch" must not come
// back after a restart that already brought the toolchain up to date, and offline the
// buttons simply read as before.
function useToolchainLatest(
  endpoint: "jdk-latest" | "node-latest",
  enabled: boolean,
  selected: string,
  current: string,
): { installVersion: string; newerPatch: string } {
  const [ans, setAns] = useState<{ major: string; current: string; latest: string; update: boolean } | null>(
    null,
  );
  useEffect(() => {
    setAns(null);
    if (!enabled) return;
    let live = true;
    getToolchainLatest(endpoint, selected)
      .then((r) => {
        if (!live) return;
        setAns(
          r?.latest
            ? { major: selected, current: r.current || "", latest: r.latest, update: !!r.update_available }
            : null,
        );
      })
      .catch(() => {
        if (live) setAns(null);
      });
    return () => {
      live = false;
    };
  }, [endpoint, enabled, selected, current]);
  const fresh = ans && ans.major === selected && ans.current === current ? ans : null;
  return {
    installVersion: fresh && !current ? fresh.latest : "",
    newerPatch: fresh && current && fresh.update ? fresh.latest : "",
  };
}

// Java is the one toolchain whose picker offers versions that are not on disk yet:
// java_available is "installed ∪ installable" (agent jdk.go), because on ECS
// /usr/lib/jvm is empty and EVERY JDK has to be downloaded into the home volume. Until
// now, selecting an absent major only wrote the choice — the download happened at the
// next container start, so nothing changed in the running workspace and the member had
// to Stop → Start (or run `workspace-agent install-jdk` in a terminal) to get a JDK.
// This row makes that one button: it downloads into the home volume now, and since the
// agent resolves JAVA_HOME by globbing the JDK dirs at each launch, the next session
// picks it up with no restart.
//
// An installed major shows the exact version JAVA_HOME resolves to (java_versions) and,
// when the agent reports a newer GA patch (GET /env/jdk-latest), offers the same install
// job as an update: the agent puts the new patch in the home volume and prefers the newer
// copy over /usr/lib/jvm. The agent does the version comparison; a failed lookup (no
// egress) just shows no update.
function JavaRow({
  d,
  update,
  running,
  reload,
}: {
  d: ToolchainsData;
  update: (patch: Partial<ToolchainsPatch>) => void;
  running: boolean;
  reload: () => void;
}) {
  const tr = useT();
  const toast = useToast();
  const poll = usePolling();
  const [installing, setInstalling] = useState("");
  const javaOpts: string[] = d.java_available || [];
  const installed: string[] = d.java_installed || [];
  const selected: string = d.java || "";
  const needsInstall = !!selected && !installed.includes(selected);
  const current: string = (selected && d.java_versions?.[selected]) || "";
  const { installVersion, newerPatch } = useToolchainLatest("jdk-latest", running && !!selected, selected, current);

  const install = async () => {
    if (!selected) return;
    setInstalling(selected);
    const finish = (msg?: string) => {
      setInstalling("");
      if (msg) toast(tr("env.java_install_failed", { msg }));
      reload(); // refresh java_installed either way
    };
    const res = await startJdkInstall(selected);
    if (!res) {
      finish("");
      return;
    }
    // The agent runs one download at a time and answers a POST made during another
    // major's download (another tab) with THAT job — installing, done or failed, since
    // it can end between the agent's check and its reply. Either way ours never started,
    // so this comes before any state handling: following it would report our request as
    // done or failed.
    if (res.major && res.major !== selected) {
      setInstalling("");
      toast(tr("env.java_install_busy", { v: jdkLabel(res.major) }), { kind: "error" });
      return;
    }
    // An API failure carries {error: {code, message}}; the installer's own failure is
    // state "error" with error as a plain string.
    if (res.error && typeof res.error === "object") {
      finish(res.error.message || "");
      return;
    }
    if (res.state === "done" || res.state === "error") {
      finish(res.state === "error" ? res.error || "" : undefined);
      return;
    }
    // A JDK is ~200MB, so the install runs in the background and we poll it.
    poll({
      deadlineMs: 20 * 60 * 1000,
      firstDelayMs: 4000,
      onExpire: () => finish(tr("env.java_install_timeout")),
      step: async () => {
        let p;
        try {
          p = await getJdkInstall();
        } catch {
          p = null;
        }
        // Another major in the status means our job ended and a newer one (another tab)
        // replaced it; the refetch in finish shows what is on disk now.
        if (p && (p.state === "done" || (p.major && p.major !== selected))) {
          finish();
          return { stop: true };
        }
        if (p && p.state === "error") {
          finish(typeof p.error === "string" ? p.error : "");
          return { stop: true };
        }
        return { stop: false, nextMs: 4000 };
      },
    });
  };

  return (
    <>
      <Row data-settings-item="env.java" label="Java (JAVA_HOME)">
        {javaOpts.length === 0 ? (
          <span className="muted">{tr("env.no_jdk")}</span>
        ) : (
          <span className="env-tool-pick env-java-pick">
            <select
              value={selected}
              disabled={!running || !!installing}
              onChange={(e) => update({ java: e.target.value })}
            >
              <option value="">{tr("env.unselected")}</option>
              {javaOpts.map((v) => (
                <option key={v} value={v}>
                  {installed.includes(v) ? jdkLabel(v) : tr("env.java_opt_absent", { v: jdkLabel(v) })}
                </option>
              ))}
            </select>
            {needsInstall && (
              <button disabled={!running || !!installing} onClick={install}>
                {installing
                  ? tr("env.java_installing")
                  : installVersion
                    ? tr("env.java_install_version", { v: installVersion })
                    : tr("env.java_install")}
              </button>
            )}
            {current && <span className="muted env-java-version">{current}</span>}
            {!needsInstall && newerPatch && (
              <button disabled={!running || !!installing} onClick={install}>
                {installing ? tr("env.java_installing") : tr("env.java_update", { v: newerPatch })}
              </button>
            )}
          </span>
        )}
      </Row>
      {needsInstall && <p className="muted ds-note">{tr("env.java_install_note", { v: jdkLabel(selected) })}</p>}
      {!needsInstall && newerPatch && (
        <p className="muted ds-note">
          {tr("env.java_update_note", { name: jdkVendor(selected), cur: current, v: newerPatch })}
        </p>
      )}
    </>
  );
}

// NodeRow is JavaRow's twin, and exists because node had exactly the same hole.
// nodeOptions is a FIXED list of majors, so the picker always offers versions that
// may not be on disk — and until now selecting an absent one only wrote the choice.
// resolvedToolchains() then globbed ~/.nvm/versions/node/v<major>.* , found nothing and
// injected nothing, so every session kept the old node with no error anywhere; the only
// thing that ever installed node was the entrypoint's nvm run at container start, so the
// selection appeared to do nothing until someone happened to Stop → Start
// (docs/decisions/0068). The button installs it now, and since resolvedToolchains() is
// re-read at each session/shell launch, the next launch already has the new node.
function NodeRow({
  d,
  update,
  running,
  reload,
  nodeOpts,
}: {
  d: ToolchainsData;
  update: (patch: Partial<ToolchainsPatch>) => void;
  running: boolean;
  reload: () => void;
  nodeOpts: string[];
}) {
  const tr = useT();
  const toast = useToast();
  const poll = usePolling();
  const [installing, setInstalling] = useState("");
  const installed: string[] = d.node_installed || [];
  const selected: string = d.node || "system";
  // "system" is the image's own node — never an install target.
  const needsInstall = selected !== "system" && !!selected && !installed.includes(selected);
  const current: string = (selected !== "system" && d.node_versions?.[selected]) || "";
  const { installVersion, newerPatch } = useToolchainLatest(
    "node-latest",
    running && selected !== "system" && !!selected,
    selected,
    current,
  );

  const install = async () => {
    if (selected === "system" || !selected) return;
    setInstalling(selected);
    const finish = (msg?: string) => {
      setInstalling("");
      if (msg) toast(tr("env.node_install_failed", { msg }));
      reload(); // refresh node_installed either way
    };
    const res = await startNodeInstall(selected);
    if (!res) {
      finish("");
      return;
    }
    // Same as Java: a reply about another major (another tab's download, in any state)
    // means ours never started; and only an object error is an API failure, the
    // installer's own failure is state "error" with a string.
    if (res.major && res.major !== selected) {
      setInstalling("");
      toast(tr("env.node_install_busy", { v: res.major }), { kind: "error" });
      return;
    }
    if (res.error && typeof res.error === "object") {
      finish(res.error.message || "");
      return;
    }
    if (res.state === "done" || res.state === "error") {
      finish(res.state === "error" ? res.error || "" : undefined);
      return;
    }
    // ~50MB compressed, so it runs in the background and we poll — same shape as Java.
    poll({
      deadlineMs: 10 * 60 * 1000,
      firstDelayMs: 2000,
      onExpire: () => finish(tr("env.node_install_timeout")),
      step: async () => {
        let p;
        try {
          p = await getNodeInstall();
        } catch {
          p = null;
        }
        // Another major in the status means our job ended and a newer one replaced it.
        if (p && (p.state === "done" || (p.major && p.major !== selected))) {
          finish();
          return { stop: true };
        }
        if (p && p.state === "error") {
          finish(typeof p.error === "string" ? p.error : "");
          return { stop: true };
        }
        return { stop: false, nextMs: 2000 };
      },
    });
  };

  return (
    <>
      <Row data-settings-item="env.node" label="Node.js">
        <span className="env-tool-pick env-node-pick">
          <select
            value={selected}
            disabled={!running || !!installing}
            onChange={(e) => update({ node: e.target.value })}
          >
            {nodeOpts.map((v) => (
              <option key={v} value={v}>
                {v === "system"
                  ? tr("env.node_default")
                  : installed.includes(v)
                    ? "v" + v
                    : tr("env.node_opt_absent", { v })}
              </option>
            ))}
          </select>
          {needsInstall && (
            <button disabled={!running || !!installing} onClick={install}>
              {installing
                ? tr("env.node_installing")
                : installVersion
                  ? tr("env.node_install_version", { v: installVersion })
                  : tr("env.node_install")}
            </button>
          )}
          {current && <span className="muted env-node-version">{current}</span>}
          {!needsInstall && newerPatch && (
            <button disabled={!running || !!installing} onClick={install}>
              {installing ? tr("env.node_installing") : tr("env.node_update", { v: newerPatch })}
            </button>
          )}
        </span>
      </Row>
      {needsInstall && <p className="muted ds-note">{tr("env.node_install_note", { v: selected })}</p>}
      {!needsInstall && newerPatch && (
        <p className="muted ds-note">{tr("env.node_update_note", { cur: current, v: newerPatch })}</p>
      )}
    </>
  );
}

export type ToolchainInstall = {
  major: string;
  version: string;
  source: "home" | "system";
  bytes: number;
  in_use: boolean;
  removable: boolean;
  reason?: "selected" | "installing";
};

// InstalledVersions lists the JDK / Node.js trees on disk (GET /env/toolchain-installs)
// and removes home-volume ones, so a member gets back the space of versions they no
// longer use. The agent decides what may go (never /usr/lib/jvm, never the selected
// major without a fallback, never one being installed); this only shows its answer and
// asks before deleting. It refetches on every completed toolchains load (gen), even one
// that returns the same values, so a finished or failed install, an update or a new
// selection shows here at once.
function InstalledVersions({ gen, running, reload }: { gen: number; running: boolean; reload: () => void }) {
  const tr = useT();
  const toast = useToast();
  const askConfirm = useConfirm();
  const [list, setList] = useState<{ java: ToolchainInstall[]; node: ToolchainInstall[] } | null>(null);
  const [busy, setBusy] = useState("");
  const [nonce, setNonce] = useState(0);
  useEffect(() => {
    if (!running) return;
    let live = true;
    getToolchainInstalls()
      .then((r) => {
        if (live) setList(r && !r.error && r.java && r.node ? r : null);
      })
      .catch(() => {
        if (live) setList(null);
      });
    return () => {
      live = false;
    };
  }, [running, gen, nonce]);
  if (!running || !list || list.java.length + list.node.length === 0) return null;

  const remove = async (kind: "jdk" | "node", e: ToolchainInstall) => {
    const name = kind === "jdk" ? jdkLabel(e.major) : `Node.js v${e.major}`;
    const ok = await askConfirm({
      title: tr("env.uninstall_title", { name }),
      body: tr(kind === "jdk" ? "env.uninstall_body_jdk" : "env.uninstall_body_node", {
        name,
        size: fmtGiB(e.bytes),
      }),
      confirmLabel: tr("env.uninstall"),
      danger: true,
    });
    if (!ok) return;
    setBusy(kind + e.major);
    try {
      const res = await deleteToolchain(kind, e.major);
      if (!res || res.error) {
        toast(tr("env.uninstall_failed", { msg: res?.error?.message || "" }));
        // A refusal changes nothing, but a failure part-way (some Node trees gone) does:
        // show what is on disk now.
        setNonce((n) => n + 1);
        return;
      }
      setList(res);
      reload();
    } catch (err) {
      toast(tr("env.uninstall_failed", { msg: err instanceof Error ? err.message : "" }));
      setNonce((n) => n + 1);
    } finally {
      setBusy("");
    }
  };

  const row = (kind: "jdk" | "node", e: ToolchainInstall) => (
    <tr key={kind + e.major + e.source}>
      <td>{kind === "jdk" ? jdkLabel(e.major) : `Node.js v${e.major}`}</td>
      <td>
        {e.version}
        {e.in_use && <span className="muted"> {tr("env.installed_in_use")}</span>}
      </td>
      <td>{e.source === "home" ? tr("env.installed_src_home") : tr("env.installed_src_system")}</td>
      <td>{e.source === "home" ? `${fmtGiB(e.bytes)} GiB` : ""}</td>
      <td>
        {e.source === "home" &&
          (e.removable ? (
            <button disabled={!!busy} onClick={() => remove(kind, e)}>
              {busy === kind + e.major ? tr("env.uninstalling") : tr("env.uninstall")}
            </button>
          ) : (
            <span className="muted">
              {e.reason === "installing" ? tr("env.uninstall_no_installing") : tr("env.uninstall_no_selected")}
            </span>
          ))}
      </td>
    </tr>
  );

  return (
    <section className="ds-group env-installed" data-settings-item="env.installed">
      <h4 className="ds-title">{tr("env.installed_title")}</h4>
      <p className="muted ds-note">{tr("env.installed_note")}</p>
      <div className="tool-ver-box">
        <table className="tool-ver">
          <thead>
            <tr>
              <th>{tr("env.th_tool")}</th>
              <th>{tr("env.installed_th_version")}</th>
              <th>{tr("env.installed_th_where")}</th>
              <th>{tr("env.installed_th_size")}</th>
              <th />
            </tr>
          </thead>
          <tbody>
            {list.java.map((e) => row("jdk", e))}
            {list.node.map((e) => row("node", e))}
          </tbody>
        </table>
      </div>
    </section>
  );
}

// SigninStartRow is the member's opt-out of the tenant's start-at-sign-in (#2031). Shown only
// where the tenant has switched the feature on; on by default there. CP-owned, so it can be
// changed while the workspace is stopped.
function SigninStartRow({ au, onChange }: { au: WsSettings; onChange: (on: boolean) => void }) {
  const tr = useT();
  return (
    <section className="ds-group">
      <h4 className="ds-title">{tr("env.signin_start_title")}</h4>
      <Row data-settings-item="env.start-at-sign-in" label={tr("env.signin_start_label")}>
        <OnOff value={au.signinStart !== false} onChange={onChange} />
      </Row>
      <p className="muted ds-note">{tr("env.signin_start_note")}</p>
    </section>
  );
}

// AutoImageRefreshRow is the opt-in for the Control Plane to restart this workspace onto a
// new image by itself once it has been quiet (control-plane/image_refresh.go). Off by default.
// CP-owned like the row below, so it can be changed while the workspace is stopped.
function AutoImageRefreshRow({ au, onChange }: { au: WsSettings; onChange: (on: boolean) => void }) {
  const tr = useT();
  return (
    <section className="ds-group">
      <h4 className="ds-title">{tr("env.auto_refresh_title")}</h4>
      <Row data-settings-item="env.image-refresh" label={tr("env.auto_refresh_label")}>
        <OnOff value={!!au.autoImageRefresh} onChange={onChange} />
      </Row>
      <p className="muted ds-note">{tr("env.auto_refresh_note")}</p>
    </section>
  );
}

// AgentUpdateRow is the CLI self-update opt-in. It's CP-owned (per-workspace, stored
// in the CP DB), so — unlike the toolchains above — it can be toggled even while the
// workspace is STOPPED; the value is applied at the next container start. Shown only
// when the operator allows it (tenant policy).
function AgentUpdateRow({ au, onChange }: { au: WsSettings; onChange: (on: boolean) => void }) {
  const tr = useT();
  return (
    <section className="ds-group">
      <h4 className="ds-title">{tr("env.agent_update_title")}</h4>
      {/* segmented OnOff, like every other toggle in the modal (was a bare checkbox). */}
      <Row data-settings-item="env.agent-update" label={tr("env.agent_update_label")}>
        <OnOff value={!!au.agentUpdate} onChange={onChange} />
      </Row>
      <p className="muted ds-note">{tr("env.agent_update_note")}</p>
    </section>
  );
}
