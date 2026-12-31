import { NO_AUTOFILL } from "../../../ui/noAutofill.ts";
import { useState } from "react";
import { errDetail, raw } from "../../../core/api/client.ts";
import { putOpencodeKey } from "./credentialsApi.ts";
import { useToast } from "../../../ui/ToastProvider.tsx";
import { useT } from "../../../lib/i18n/index.ts";
import { ProviderCard, StatusPill, IssueLink } from "../parts/providerCard.tsx";
import { useReportDirty } from "../parts/dirtyScope.tsx";

/** One provider key a card offers: its env name in the store, the route it opens, and where the
 *  provider issues one. An empty env is the free-form custom entry. */
export interface KeyPreset {
  id: string;
  label: string;
  env: string;
  route: string;
  issueUrl?: string;
}

/**
 * ProviderKeyCard is a provider's API keys (ADR 0138 D16): the Anthropic key
 * under Anthropic, the OpenAI key under OpenAI, and so on. The keys live where they always have,
 * in the store opencode serves from (PUT/DELETE api/connections/opencode, decision 3a: "the store
 * slot unchanged first"), and claude's anthropic-api reads the same one. Only presets whose route
 * the policy allows are offered (D10a); the caller lists only the stored keys it may show.
 */
export function ProviderKeyCard({
  id,
  name,
  presets,
  stored,
  storedKnown = true,
  ownsEnv,
  reload,
  restartPending,
}: {
  id: string;
  name: string;
  /** The keys this card can add, already narrowed to allowed routes. */
  presets: KeyPreset[];
  /** Stored key names (never the keys) this card shows. */
  stored: string[];
  /** False when the Agent did not say which keys are stored: the card then claims no state. */
  storedKnown?: boolean;
  /** Whether a custom env name belongs to this card (the "other providers" card takes any). */
  ownsEnv?: (env: string) => boolean;
  reload: () => void;
  /** opencode holds a changed key only after its daemon restarts (offered on its own card). */
  restartPending?: boolean;
}) {
  const tr = useT();
  const toast = useToast();
  const [presetId, setPresetId] = useState(presets[0]?.id ?? "");
  const [customEnv, setCustomEnv] = useState("");
  const [key, setKey] = useState("");
  // A save clears the fields and leaves the provider chosen.
  const [savedPreset, setSavedPreset] = useState(presetId);
  const [busy, setBusy] = useState(false);
  const shown = (id: string) => presets.find((p) => p.id === id) ?? presets[0];
  const active = shown(presetId);
  useReportDirty(key !== "" || customEnv !== "" || active !== shown(savedPreset));
  const envName = active ? (active.env || customEnv.trim().toUpperCase()) : "";
  const customOk = !active || active.env !== "" || !ownsEnv || ownsEnv(envName);

  const add = async () => {
    if (!envName || !key.trim() || !customOk) return;
    setBusy(true);
    try {
      const res = await putOpencodeKey(envName, key.trim());
      if (res && res.error) {
        toast(tr("common.save_failed_msg", { msg: errDetail(res.error) }));
        return;
      }
      setKey("");
      setCustomEnv("");
      setSavedPreset(presetId);
      reload();
    } finally {
      setBusy(false);
    }
  };
  const remove = async (env: string) => {
    await raw(`api/connections/opencode/${encodeURIComponent(env)}`, { method: "DELETE" });
    reload();
  };

  return (
    <ProviderCard
      id={id}
      data-settings-item={`credentials.${id}`}
      name={name}
      status={storedKnown && <StatusPill on={stored.length > 0}>{stored.length > 0 ? tr("conn.connected") : tr("conn.disconnected")}</StatusPill>}
    >
      <div className="p-body">
        {stored.length > 0 && (
          <ul className="oc-keys">
            {stored.map((e) => (
              <li key={e}>
                <code>{e}</code>
                <button className="icon danger" title={tr("common.delete")} onClick={() => void remove(e)}>
                  ✕
                </button>
              </li>
            ))}
          </ul>
        )}
        {restartPending && <p className="ps-note">{tr("cred.key_restart_pending")}</p>}
        {active && (
          <>
            {active.issueUrl && <IssueLink url={active.issueUrl} />}
            <div className="flow">
              {presets.length > 1 && (
                <select className="cinput" value={active.id} onChange={(e) => setPresetId(e.target.value)}>
                  {presets.map((p) => (
                    <option key={p.id} value={p.id}>
                      {p.label}
                    </option>
                  ))}
                </select>
              )}
              {active.env === "" && (
                <input {...NO_AUTOFILL}
                  className="cinput"
                  placeholder={tr("agents.oc_env_placeholder")}
                  value={customEnv}
                  onChange={(e) => setCustomEnv(e.target.value)}
                />
              )}
              <input {...NO_AUTOFILL}
                className="cinput"
                type="password"
                placeholder={envName ? tr("agents.oc_key_value", { env: envName }) : tr("agents.oc_key_fallback")}
                value={key}
                onChange={(e) => setKey(e.target.value)}
              />
              <button disabled={busy || !envName || !key.trim() || !customOk} onClick={() => void add()}>
                {tr("conn.connect")}
              </button>
            </div>
          </>
        )}
      </div>
    </ProviderCard>
  );
}
