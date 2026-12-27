// Re-asking the AWS / Google Cloud login profiles after a tenant switch. Both workspaces running
// means no running edge re-asks, and the chips stay hidden while profiles is null, so a first
// answer lost to the agent's 502 would leave them empty. Shaped for useRetryLoad: false = ask again.
import { useAwsLoginStore } from "../features/awslogin/store.ts";
import { useGcpLoginStore } from "../features/gcplogin/store.ts";
import { useWorkspaceStore } from "../core/store/workspace.ts";

/** Drops what the login stores hold of the previous user or tenant and asks for the pending logins
 *  again. The profiles are asked for by the caller. */
export function reloadCloudLogins(): void {
  for (const store of [useAwsLoginStore.getState(), useGcpLoginStore.getState()]) {
    store.reset();
    void store.refresh();
  }
}

/** true when both answered, or when the workspace is stopped or does not exist yet (its running edge asks instead). */
export async function reloadCloudProfiles(): Promise<boolean> {
  const [aws, gcp] = await Promise.all([
    useAwsLoginStore.getState().refreshExpiry(),
    useGcpLoginStore.getState().refreshProfiles(),
  ]);
  if (aws !== null && gcp) return true;
  const st = useWorkspaceStore.getState().state;
  return st === "stopped" || st === "none";
}
