import { NO_AUTOFILL } from "../../../ui/noAutofill.ts";
import { useCallback, useEffect, useRef, useState } from "react";
import { useConfirm } from "../../../ui/ConfirmProvider.tsx";
import { useToast } from "../../../ui/ToastProvider.tsx";
import { assertBody, createShellSession, getDatabases, postDatabaseAction } from "./workspaceApi.ts";
import { useWorkspaceStore } from "../../../core/store/workspace.ts";
import { leaveSettingsPage, useSettingsUI } from "../store.ts";
import { openSessionTerminal } from "../../sessions/open.ts";
import { useSessionsStore } from "../../sessions/store.ts";
import { useT } from "../../../lib/i18n/index.ts";
import { useReadGuard } from "../../../lib/readGuard.ts";
import { useInterval } from "../../../lib/useInterval.ts";
import { useReportDirty } from "../parts/dirtyScope.tsx";

// The name a member may type for a new database. Same shape the Agent enforces
// (validateExplicitDB): checking it here turns a 400 into a disabled button with
// a reason under it.
const DB_NAME_RE = /^[a-z_][a-z0-9_]{0,62}$/;

// Engine state vocabulary from ADR 0086 P1 M2 Agent HTTP API.
type DBState = "absent" | "installing" | "starting" | "running" | "stopped" | "error";

// One database per working copy (decision 3'); the URLs belong to the database,
// not to the engine, because the Agent cannot know which working copy is asking.
interface DBDatabase {
  name: string;
  dir: string;
  urlSocket: string;
  urlTcp: string;
}

interface DBEngine {
  engine: string; // "postgres" | "mysql"
  major: string; // "17" | "8.4"
  installed: boolean;
  state: DBState;
  version: string;
  rssBytes: number;
  port: number;
  datadir: string;
  autostart: boolean; // start this engine when the workspace starts
  databases: DBDatabase[]; // empty unless running
  lastUsedAt: string;
  lastError: string;
}

export interface DBPayload {
  engines: DBEngine[];
}

// Mask :password@ in URLs so credentials are not shown in the clear; the raw value is
// still passed to clipboard.writeText so copy/paste works as expected.
function maskUrl(url: string): string {
  return url.replace(/:([^:@/]+)@/, ":••••@");
}

function stateLabel(tr: ReturnType<typeof useT>, state: DBState): string {
  switch (state) {
    case "absent":
      return tr("env.db_state_absent");
    case "installing":
      return tr("env.db_state_installing");
    case "starting":
      return tr("env.db_state_starting");
    case "running":
      return tr("env.db_state_running");
    case "stopped":
      return tr("env.db_state_stopped");
    case "error":
      return tr("env.db_state_error");
  }
}

interface EngineRowProps {
  eng: DBEngine;
  onRefresh: () => void;
  /** A Connect on this page is making its session. The screen closes after it without asking again,
   *  so no row takes input until then. */
  connecting: boolean;
  setConnecting: (on: boolean) => void;
}

