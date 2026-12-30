import { useT } from "../../../lib/i18n/index.ts";
import type { ItemText } from "../items/types.ts";
import type { LinkMiss } from "./useSettingsItemLink.ts";

// Why the setting a link points to is not on the page. The live region is there before the text, or a
// screen reader does not announce it.
export function SettingsLinkMiss({ miss }: { miss: LinkMiss | null }) {
  const tr = useT();
  const text = (x: ItemText) => (typeof x === "string" ? tr(x) : x.name);
  const { item, why, of } = miss ?? {};
  const name = item && (item.under ? `${text(item.under)}: ${text(item.label)}` : text(item.label));
  return (
    <div role="status">
      {why && (
        <p className="settings-link-miss">
          {name && <>{tr("set.link_missing", { name })} </>}
          {tr(`set.link_${why}`, { name: of ? text(of) : (item?.requires ?? "") })}
        </p>
      )}
    </div>
  );
}
