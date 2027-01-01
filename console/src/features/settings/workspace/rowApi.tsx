import { useCallback, useEffect, useState } from "react";
import type { ChangeEvent, ReactNode } from "react";
import { raw, rawJSON } from "../../../core/api/client.ts";
import type { ToastOptions } from "../../../ui/ToastProvider.tsx";
import { t } from "../../../lib/i18n/index.ts";
import type { Reply } from "../api.ts";
import { usePageReads, type Answer } from "../connect/useAnswer.ts";
import { signInSaveError } from "./ssmSignIns.ts";
import type { SsmFailBody } from "./ssmApi.ts";

// What the pages of the AWS profiles, the SSM hosts and the Google Cloud profiles share: rows the
// Control Plane holds, each edited in a form in its own place.

const errMsg = (e: unknown): string => String((e as { message?: unknown } | null)?.message || e);

// postJSON POSTs/PUTs and surfaces failures loudly (a stale CP without the routes
// returns 404 non-JSON, which would otherwise be swallowed). Returns true on success.
export async function postJSON(path: string, method: string, body: unknown, toast: (msg: string, opts?: ToastOptions) => void): Promise<boolean> {
  let res;
  try {
    res = await rawJSON(path, method, body);
  } catch (e) {
    toast(t("ssm.comm_failed", { msg: errMsg(e) }));
    return false;
  }
  if (!res.ok) {
    const j: SsmFailBody = await res.json().catch(() => null);
    // A sign-in refusal (ADR 0125) says what to do about it in the member's words.
    const known = signInSaveError(j?.error?.code);
    toast(known ? t(known) : t("ssm.save_failed_http", { status: res.status, detail: failDetailOf(res, j) }), { kind: "error" });
    return false;
  }
  return true;
}

// deleteRow DELETEs and, like postJSON, says why it failed. Callers clean up only on "ok":
// a refused delete leaves the row, and its form and marks with it. "in_use" is the server
// refusing a profile that hosts still use (409 ssm_profile_in_use), which means this
// page's host list is stale.
export async function deleteRow(path: string, toast: (msg: string, opts?: ToastOptions) => void): Promise<"ok" | "in_use" | "failed"> {
  let res;
  try {
    res = await raw(path, { method: "DELETE" });
  } catch (e) {
    toast(t("ssm.comm_failed", { msg: errMsg(e) }));
    return "failed";
  }
  if (!res.ok) {
    const j: SsmFailBody = await res.json().catch(() => null);
    if (j?.error?.code === "ssm_profile_in_use" && Array.isArray(j.hosts)) {
      toast(profileInUse(j.hosts, Array.isArray(j.profiles) ? j.profiles : []), { kind: "error" });
      return "in_use";
    }
    toast(t("ssm.delete_failed_http", { status: res.status, detail: failDetailOf(res, j) }));
    return "failed";
  }
  return "ok";
}

export function profileInUse(aliases: string[], dependents: string[] = []): string {
  if (dependents.length > 0) return t("ssm.profile_in_use_source", { n: dependents.length, profiles: dependents.join(", ") });
  return t("ssm.profile_in_use", { n: aliases.length, hosts: aliases.join(", ") });
}

function failDetailOf(res: Response, j: SsmFailBody): string {
  return j?.error?.message ? " — " + j.error.message : res.status === 404 ? t("ssm.save_failed_404") : "";
}

// Meta / Field reuse the shared primitives from mcpForm.tsx (they were identical).
// FieldGroup / Field build the labeled add-form: a bordered group holding fields that
// each carry a label, an optional required * marker, and a hint (where the value comes
// from and its format). Required vs optional is conveyed per-field (the * marker + hint),
// so one group suffices — no separate required / advanced boxes. `title` is optional
// (omitted for the single merged group).
export function FieldGroup({ title, optional, children }: { title?: ReactNode; optional?: ReactNode; children: ReactNode }) {
  return (
    <div className="ssm-fgroup">
      {title && (
        <div className="ssm-fg-title">
          {title}
          {optional && <span className="opt"> {optional}</span>}
        </div>
      )}
      <div className="ssm-fgrid">{children}</div>
    </div>
  );
}

// pick copies a row's form fields as strings, so a field the CP left out edits as "".
export function pick(row: object | null | undefined, empty: Record<string, string>): Record<string, string> {
  const out: Record<string, string> = {};
  for (const k of Object.keys(empty)) {
    const v = (row as Record<string, unknown> | null | undefined)?.[k];
    out[k] = v == null ? "" : String(v);
  }
  return out;
}

export type FieldEvent = ChangeEvent<HTMLInputElement | HTMLSelectElement>;

/** The rows of a page's list, and why the last read of them failed ("" when it did not). They start as what
 *  the list of connections has (`known`), which is told every answer. They are read again when `fresh` changes,
 *  and with `reload` after a change.
 *
 *  A failed read keeps the rows (null if there never were any) and says so. Never replace them with []: the page
 *  reads a row missing from a new list as deleted and closes its open form, so a transient failure would throw
 *  away an unsaved draft. */
export function useRows<T>(list: () => Promise<Reply<T[]> | null>, known: Pick<Answer<T[]>, "value" | "set" | "lost"> | undefined, fresh: string | undefined) {
  const [rows, setRows] = useState<T[] | null>(known?.value ?? null);
  const [err, setErr] = useState("");
  const report = known?.set;
  const begin = usePageReads(known?.lost);
  const load = useCallback(
    (wrote: boolean) => {
      const read = begin(wrote);
      list()
        .then((d) => {
          if (!Array.isArray(d)) throw new Error(d?.error?.message || "unexpected response");
          if (!read.answered()) return;
          setRows(d);
          setErr("");
          report?.(d);
        })
        .catch((e) => {
          if (read.failed()) setErr(errMsg(e));
        });
    },
    [list, report, begin],
  );
  const reload = useCallback(() => load(true), [load]);
  useEffect(() => load(false), [load, fresh]);
  return { rows, err, reload };
}