function EngineRow({ eng, onRefresh, connecting, setConnecting }: EngineRowProps) {
  const tr = useT();
  const toast = useToast();
  const askConfirm = useConfirm();
  const [urlMode, setUrlMode] = useState<"socket" | "tcp">("socket");
  const [copied, setCopied] = useState(""); // name of the database just copied
  const [busy, setBusy] = useState(false);
  const [stopMenu, setStopMenu] = useState(false);
  const [newName, setNewName] = useState("");
  useReportDirty(eng.state === "running" && newName !== "");
  const alive = useRef(true);
  // Every action disables every other one, including the ones the Agent runs in
  // the background — a create sent while the engine is still starting has nothing
  // to create in.
  const busy2 = busy || eng.state === "installing" || eng.state === "starting";

  useEffect(() => {
    // Reset on remount so StrictMode's double-invoke does not leave alive permanently false.
    alive.current = true;
    return () => {
      alive.current = false;
    };
  }, []);

  // Poll while installing or starting. The tab's load is guarded, so a tick that overlaps the
  // refresh after an action cannot land the older answer over the newer one.
  useInterval(() => onRefresh(), eng.state === "installing" || eng.state === "starting" ? 5000 : null);

  const doAction = async (action: string, query = "") => {
    setBusy(true);
    setStopMenu(false);
    const res = await postDatabaseAction(eng.engine, action, query);
    setBusy(false);
    if (!alive.current) return false;
    if (res && res.error) {
      toast(tr("env.db_action_failed", { msg: res.error.message || "" }));
      return false;
    }
    onRefresh();
    return true;
  };

  // Creating by name is the point of this tab: a member who wants a database for
  // something that is not a working copy — a scratch schema, a second database
  // for one project — used to have no way to ask for one except `af-db url` from
  // inside a checkout, which always named the database after that checkout.
  const nameError = newName !== "" && !DB_NAME_RE.test(newName);
  const existing = (eng.databases || []).some((d) => d.name === newName);
  const canCreate = newName !== "" && !nameError && !existing && !busy2;

  const handleCreate = async () => {
    if (!canCreate) return;
    if (await doAction("create", "db=" + encodeURIComponent(newName))) {
      if (alive.current) setNewName("");
    }
  };

  // Connect opens a Shell session sitting in the home and runs `af-db connect`
  // in it. The client, not the Console, is the thing a member actually wants:
  // `af-db url` hands over a URL they then have to paste into a psql they may
  // not have, while this lands them at a prompt on the right database.
  //
  // A shell rather than the client as the session's own program, so quitting the
  // client leaves a usable shell instead of killing the session. `af-db connect`
  // resolves the socket, password and user itself, so it works even though this
  // brand-new session's environment predates nothing.
  //
  // The page is left for it, so whether it may be is asked before there is a session.
  const handleConnect = (db: DBDatabase) => leaveSettingsPage(null, () => void connect(db));
  const connect = async (db: DBDatabase) => {
    setBusy(true);
    setConnecting(true);
    // No dir: a home session. The database is not tied to the working copy the
    // member happens to have open, and the Connect button names it explicitly.
    const res = await createShellSession(
      `af-db connect ${eng.engine} --db=${db.name}`,
      `${eng.engine === "postgres" ? "psql" : "mysql"} ${db.name}`,
    ).finally(() => {
      setBusy(false);
      setConnecting(false);
    });
    if (!alive.current) return;
    if (res && res.error) {
      toast(tr("env.db_action_failed", { msg: res.error.message || "" }));
      return;
    }
    void useSessionsStore.getState().refresh();
    assertBody(res);
    // The settings screen covers the pane the session opens in.
    useSettingsUI.getState().closeSettingsThen(() => openSessionTerminal(res.name), { asked: true });
  };

  const handleDrop = async (db: DBDatabase) => {
    const ok = await askConfirm({
      title: tr("env.db_drop_confirm_title"),
      body: tr("env.db_drop_confirm_body", { db: db.name }),
      confirmLabel: tr("env.db_drop_go"),
      danger: true,
    });
    if (!ok) return;
    doAction("drop", "db=" + encodeURIComponent(db.name));
  };

  // Reset names the database it resets. The Agent cannot infer one — asked without
  // a name it would pick its own working directory's — so the button lives on the
  // database row and sends that row's name.
  const handleReset = async (db: DBDatabase) => {
    const ok = await askConfirm({
      title: tr("env.db_reset_confirm_title"),
      body: tr("env.db_reset_confirm_body", { db: db.name }),
      confirmLabel: tr("env.db_reset_go"),
      danger: true,
    });
    if (!ok) return;
    doAction("reset", "db=" + encodeURIComponent(db.name));
  };

  const handleStopPurge = async () => {
    const ok = await askConfirm({
      title: tr("env.db_purge_confirm_title"),
      body: tr("env.db_purge_confirm_body"),
      confirmLabel: tr("env.db_stop_purge"),
      danger: true,
    });
    if (!ok) return;
    doAction("stop", "purge=1");
  };

  const copyUrl = (db: DBDatabase) => {
    const raw = urlMode === "socket" ? db.urlSocket : db.urlTcp;
    if (!raw) return;
    navigator.clipboard.writeText(raw).then(() => {
      setCopied(db.name);
      setTimeout(() => {
        if (alive.current) setCopied("");
      }, 1500);
    });
  };

  const engineName = eng.engine === "postgres" ? "PostgreSQL" : "MySQL";
  const versionSuffix = eng.version && eng.version !== eng.major ? ` · ${eng.version}` : "";
  const label = `${engineName} ${eng.major}${versionSuffix}`;
  const stateText = stateLabel(tr, eng.state);
  const rssText = eng.rssBytes > 0 ? tr("env.db_rss", { n: Math.round(eng.rssBytes / 1_000_000) }) : "";
  const portText = eng.port > 0 ? tr("env.db_port", { n: eng.port }) : "";
  const dbs = eng.databases || [];

  return (
    <div className="db-engine-row" data-settings-item="database.engines">
      <div className="db-engine-meta">
        <span className="db-engine-label">{label}</span>
        <span className={"db-engine-state db-state-" + eng.state}>{stateText}</span>
        {rssText && <span className="db-engine-rss muted">{rssText}</span>}
        {portText && <span className="db-engine-port muted">{portText}</span>}
      </div>

      {eng.lastError && <p className="db-engine-error">{eng.lastError}</p>}

      {eng.state === "running" &&
        (dbs.length === 0 ? (
          <p className="muted db-engine-empty">{tr("env.db_none_yet")}</p>
        ) : (
          dbs.map((db) => (
            <div className="db-database" key={db.name}>
              <div className="db-database-meta">
                <code className="db-database-name">{db.name}</code>
                {db.dir && <span className="db-database-dir muted">{db.dir}</span>}
              </div>
              <div className="db-engine-url">
                <span className="db-url-toggle">
                  <button
                    className={"db-url-mode" + (urlMode === "socket" ? " db-url-mode-active" : "")}
                    onClick={() => setUrlMode("socket")}
                  >
                    {tr("env.db_url_socket")}
                  </button>
                  <button
                    className={"db-url-mode" + (urlMode === "tcp" ? " db-url-mode-active" : "")}
                    onClick={() => setUrlMode("tcp")}
                  >
                    {tr("env.db_url_tcp")}
                  </button>
                </span>
                <code className="db-url-text">
                  {maskUrl(urlMode === "socket" ? db.urlSocket : db.urlTcp)}
                </code>
                <button
                  className="db-url-copy"
                  onClick={() => copyUrl(db)}
                  title={tr("env.db_copy")}
                >
                  {copied === db.name ? tr("env.db_copied") : tr("env.db_copy")}
                </button>
                <button
                  className="db-btn db-btn-connect"
                  disabled={busy2 || connecting}
                  onClick={() => handleConnect(db)}
                  title={tr("env.db_connect_hint")}
                >
                  {tr("env.db_connect")}
                </button>
                <button
                  className="db-btn db-btn-drop"
                  disabled={busy2}
                  onClick={() => handleDrop(db)}
                >
                  {tr("env.db_drop")}
                </button>
                <button
                  className="db-btn db-btn-reset"
                  disabled={busy2}
                  onClick={() => handleReset(db)}
                >
                  {tr("env.db_reset")}
                </button>
              </div>
            </div>
          ))
        ))}

      {eng.state === "running" && (
        <form
          className="db-create"
          onSubmit={(e) => {
            e.preventDefault();
            handleCreate();
          }}
        >
          <input {...NO_AUTOFILL}
            className="db-create-name"
            value={newName}
            disabled={connecting}
            placeholder={tr("env.db_create_placeholder")}
            aria-label={tr("env.db_create_label")}
            onChange={(e) => setNewName(e.target.value)}
          />
          <button className="db-btn db-btn-create" type="submit" disabled={!canCreate}>
            {tr("env.db_create")}
          </button>
          {nameError && <span className="db-create-hint db-create-bad">{tr("env.db_name_rule")}</span>}
          {!nameError && existing && (
            <span className="db-create-hint db-create-bad">{tr("env.db_name_taken")}</span>
          )}
          {!nameError && !existing && <span className="db-create-hint muted">{tr("env.db_name_rule")}</span>}
        </form>
      )}

      <div className="db-engine-actions">
        {/* Autostart needs an instance to exist, which means the engine has been
            started at least once — so the workspace's boot never downloads a server.
            Hidden while it has never run, because there would be nothing to set. */}
        {eng.state !== "absent" && (
          <label className="db-autostart" data-settings-item="database.autostart">
            <input
              type="checkbox"
              checked={!!eng.autostart}
              disabled={busy2}
              onChange={(e) => doAction("autostart", "on=" + (e.target.checked ? "1" : "0"))}
            />
            {tr("env.db_autostart")}
          </label>
        )}
        {(eng.state === "absent" || eng.state === "stopped" || eng.state === "error") && (
          <button className="db-btn" disabled={busy2} onClick={() => doAction("start")}>
            {eng.state === "absent" ? tr("env.db_start_absent") : tr("env.db_start")}
          </button>
        )}

        {eng.state === "running" && (
          <div className="db-stop-wrap">
            <button className="db-btn" disabled={busy2} onClick={() => setStopMenu((v) => !v)}>
              {tr("env.db_stop")} ▾
            </button>
            {stopMenu && (
              <div className="db-stop-menu">
                <button className="db-stop-item" onClick={() => doAction("stop")}>
                  {tr("env.db_stop")}
                </button>
                <button className="db-stop-item db-stop-purge" onClick={handleStopPurge}>
                  {tr("env.db_stop_purge")}
                </button>
              </div>
            )}
          </div>
        )}

      </div>
    </div>
  );
}

