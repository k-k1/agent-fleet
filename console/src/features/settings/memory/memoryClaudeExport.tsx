// ClaudeExportPanel — the one-shot write-back of AF memory into claude's own auto-memory (ADR 0108
// decision 6, #1914). Picking a project previews what would be written without touching
// anything; the confirm button then sends the preview's token, so an apply is refused when AF
// memory or claude's files moved since. A conflict (a file AF did not write, or one that changed
// since) is skipped unless its checkbox is ticked; secrets have no checkbox at all.
//
// It does not need the Agent Fleet memory switch: it writes claude's store, and its main use is
// after the member turned the switch off.

import { useCallback, useRef, useState } from "react";
import { errDetail, errText } from "../../../core/api/client.ts";
import { isOk } from "../api.ts";
import { useApiLoad } from "../parts/useApiLoad.ts";
import { applyClaudeExport, getClaudeExportPreview, getClaudeExportSources } from "./memoryApi.ts";
import { useToast, type ToastOptions } from "../../../ui/ToastProvider.tsx";
import { Button } from "../../../ui/Button.tsx";
import { useT, tMaybe } from "../../../lib/i18n/index.ts";
import { WizardFrame, GroupedPreview, Findings, runToast, type WizardStep } from "./memoryWizard.tsx";
import type {
  ClaudeExportPreview,
  ClaudeExportSource,
  ClaudeExportStatus,
} from "./memoryTypes.ts";

const STATUSES: ClaudeExportStatus[] = ["new", "update", "remove", "conflict", "secret", "unchanged", "native_only"];
// A leaf the Agent will not replace even when named.
const LOCKED = new Set(["symlink", "too_large", "unreadable"]);
const INDEX_KEY = {
  new: "mem.ce_index_new",
  rewrite: "mem.ce_index_rewrite",
  unchanged: "mem.ce_index_unchanged",
  symlink: "mem.ce_index_symlink",
} as const;
const reasonLabel = (r: string): string => tMaybe("mem.ce_reason_" + r) ?? r;

