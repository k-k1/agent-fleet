import { useEffect, useState } from "react";
import { useToast } from "../../../ui/ToastProvider.tsx";
import { useT } from "../../../lib/i18n/index.ts";
import { isOk } from "../api.ts";
import { useReportEdited } from "../parts/dirtyScope.tsx";
import { putGitProviderIdentity } from "./connectApi.ts";

// IdentityFields edits the commit user.name / user.email a provider uses. The Agent
// bakes it into each of that host's repo's local .git/config, so it applies to EVERY
// commit path (terminal / claude / Console), and each repo can still override it.
// Empty = use the connected account (auto-seeded).
export function IdentityFields({ host, name0, email0 }: { host: string; name0?: string; email0?: string }) {
  const tr = useT();
  const toast = useToast();
  const [name, setName] = useState(name0 || "");
  const [email, setEmail] = useState(email0 || "");
  const [busy, setBusy] = useState(false);
  const [saved, setSaved] = useState([name, email]);
  useReportEdited([name.trim(), email.trim()], saved);
  useEffect(() => {
    setName(name0 || "");
    setEmail(email0 || "");
    setSaved([name0 || "", email0 || ""]);
  }, [name0, email0]);
  const save = async () => {
    setBusy(true);
    try {
      const res = await putGitProviderIdentity(host, {
        name: name.trim(),
        email: email.trim(),
      });
      if (res && !isOk(res)) {
        toast(tr("common.save_failed_msg", { msg: String(res.error.message || res.error) }));
        return;
      }
      setSaved([name.trim(), email.trim()]);
      toast(tr("git.identity_saved"), { kind: "success" });
    } finally {
      setBusy(false);
    }
  };
  return (
    <div className="git-identity">
      <div className="gi-title">{tr("git.identity_title")}</div>
      <div className="gi-row">
        <input autoComplete="name" className="cinput" placeholder={tr("git.name_placeholder_ex")} value={name} onChange={(e) => setName(e.target.value)} />
        <input autoComplete="email" className="cinput" placeholder="email" value={email} onChange={(e) => setEmail(e.target.value)} />
        <button disabled={busy} onClick={save}>
          {tr("common.save")}
        </button>
      </div>
      <div className="field-help">{tr("git.identity_help")}</div>
    </div>
  );
}
