import type { CliInstallKind } from "../../../agents/registry.ts";
import { useT } from "../../../lib/i18n/index.ts";
import { kindDisplayName } from "../../../lib/sessionkind.ts";

// Shown in place of a sign-in whose CLI is not installed. The sign-in cannot run without the binary, so
// this says why instead of offering a button that would fail; the install is above it on the page.
export function NotInstalled({ kind }: { kind: CliInstallKind }) {
  const tr = useT();
  return (
    <div className="p-body">
      <p className="ps-note ps-note-warn">
        {tr("cred.cli_not_installed", { name: kindDisplayName(kind) })}
      </p>
    </div>
  );
}
