import { useEffect, useState } from "react";
import { listSshDevices, type SshDevices } from "./connectApi.ts";
import { isOk, type Reply } from "../api.ts";

// Whether this deployment serves Workspace SSH at all. The rail asks before it draws the tab, and
// the tab asks for its device list, so both go through one request when they overlap.
//
// The signal is the one the SSH devices section always used: the whole /api/ssh/* tree answers a
// plain-text 404 (before any session is looked at) on a deployment without AF_SSH. The tenant's
// opt-in switch is not part of it: the member routes ignore it, so a member of a tenant with the
// switch off still sees the tab and the install block.

// api() synthesizes `http_<status>` for a body that is not JSON, which is what Go's
// http.NotFound writes. Only that code means "not served": a JSON 404 (an unknown tenant, a
// missing membership) is a real fault and must reach the alert.
export function isNotServed(res: unknown): boolean {
  const err = (res as { error?: { code?: string } } | null | undefined)?.error;
  return err?.code === "http_404";
}

// Deployment-wide and fixed for the life of the page, so a definite answer is kept. A failure
// (CP starting, 5xx, offline) is not an answer and is asked again the next time.
let served: boolean | null = null;
let inflight: Promise<Reply<SshDevices> | null> | null = null;

function remember(res: Reply<SshDevices> | null): void {
  if (isNotServed(res)) served = false;
  else if (isOk(res) && Array.isArray(res.devices)) served = true;
}

/** GET api/ssh/devices, with callers that overlap sharing one request. Use it for a first load;
 *  a reload after a change must call listSshDevices directly so it never joins an older request. */
export function fetchSshDevices(): Promise<Reply<SshDevices> | null> {
  if (!inflight) {
    const p = listSshDevices().then(
      (res) => {
        inflight = null;
        remember(res);
        return res;
      },
      (e) => {
        inflight = null;
        throw e;
      },
    );
    inflight = p;
  }
  return inflight;
}

/** A load that answered outside fetchSshDevices (a reload) still tells whether SSH is served. */
export function noteSshDevicesReply(res: Reply<SshDevices> | null): void {
  remember(res);
}

/** true = serve the tab, false = the deployment does not serve SSH, null = not known yet (the rail
 *  stays without the entry, so it never appears and then disappears). Any answer other than the
 *  plain-text 404 keeps the tab: it then reports its own failure instead of vanishing. */
export function useSshServed(): boolean | null {
  const [ok, setOk] = useState<boolean | null>(served);
  useEffect(() => {
    if (served !== null) {
      setOk(served);
      return;
    }
    let cancelled = false;
    fetchSshDevices().then(
      () => { if (!cancelled) setOk(served ?? true); },
      () => { if (!cancelled) setOk(true); },
    );
    return () => {
      cancelled = true;
    };
  }, []);
  return ok;
}
