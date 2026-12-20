import { useT } from "../../../lib/i18n/index.ts";
import { buildLabel } from "../../../lib/version.ts";
import { useDeploymentVersion, imageLabel } from "../deploymentVersion.ts";
import { Row } from "../parts/controls.tsx";
import { LICENSES_TXT, openThirdPartyLicenses } from "./licenses.ts";

// AboutTab — what this Console is, and where the licences of what it ships are.
//
// The licence text is not rendered here: a Settings tab is a small panel, and the notices of
// ~130 packages are a document. The link opens it in the Markdown pane (openThirdPartyLicenses),
// and nothing is fetched until it is pressed, so this tab costs no request of its own beyond the
// deployment version the account menu already reads.
export function AboutTab() {
  const tr = useT();
  const dep = useDeploymentVersion(true);
  return (
    <div className="display-settings about-tab">
      <section className="ds-group">
        <h4 className="ds-title">{tr("about.build_title")}</h4>
        {dep && <Row label={tr("about.version")}>{dep.version}</Row>}
        {dep?.image && <Row label={tr("about.image")}>{imageLabel(dep.image)}</Row>}
        <Row label={tr("about.console_build")}>{buildLabel()}</Row>
      </section>
      <section className="ds-group">
        <h4 className="ds-title">{tr("about.licenses_title")}</h4>
        <p className="field-help">{tr("about.licenses_help")}</p>
        <div className="flow">
          {/* A real link, so "open in a new tab" and "copy address" work; a plain click opens the
              pane instead. The target is the .txt, which a browser shows whatever the server maps
              .md to. */}
          <a
            href={LICENSES_TXT}
            className="about-licenses-link"
            onClick={(e) => {
              if (e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
              e.preventDefault();
              openThirdPartyLicenses();
            }}
          >
            {tr("about.licenses_open")}
          </a>
        </div>
      </section>
    </div>
  );
}
