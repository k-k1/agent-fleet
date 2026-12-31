// SectionBoundary — keeps a settings section's render error inside the content pane. Without it
// React unmounts the whole tree: the Console goes white, and since the settings reopen on the last
// section it goes white again after a reload.
import { Component, type ErrorInfo, type ReactNode } from "react";
import { useT } from "../../../lib/i18n/index.ts";
import { Button } from "../../../ui/Button.tsx";
import { EmptyState } from "../../../ui/EmptyState.tsx";

function SectionFailed({ onRetry }: { onRetry: () => void }) {
  const tr = useT();
  return (
    <div role="alert">
      <EmptyState icon="warning" title={tr("set.section_failed")} hint={tr("set.section_failed_hint")}>
        <Button icon="refresh" onClick={onRetry}>
          {tr("set.section_retry")}
        </Button>
      </EmptyState>
    </div>
  );
}

interface Props {
  /** What the content shows (section, tenant, member). A failure is dropped when it changes. */
  resetKey: string;
  children: ReactNode;
}

export class SectionBoundary extends Component<Props, { failed: boolean }> {
  state = { failed: false };

  static getDerivedStateFromError() {
    return { failed: true };
  }

  componentDidCatch(error: unknown, info: ErrorInfo) {
    console.error("settings section failed to render", error, info.componentStack);
  }

  // Not a `key` on the boundary: that would also remount a working section whose tenant changed.
  // The prevState test keeps the commit that caught an error from clearing it straight away, when
  // the throwing render is the one that changed resetKey.
  componentDidUpdate(prev: Props, prevState: { failed: boolean }) {
    if (prevState.failed && this.state.failed && prev.resetKey !== this.props.resetKey) {
      this.setState({ failed: false });
    }
  }

  render() {
    if (this.state.failed) return <SectionFailed onRetry={() => this.setState({ failed: false })} />;
    return this.props.children;
  }
}
