// One service's page of Settings > Connections with the reader the settings screen gives it, without the
// screen around it. Import it after the test's own vi.mock of the API client.
import { ConnectPage } from "../features/settings/connect/ConnectPage.tsx";
import { useConnectAccess } from "../features/settings/connect/connectAccess.ts";
import type { ConnectId } from "../features/settings/connect/connectPages.ts";

export function ConnectTestPage({ id }: { id: ConnectId }) {
  return <ConnectPage id={id} access={useConnectAccess(true, id)} />;
}
