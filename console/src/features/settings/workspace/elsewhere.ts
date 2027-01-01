// The settings that are neither preferences nor instructions, for the download and for showing them
// beside a file's (ADR 0160 decisions 8 and 9). By the ids of the settings list, so that each has a
// link to where the member changes it: nothing here is written from a file.
import { api } from "../../../core/api/client.ts";
import { getPushPrefs, type PushPrefs } from "../../push/pushApi.ts";
import { getToolchains, getWsSettings } from "../api.ts";

const WS: Record<string, string> = {
  autoImageRefresh: "env.image-refresh",
  agentUpdate: "env.agent-update",
  signinStart: "env.start-at-sign-in",
  previewPorts: "preview.ports",
  previewFixedSlug: "preview.fixed-url",
  previewTenantShare: "preview.tenant",
  previewPublic: "preview.public",
  previewCrossOrigin: "preview.cross-origin",
};
const TOOLCHAINS: Record<string, string> = { timezone: "env.time-zone", go: "env.go", java: "env.java", node: "env.node" };

const pick = (from: object, names: Record<string, string>): Record<string, unknown> =>
  Object.fromEntries(
    Object.entries(names)
      .map(([k, id]) => [id, (from as Record<string, unknown>)[k]] as const)
      .filter(([, v]) => v !== undefined),
  );

/** Null when either store could not be read: half of them must not pass for all. */
export async function readWorkspaceSettings(): Promise<Record<string, unknown> | null> {
  try {
    const [ws, tools] = await Promise.all([getWsSettings(), getToolchains()]);
    if (!ws || !tools || "error" in ws || "error" in tools) return null;
    return { ...pick(ws, WS), ...pick(tools, TOOLCHAINS) };
  } catch {
    return null;
  }
}

/** What is switched off for push. Never a browser's address: the read holds none. */
export async function readNotifications(): Promise<PushPrefs | null> {
  try {
    const { off, offOrigins } = await getPushPrefs();
    return { off, offOrigins };
  } catch {
    return null;
  }
}

/** The values of `names` the Agent's secret scan flags; null when there is no scan to ask. */
export async function scanValues(names: Record<string, unknown>): Promise<string[] | null> {
  try {
    const res = (await api("api/settings-scan", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ values: names }),
    })) as { flagged?: unknown } | null;
    return Array.isArray(res?.flagged) ? (res.flagged as string[]) : null;
  } catch {
    return null;
  }
}
