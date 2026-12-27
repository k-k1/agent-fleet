// The row that opens the Assistant's main conversation. The Assistants view shows it while the
// workspace is stopped too: the Control Plane's facts are readable then.
import { Icon } from "../../ui/Icon.tsx";
import { useT } from "../../lib/i18n/index.ts";
import { useLayoutStore } from "../../layout/store.ts";
import { activePane, allPanes } from "../../layout/ops.ts";
import { assistantTarget, openAssistantMain } from "./open.ts";

export function AssistantRow() {
  const tr = useT();
  const layout = useLayoutStore((s) => s.layout);
  const openTargetInNew = useLayoutStore((s) => s.openTargetInNew);
  const open = allPanes(layout).some((p) => p.content.kind === "assistant");
  const active = activePane(layout)?.content.kind === "assistant";
  return (
    <ul className="sess-list">
      <li className={"chat-row chat-row--main" + (open ? " is-open" : "") + (active ? " chat-row--active" : "")}>
        <button
          type="button"
          className="chat-open"
          aria-current={active ? "true" : undefined}
          title={tr("asst.main.rail_hint")}
          onClick={(e) => (e.ctrlKey || e.metaKey ? openTargetInNew(assistantTarget) : openAssistantMain())}
          onMouseDown={(e) => e.button === 1 && e.preventDefault()}
          onAuxClick={(e) => e.button === 1 && openTargetInNew(assistantTarget)}
        >
          <span className="sess-kic chat-kic">
            <Icon name="sparkle" />
          </span>
          <span className="chat-open-title">{tr("pane.kind.assistant")}</span>
        </button>
      </li>
    </ul>
  );
}