export function ClaudeExportPanel({ reload, onClose }: { reload: number; onClose?: () => void }) {
  const tr = useT();
  const toast = useToast();
  const [sources, setSources] = useState<ClaudeExportSource[] | null>(null);
  const [loadErr, setLoadErr] = useState("");
  const [project, setProject] = useState("");
  const [preview, setPreview] = useState<ClaudeExportPreview | null>(null);
  const [previewErr, setPreviewErr] = useState("");
  const [overwrite, setOverwrite] = useState<Set<string>>(new Set());
  const [busy, setBusy] = useState(false);
  const [again, setAgain] = useState(0);
  // Hidden files that hold a newer edit the write-back could not put back; shown until the next apply.
  const [kept, setKept] = useState<string[]>([]);
  const [result, setResult] = useState<string | null>(null);
  // The outcome is both toasted and kept in the frame until another project is picked.
  const notify = (msg: string, opts?: ToastOptions) => {
    toast(msg, opts);
    setResult(msg);
  };

  useApiLoad(
    getClaudeExportSources,
    (res) => {
      setLoadErr(isOk(res) ? "" : errText(res.error));
      setSources(isOk(res) ? (res.projects ?? []) : []);
    },
    [reload, again],
  );

  // Only the latest request may answer: a slow preview for a project picked earlier must not
  // replace the one shown, or the token would be paired with another project.
  const seqRef = useRef(0);
  const loadPreview = useCallback(async (id: string) => {
    const seq = ++seqRef.current;
    setPreview(null);
    setPreviewErr("");
    setOverwrite(new Set());
    if (!id) return;
    const res = await getClaudeExportPreview(id);
    if (seq !== seqRef.current) return;
    if (res === null) return; // unknown answer: the preview stays unloaded
    if (!isOk(res)) {
      setPreviewErr(errDetail(res.error));
      return;
    }
    setPreview(res);
  }, []);

  const pick = (id: string) => {
    setProject(id);
    setResult(null);
    void loadPreview(id);
  };

  const toggle = (name: string) =>
    setOverwrite((prev) => {
      const next = new Set(prev);
      if (!next.delete(name)) next.add(name);
      return next;
    });

  const count = (st: ClaudeExportStatus) => preview?.counts[st] ?? 0;
  const changes = count("new") + count("update") + count("remove") + overwrite.size;
  const canApply = !!preview && !busy && (changes > 0 || preview.index === "new" || preview.index === "rewrite");

  const run = async () => {
    if (!preview) return;
    setBusy(true);
    setKept([]);
    try {
      // The project id also goes in the query: the CP audit ledger reads the URL only.
      const res = await applyClaudeExport(project, {
        project,
        token: preview.token,
        overwrite: [...overwrite],
      });
      if (!isOk(res)) {
        notify(errDetail(res.error));
        return;
      }
      const results = res.results ?? [];
      const done = results.filter((r) => r.result !== "skipped").length;
      const skipped = results.length - done;
      const indexFailed = res.index === "failed";
      setKept([
        ...results.map((r) => r.kept ?? ""),
        res.indexKept ?? "",
      ].filter(Boolean));
      const removed = results.some((r) => r.result === "removed");
      const writeFailed = indexFailed || results.some((r) => r.reason === "write_failed");
      notify(
        tr(skipped ? "mem.ce_done_skipped" : "mem.ce_done", { n: done, skipped }) + (indexFailed ? " " + tr("mem.ce_index_failed") : ""),
        // A rewritten MEMORY.md is work done even when no memory file was.
        runToast(done + (res.index === "written" ? 1 : 0), skipped, writeFailed, removed),
      );
    } catch {
      // The request may or may not have reached the Agent: re-read what is there now.
      notify(tr("mem.ce_failed"));
    } finally {
      setBusy(false);
      setAgain((n) => n + 1);
      void loadPreview(project);
    }
  };

  const statusLabels: Record<ClaudeExportStatus, string> = {
    new: tr("mem.ce_status_new"),
    update: tr("mem.ce_status_update"),
    remove: tr("mem.ce_status_remove"),
    conflict: tr("mem.ce_status_conflict"),
    secret: tr("mem.ce_status_secret"),
    unchanged: tr("mem.ce_status_unchanged"),
    native_only: tr("mem.ce_status_native_only"),
  };
  const step: WizardStep = busy ? "apply" : result ? "result" : preview ? "confirm" : project ? "preview" : "source";

  return (
    <WizardFrame title={tr("mem.ce_title")} intro={tr("mem.ce_intro")} step={step} busy={busy} result={result} onClose={onClose}>
      {loadErr && <p className="mem-warn">{loadErr}</p>}
      {sources === null ? (
        <p className="muted">{tr("common.loading")}</p>
      ) : sources.length === 0 ? (
        !loadErr && <p className="muted">{tr("mem.ce_none")}</p>
      ) : (
        <label className="mem-scope">
          <span className="muted">{tr("mem.ce_source")}</span>
          <select value={project} disabled={busy} onChange={(e) => pick(e.target.value)}>
            <option value="">{tr("mem.ce_pick")}</option>
            {sources.map((s) => (
              <option key={s.project.id} value={s.project.id} disabled={!!s.reason}>
                {`${s.project.display} (${s.count})${s.reason ? " — " + reasonLabel(s.reason) : ""}`}
              </option>
            ))}
          </select>
        </label>
      )}
      {previewErr && <p className="mem-warn">{previewErr}</p>}
      {project && !preview && !previewErr && <p className="muted">{tr("common.loading")}</p>}
      {preview && (
        <>
          <p className="muted ds-hint">{tr("mem.ce_to", { slug: preview.slug })}</p>
          {preview.switchOn && <p className="mem-warn">{tr("mem.ce_switch_on")}</p>}
          {kept.length > 0 && <p className="mem-warn">{tr("mem.ce_kept", { files: kept.join(", ") })}</p>}
          <GroupedPreview
            items={preview.items ?? []}
            order={STATUSES}
            statusOf={(i) => i.status}
            label={(st) => statusLabels[st as ClaudeExportStatus]}
            badge={(st) => "ci-" + st}
            open={(st) => st !== "unchanged" && st !== "native_only"}
            keyOf={(i) => i.name}
            selection={{
              shows: (_i, st) => st === "conflict",
              checked: (i) => overwrite.has(i.name),
              disabled: (i) => busy || LOCKED.has(i.reason ?? "") || i.reason === "forgotten_but_changed" || i.reason === "withdrawn_but_changed",
              label: (i) => tr("mem.ce_overwrite", { name: i.name }),
              toggle: (i) => toggle(i.name),
            }}
            renderItem={(i, st) => (
              <>
                <span className="mem-af-name">{i.name}</span>
                {i.reason && <span className="muted"> · {reasonLabel(i.reason)}</span>}
                {st === "secret" && <Findings findings={i.findings} />}
              </>
            )}
          />
          {preview.userScope > 0 && <p className="muted ds-hint">{tr("mem.ce_user_scope", { n: preview.userScope })}</p>}
          {(preview.notForClaude ?? 0) > 0 && (
            <p className="muted ds-hint">{tr("mem.ce_other_kinds", { n: preview.notForClaude ?? 0 })}</p>
          )}
          {(preview.withheld ?? 0) > 0 && <p className="mem-warn">{tr("mem.ce_withheld", { n: preview.withheld ?? 0 })}</p>}
          {preview.truncated && <p className="mem-warn">{tr("mem.ci_truncated")}</p>}
          <p className="muted ds-hint">
            {tr(INDEX_KEY[preview.index], { listed: preview.indexListed, more: preview.indexMore })}
          </p>
          <div className="mem-ci-actions">
            <Button variant="primary" disabled={!canApply} onClick={() => void run()}>
              {tr("mem.ce_apply", { n: changes })}
            </Button>
          </div>
        </>
      )}
    </WizardFrame>
  );
}
