// SavedDefaultHints — why an agent picker with no route choice no longer offers a harness whose
// saved default route names a connection that is gone.
import { useT } from "../../lib/i18n/index.ts";
import { kindDisplayName } from "../../lib/sessionkind.ts";

export function SavedDefaultHints({ kinds }: { kinds: readonly string[] }) {
  const tr = useT();
  return (
    <>
      {kinds.map((kind) => (
        <div key={kind} className="ui-field-hint ui-field-hint--warn launch-saved-default-gone">
          {tr("launch.saved_default_gone", { agent: kindDisplayName(kind) })}
        </div>
      ))}
    </>
  );
}
