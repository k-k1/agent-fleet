// Settings > Assistant: when the main conversation writes by itself and what it may read (ADR 0159
// decisions 4 and 12). Kept by the Agent and not with the other settings, because it decides what
// leaves the workspace: nothing but the member's signed request changes it.
import { useEffect, useState, useSyncExternalStore } from "react";
import { OnOff, Row, Select } from "../settings/parts/controls.tsx";
import { useToast } from "../../ui/ToastProvider.tsx";
import { useT } from "../../lib/i18n/index.ts";
import { getFoldScopeRev, subscribeFoldScope } from "../../lib/foldStore.ts";
import { useWorkspaceStore } from "../../core/store/workspace.ts";
import { assistantVoice, assistantWake, setAssistantVoice, setAssistantWake } from "./api.ts";
import { wasTold } from "./api.ts";
import type { Quiet, SourceChoice, Voice, Wake } from "./api.ts";
import { errText } from "../../core/api/client.ts";
import { sourceName } from "./facts.ts";
import { useSettingsChanged } from "./open.ts";
import { clock, destinationName, summaryTime } from "./FirstMessage.tsx";

export function VoiceSettings() {
  const rev = useSyncExternalStore(subscribeFoldScope, getFoldScopeRev);
  const running = useWorkspaceStore((s) => s.state === "running");
  return <Of key={`${rev} ${running}`} running={running} />;
}

function Of({ running }: { running: boolean }) {
  const tr = useT();
  const toast = useToast();
  const [voice, setVoice] = useState<Voice | null | undefined>(undefined); // null: not readable
  const [busy, setBusy] = useState(false);
  useEffect(() => {
    let gone = false;
    if (running) {
      void assistantVoice()
        .catch(() => null)
        .then((v) => !gone && setVoice(v && "seen" in v ? v : null));
    }
    return () => {
      gone = true;
    };
  }, [running]);
  const change = async (c: { off?: boolean; extracts?: boolean; limit?: number; quiet?: Quiet; source?: SourceChoice; hour?: number }) => {
    if (busy) return;
    setBusy(true);
    const rev = getFoldScopeRev();
    const v = await setAssistantVoice(c).catch(() => null);
    if (rev !== getFoldScopeRev()) return; // of another user or tenant
    if (v && "seen" in v) setVoice(v);
    useSettingsChanged.setState((s) => ({ n: s.n + 1, may: v && "seen" in v ? { sources: v.sources, extracts: v.extracts } : undefined }));
    // An Agent that was replaced by an older one ignores what it does not know.
    const kept = v && "seen" in v && (c.limit === undefined || v.limit === c.limit) && (!c.quiet || (v.quiet?.from === c.quiet.from && v.quiet.to === c.quiet.to)) && (!c.source || !!v.sources?.some((s) => s.name === c.source!.name && s.off === c.source!.off)) && (c.hour === undefined || v.hour === c.hour);
    if (!kept) toast(tr("asst.main.voice.failed"), { kind: "error" });
    setBusy(false);
  };
  return (
    <section className="ds-group">
      <h4 className="ds-title">{tr("asst.main.voice.title")}</h4>
      {!running || !voice ? (
        <>
          <p className="muted ds-note">{tr(!running ? "asst.main.voice.stopped" : voice === null ? "asst.main.voice.unreadable" : "common.loading")}</p>
          {!running && <WakeRows />}
        </>
      ) : (
        <>
          <Row data-settings-item="assistant.writes" label={tr(voice.limit === undefined ? "asst.main.voice.daily" : "asst.main.voice.writes")}>
            <OnOff value={!voice.off} onChange={(v) => void change({ off: !v })} />
          </Row>
          <p className="muted ds-note">{tr(voice.limit === undefined ? "asst.main.voice.note_daily" : "asst.main.voice.note_writes", { time: summaryTime(voice) })}</p>
          {voice.hour !== undefined && (
            <>
              <Row data-settings-item="assistant.summary-hour" label={tr("asst.main.voice.hour")}>
                <Select value={voice.hour} options={HOURS} onChange={(hour) => void change({ hour })} />
              </Row>
              <p className="muted ds-note">{tr("asst.main.voice.note_hour")}</p>
            </>
          )}
          <WakeRows key={`${voice.off} ${voice.hour}`} canStart={!!voice.canStart} />
          {voice.limit !== undefined && voice.quiet && <Day limit={voice.limit} quiet={voice.quiet} change={change} />}
          <Row data-settings-item="assistant.extracts" label={tr("asst.main.voice.extracts")}>
            <OnOff value={voice.extracts} onChange={(v) => void change({ extracts: v })} />
          </Row>
          <p className="muted ds-note">{tr("asst.main.voice.note_extracts")}</p>
          <p className="muted ds-note">
            {voice.to
              ? tr(wasTold(voice) ? "asst.main.voice.to" : voice.seen ? "asst.main.voice.to_day_unseen" : "asst.main.voice.to_unseen", { to: destinationName(voice.to) })
              : tr(voice.checking ? "asst.main.voice.checking" : "asst.main.voice.nowhere")}
          </p>
          {voice.sources && (
            <>
              <h4 className="ds-title">{tr("asst.main.sources.title")}</h4>
              {voice.sources.map((s) => (
                <Row data-settings-item={`assistant.source.${s.name}`} key={s.name} label={sourceName(s.name).replace(/^./, (c) => c.toUpperCase())}>
                  <OnOff value={!s.off} onChange={(on) => void change({ source: { name: s.name, off: !on } })} />
                </Row>
              ))}
              <p className="muted ds-note">{tr("asst.main.sources.note")}</p>
            </>
          )}
        </>
      )}
    </section>
  );
}