// DatabaseTab is the workspace settings "Databases" tab. It shows the per-engine
// state — version, resident size, port, per-database URLs — and the actions:
// start / stop, create and drop a database by name, reset one. Everything is
// proxied through the CP to the Agent, so the workspace must be running (the
// Agent owns the database processes).
//
// It used to be a card at the bottom of the Toolchains tab. Databases are not a
// toolchain: a Java version is a setting you pick once, while these hold a
// member's data and are created, connected to and destroyed. Burying that under
// the language pickers also meant the only way to make a database was to run
// `af-db url` inside a working copy — so the tab that owns them owns creating
// them too.
//
// `running` is read here rather than taken as a prop, because the tab is now
// mounted directly by SettingsScreen.
export function DatabaseTab() {
  const [connecting, setConnecting] = useState(false);
  const tr = useT();
  const running = useWorkspaceStore((s) => s.state) === "running";
  const [data, setData] = useState<DBPayload | null>(null);
  const [err, setErr] = useState("");

  // The rows' poll and the refresh after each action overlap, and their answers can come back
  // out of order: only a read newer than the last one landed may replace the list (or the
  // error, which replaces it too).
  const guard = useReadGuard();
  const load = useCallback(() => {
    if (!running) return;
    const tk = guard.begin();
    setErr("");
    getDatabases()
      .then((res) => {
        if (res && res.error) throw new Error(res.error.message || "");
        if (!tk.land()) return;
        setErr(""); // an older read's failure may have landed first
        setData(res as DBPayload);
      })
      .catch((e: unknown) => {
        if (!tk.land()) return;
        setErr(e instanceof Error ? e.message : "");
        setData(null);
      });
  }, [guard, running]);

  useEffect(load, [load]);

  return (
    <div className="display-settings">
      <section className="ds-group">
        <h4 className="ds-title">{tr("env.db_title")}</h4>
        <p className="muted ds-note">{tr("env.db_intro")}</p>
      </section>
      <section className="ds-group">
      {!running ? (
        <p className="muted ds-note">{tr("env.db_ws_stopped")}</p>
      ) : err ? (
        <p className="muted ds-note">{err}</p>
      ) : !data ? (
        <p className="muted ds-note">{tr("common.loading")}</p>
      ) : (
        <div className="db-engine-list">
          {(data.engines || []).map((eng) => (
            <EngineRow key={eng.engine + "-" + eng.major} eng={eng} onRefresh={load} connecting={connecting} setConnecting={setConnecting} />
          ))}
        </div>
      )}
      </section>
    </div>
  );
}
