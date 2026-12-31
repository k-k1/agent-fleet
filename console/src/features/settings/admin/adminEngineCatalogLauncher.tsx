import { useEffect, useRef } from "react";
import { useT } from "../../../lib/i18n/index.ts";
import { useSettingsUI } from "../store.ts";
import { EngineModelsAdminView } from "./adminEngineModels.tsx";
import { useEngineRows } from "./useEngineRows.ts";
import { openEngineAdd } from "./openEngineAdd.ts";

/** Compatibility door for the former settings page. Existing navigation still works, but the
 * durable model-management surface is now the pop-out-capable catalogue pane. */
export function EngineCatalogLauncher() {
  const tr = useT();
  const { rows, sources, err } = useEngineRows();
  const closeAdmin = useSettingsUI((state) => state.closeAdmin);
  const closeSettingsThen = useSettingsUI((state) => state.closeSettingsThen);
  const opened = useRef(false);
  useEffect(() => {
    if (opened.current || !rows?.length) return;
    opened.current = true;
    closeSettingsThen(() => {
      openEngineAdd(rows[0].key, false, "registered");
      closeAdmin();
    });
  }, [closeAdmin, closeSettingsThen, rows]);
  if (err) return <p className="form-err pad">{err}</p>;
  if (rows === null) return <p className="muted pad">{tr("common.loading")}</p>;
  // With no engine there is no pane target; retain the engine-less upstream browser.
  if (rows.length === 0) return <EngineModelsAdminView sources={sources} />;
  return <p className="muted pad">{tr("admin.catalog_opening" as never)}</p>;
}
