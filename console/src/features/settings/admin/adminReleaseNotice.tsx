// The "a newer release is out" notice for deployment administrators (control-plane/version_info.go,
// internal/releasenotice) and its switch.
//
// The server's answer is the only source of what is shown: whether a newer release is known,
// which upgrade path this deployment takes, and whether the lookup is on. The Console never
// compares versions itself. On native the answer carries no target and nothing is drawn but
// the explanation — the launcher's own flow covers it.
import { useCallback, useEffect, useRef, useState } from "react";
import { errText } from "../../../core/api/client.ts";
import { isOk } from "../api.ts";
import { getReleaseNotice, putReleaseNotice } from "./adminApi.ts";
import { Icon } from "../../../ui/Icon.tsx";
import { useT } from "../../../lib/i18n/index.ts";
import { guideLinkProps } from "../../../lib/guideDocs.ts";

export interface ReleaseNoticeStatus {
  enabled: boolean;
  target: "compose" | "ecs" | "kubernetes" | "";
  current: string;
  latest: string;
  url: string;
}

// The runbook for each upgrade path. Compose lands on its own section of the shared page.
function UpgradeGuideLink({ target }: { target: ReleaseNoticeStatus["target"] }) {
  const tr = useT();
  let props;
  if (target === "compose") {
    // i18n-exempt: the Japanese heading id on the docs site, a link target and never shown
    props = guideLinkProps("operate/run/upgrade", { en: "upgrade-docker-compose", ja: "docker-compose-をアップグレードする" });
  } else if (target === "ecs") {
    props = guideLinkProps("operate/aws-ecs/upgrade");
  } else if (target === "kubernetes") {
    props = guideLinkProps("operate/kubernetes/upgrade");
  } else {
    return null;
  }
  return <a {...props}>{tr("admin.relnotice_how")}</a>;
}

// A reply is usable only when it has the whole status shape. The API client folds an empty
// 2xx body to {}, and a partial body would show a switch with no version beside it; either
// would otherwise read as a confirmed state.
export const usable = (d: ReleaseNoticeStatus): boolean =>
  typeof d.enabled === "boolean" &&
  (d.target === "" || d.target === "compose" || d.target === "ecs" || d.target === "kubernetes") &&
  typeof d.current === "string" &&
  typeof d.latest === "string" &&
  typeof d.url === "string";

// ReleaseNoticeBody is what both the toast and the Admin panel say about a newer release:
// the versions, the release notes, and how THIS deployment upgrades.
export function ReleaseNoticeBody({ s }: { s: ReleaseNoticeStatus }) {
  const tr = useT();
  return (
    <span className="release-notice">
      <span>{tr("admin.relnotice_available", { latest: s.latest, current: s.current })}</span>
      {s.target === "compose" && <span className="muted">{tr("admin.relnotice_cmd_compose")}</span>}
      <span>
        <a href={s.url} target="_blank" rel="noopener noreferrer">
          {tr("admin.relnotice_notes")}
        </a>
        {" · "}
        <UpgradeGuideLink target={s.target} />
      </span>
    </span>
  );
}

export function ReleaseNoticeAdminView() {
  const tr = useT();
  const [data, setData] = useState<ReleaseNoticeStatus | null>(null);
  const [err, setErr] = useState("");
  const [busy, setBusy] = useState(false);
  // Bumped by every read and every write. A read that began before a later one finished is
  // dropped, so a slow refresh cannot put an old switch back over a change that succeeded.
  const gen = useRef(0);

  // Resolves true only when the server's current state was read and is now on screen.
  const load = useCallback(async (): Promise<boolean> => {
    const mine = ++gen.current;
    try {
      const d = await getReleaseNotice();
      if (mine !== gen.current) return false;
      if (isOk(d) && !usable(d)) {
        setData(null);
        setErr(tr("admin.load_error"));
        return false;
      }
      if (!isOk(d)) {
        if (d) setErr(errText(d.error));
        else {
          setData(null);
          setErr(tr("admin.load_error"));
        }
        return false;
      }
      setErr("");
      setData(d);
      return true;
    } catch {
      if (mine === gen.current) setErr(tr("admin.load_error"));
      return false;
    }
  }, [tr]);
  useEffect(() => {
    load();
  }, [load]);

  const toggle = async (enabled: boolean) => {
    setBusy(true);
    const mine = ++gen.current;
    try {
      const d = await putReleaseNotice(enabled);
      if (mine !== gen.current) return;
      if (isOk(d) && !usable(d)) {
        // A body that is not the status says nothing about what applied: re-read.
        setData(null);
        // The save's answer is lost either way; what differs is whether the state can be shown.
        setErr(tr((await load()) ? "admin.relnotice_save_error" : "admin.relnotice_unknown"));
        return;
      }
      if (!isOk(d)) {
        if (d) {
          // The write may have gone through before the failure (the answer is composed after
          // it): the old switch is no longer trustworthy, so it is off the screen and not
          // operable until a read says what the server holds now.
          setData(null);
          await load();
          setErr(errText(d.error));
        } else {
          // A null body says nothing about what applied: drop the old value rather than keep it live.
          setErr("");
          setData(null);
        }
        return;
      }
      setErr("");
      setData(d);
    } catch {
      // A lost response may still have applied the change: say so, then show the real state.
      if (await load()) {
        setErr(tr("admin.relnotice_save_error"));
      } else {
        setData(null);
        setErr(tr("admin.relnotice_unknown"));
      }
    } finally {
      setBusy(false);
    }
  };

  const native = !!data && data.target === "";
  return (
    <div className="admin-stage">
      <section className="admin-panel">
        <div className="usage-toolbar">
          <span>{tr("admin.relnotice_title")}</span>
          <button type="button" className="ghost" title={tr("admin.refresh")} disabled={busy} onClick={load}>
            <Icon name="refresh" />
          </button>
        </div>
        <p className="muted">{tr("admin.relnotice_note")}</p>
        <label className="brand-field" data-settings-item="deployment.release-notice.tell">
          <input
            type="checkbox"
            id="relnotice-enabled"
            checked={!!data && data.enabled}
            disabled={busy || !data}
            onChange={(e) => toggle(e.target.checked)}
          />{" "}
          {tr("admin.relnotice_label")}
        </label>
        {native && <p className="muted">{tr("admin.relnotice_native")}</p>}
        {data && !native && !data.enabled && <p className="muted">{tr("admin.relnotice_off")}</p>}
        {data && <p className="muted">{tr("admin.relnotice_current", { version: data.current })}</p>}
        {data && data.enabled && !native && data.latest && <ReleaseNoticeBody s={data} />}
        {data && data.enabled && !native && !data.latest && <p className="muted">{tr("admin.relnotice_none")}</p>}
        {err && <p className="form-err">{err}</p>}
      </section>
    </div>
  );
}
