import { useEffect, useRef, useState } from "react";
import { formatDate, t } from "../../i18n";
import { Button, toast } from "../../ui/atoms";
import { AdminError, errorText, getMailNameRecovery, restoreMailNameRecovery } from "../api";
import { useAdminExtensionAssistant } from "../extension-scope";
import type { AdminExtension, MailNameAccount, MailNameRecoveryView } from "../types";

export function MailNameRecovery({ extension }: { extension: AdminExtension }) {
  const assistantId = useAdminExtensionAssistant();
  const [view, setView] = useState<MailNameRecoveryView | null>(null);
  const [error, setError] = useState("");
  const [reload, setReload] = useState(0);

  useEffect(() => {
    let live = true;
    setView(null);
    setError("");
    void getMailNameRecovery(extension.id, assistantId).then((next) => {
      if (live) setView(next);
    }).catch((e: unknown) => {
      if (!live || e instanceof AdminError && e.status === 404) return;
      if (live) setError(errorText(e));
    });
    return () => {
      live = false;
    };
  }, [assistantId, extension.id, reload]);

  if (!view?.accounts.length && !view?.pending && !error) return null;
  return (
    <section className="grid min-w-0 gap-2 rounded-control bg-inset px-3 py-2.5 shadow-hairline" aria-label={t("admin-pages-extensions.mail_name_title")}>
      <div>
        <h3 className="text-tree-row font-medium text-ink">{t("admin-pages-extensions.mail_name_title")}</h3>
        <p className="mt-0.5 text-label leading-relaxed text-ink-2">{t("admin-pages-extensions.mail_name_hint")}</p>
      </div>
      {error && <p role="alert" className="text-label text-red">{error}</p>}
      {error && <div className="flex justify-end"><Button tone="quiet" onClick={() => setReload((n) => n + 1)}>{t("admin-pages-extensions.mail_name_retry")}</Button></div>}
      {view?.pending && <p className="text-label leading-relaxed text-ink-2">{t("admin-pages-extensions.mail_name_pending")}</p>}
      {view?.accounts.map((account) => (
        <MailNameAccountRow key={account.account_id} extension={extension} account={account} onRestored={() => setReload((n) => n + 1)} />
      ))}
    </section>
  );
}

function MailNameAccountRow({ extension, account, onRestored }: {
  extension: AdminExtension;
  account: MailNameAccount;
  onRestored: () => void;
}) {
  const assistantId = useAdminExtensionAssistant();
  const [generation, setGeneration] = useState("");
  const [confirmed, setConfirmed] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const mounted = useRef(true);
  useEffect(() => {
    mounted.current = true;
    return () => { mounted.current = false; };
  }, []);

  const restore = async () => {
    if (!generation || !confirmed || busy) return;
    setBusy(true);
    setError("");
    try {
      await restoreMailNameRecovery(extension.id, account.account_id, generation, assistantId);
      if (mounted.current) {
        onRestored();
        toast(t("admin-pages-extensions.mail_name_done"), "ok");
        setGeneration("");
        setConfirmed(false);
        setBusy(false);
      }
    } catch (e) {
      if (mounted.current) {
        setError(errorText(e));
        setBusy(false);
      }
    }
  };

  return (
    <fieldset disabled={busy} className="grid min-w-0 gap-2 border-t border-line pt-2">
      <legend className="px-1 text-label font-medium text-ink">{account.email}</legend>
      <label className="grid gap-1.5">
        <span className="text-submeta text-ink-2">{t("admin-pages-extensions.mail_name_old_name")}</span>
        <select value={generation} onChange={(e) => setGeneration(e.target.value)} className="min-h-8 rounded-control bg-field px-2 text-label text-ink">
          <option value="">{t("admin-pages-extensions.mail_name_choose")}</option>
          {account.candidates.map((candidate) => (
            <option key={candidate.generation} value={candidate.generation}>
              {candidate.display_name || t("admin-pages-extensions.mail_name_empty")} · {formatDate(candidate.generation, { dateStyle: "medium", timeStyle: "medium" })}
            </option>
          ))}
        </select>
      </label>
      <label className="flex cursor-pointer items-start gap-2 text-label leading-relaxed text-ink">
        <input type="checkbox" className="mt-0.5 size-3.5 shrink-0 accent-[var(--accent)]" checked={confirmed} onChange={(e) => setConfirmed(e.target.checked)} />
        <span>{t("admin-pages-extensions.mail_name_confirm", { email: account.email })}</span>
      </label>
      {error && <p role="alert" className="text-label text-red">{error}</p>}
      <div className="flex justify-end">
        <Button tone="primary" disabled={!generation || !confirmed} busy={busy} onClick={() => void restore()}>{t("admin-pages-extensions.mail_name_restore")}</Button>
      </div>
    </fieldset>
  );
}
