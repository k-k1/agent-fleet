// Settings > Assistant: when the main conversation writes by itself and what it may read (ADR 0159
// decisions 4 and 12). Kept by the Agent and not with the other settings, because it decides what
// leaves the workspace: nothing but the member's signed request changes it.
import { useEffect, useState, useSyncExternalStore } from "react";
import { OnOff, Row } from "../settings/parts/controls.tsx";
import { useToast } from "../../ui/ToastProvider.tsx";
import { useT } from "../../lib/i18n/index.ts";
import { getFoldScopeRev, subscribeFoldScope } from "../../lib/foldStore.ts";
import { useWorkspaceStore } from "../../core/store/workspace.ts";
import { assistantVoice, setAssistantVoice } from "./api.ts";
import type { Voice } from "./api.ts";
import { destinationName } from "./FirstMessage.tsx";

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
  const change = async (c: { off?: boolean; extracts?: boolean }) => {
    if (busy) return;
    setBusy(true);
    const v = await setAssistantVoice(c).catch(() => null);
    if (v && "seen" in v) setVoice(v);
    else toast(tr("asst.main.voice.failed"), { kind: "error" });
    setBusy(false);
  };
  return (
    <section className="ds-group">
      <h4 className="ds-title">{tr("asst.main.voice.title")}</h4>
      {!running || !voice ? (
        <p className="muted ds-note">{tr(!running ? "asst.main.voice.stopped" : voice === null ? "asst.main.voice.unreadable" : "common.loading")}</p>
      ) : (
        <>
          <Row label={tr("asst.main.voice.daily")}>
            <OnOff value={!voice.off} onChange={(v) => void change({ off: !v })} />
          </Row>
          <p className="muted ds-note">{tr("asst.main.voice.note_daily")}</p>
          <Row label={tr("asst.main.voice.extracts")}>
            <OnOff value={voice.extracts} onChange={(v) => void change({ extracts: v })} />
          </Row>
          <p className="muted ds-note">{tr("asst.main.voice.note_extracts")}</p>
          <p className="muted ds-note">
            {voice.to
              ? tr(voice.seen ? "asst.main.voice.to" : "asst.main.voice.to_unseen", { to: destinationName(voice.to) })
              : tr(voice.checking ? "asst.main.voice.checking" : "asst.main.voice.nowhere")}
          </p>
        </>
      )}
    </section>
  );
}