// The start of a stopped workspace, which the Control Plane holds. canStart is what the running Agent
// says of itself; without it the workspace is stopped, and what is held can be changed, the pause too.
function WakeRows({ canStart }: { canStart?: boolean }) {
  const tr = useT();
  const toast = useToast();
  const stopped = canStart === undefined;
  const [wake, setWake] = useState<Wake | null>(null); // null: not readable, or a Control Plane without it
  const [busy, setBusy] = useState(false);
  useEffect(() => {
    let gone = false;
    void assistantWake()
      .catch(() => null)
      .then((w) => !gone && setWake(w && "available" in w ? w : null));
    return () => {
      gone = true;
    };
  }, []);
  const change = async (c: { wake: boolean } | { paused: boolean }) => {
    if (busy) return;
    setBusy(true);
    const rev = getFoldScopeRev();
    const w = await setAssistantWake(c).catch(() => null);
    if (rev !== getFoldScopeRev()) return; // of another user or tenant
    if (w && "available" in w) setWake(w);
    else toast((w && errText(w.error)) || tr("asst.main.voice.failed"), { kind: "error" });
    setBusy(false);
  };
  if (!wake) return null;
  // One that is on can always be turned off.
  const offered = wake.wake || (wake.available && (stopped ? wake.held : canStart));
  return (
    <>
      {stopped && wake.held && (
        <Row data-settings-item="assistant.writes" label={tr("asst.main.voice.writes")}>
          <OnOff value={!wake.paused} onChange={(v) => void change({ paused: !v })} />
        </Row>
      )}
      {offered && (
        <>
          <Row data-settings-item="assistant.wake" label={tr("asst.main.voice.wake")}>
            <OnOff value={wake.wake} onChange={(v) => void change({ wake: v })} />
          </Row>
          <p className="muted ds-note">{tr(wake.available ? "asst.main.voice.note_wake" : "asst.main.voice.note_wake_off")}</p>
        </>
      )}
    </>
  );
}

const LIMITS = [0, 1, 3, 5, 10, 20];
const HOURS = Array.from({ length: 24 }, (_, h) => [h, clock(h)] as const);

function Day({ limit, quiet, change }: { limit: number; quiet: Quiet; change(c: { limit?: number; quiet?: Quiet }): Promise<void> }) {
  const tr = useT();
  const limits = [...new Set([...LIMITS, limit])].sort((a, b) => a - b);
  return (
    <>
      <Row data-settings-item="assistant.day-limit" label={tr("asst.main.voice.limit")}>
        <Select value={limit} options={limits.map((n) => [n, n ? String(n) : tr("asst.main.voice.limit_none")] as const)} onChange={(n) => void change({ limit: n })} />
      </Row>
      <Row data-settings-item="assistant.quiet-from" label={tr("asst.main.voice.quiet_from")}>
        <Select value={quiet.from} options={HOURS} onChange={(from) => void change({ quiet: { ...quiet, from } })} />
      </Row>
      <Row data-settings-item="assistant.quiet-to" label={tr("asst.main.voice.quiet_to")}>
        <Select value={quiet.to} options={HOURS} onChange={(to) => void change({ quiet: { ...quiet, to } })} />
      </Row>
      <p className="muted ds-note">{tr("asst.main.voice.note_day")}</p>
    </>
  );
}
