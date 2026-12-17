// UsedUpKindHints — why an agent picker no longer offers a harness whose provided route has used up
// its budget (usedUpKinds), and when it comes back. One sentence for every picker that says it; the
// caller passes the ones its own list would otherwise hold.
import { useT } from "../../lib/i18n/index.ts";
import { fmtDateTime } from "../../lib/intl.ts";
import { kindDisplayName } from "../../lib/sessionkind.ts";
import type { UsedUpKind } from "../../agents/launchAccess.ts";

export function UsedUpKindHints({ usedUp }: { usedUp: UsedUpKind[] }) {
  const tr = useT();
  return (
    <>
      {usedUp.map(({ kind, route }) => (
        <div key={kind} className="ui-field-hint ui-field-hint--warn launch-used-up-kind">
          {tr("launch.provided_kind_used_up", { agent: kindDisplayName(kind), reset: fmtDateTime(new Date(route.reset)) })}
        </div>
      ))}
    </>
  );
}
