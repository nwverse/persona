// Quick Capture entry (#13530) on a domain space home: jot a note or link with space_hint=<slug>, then watch the
// hub sort and file it. The server has no dismiss route for captures (only GET/POST), so this panel creates and lists.
import { useCallback, useEffect, useState } from "react";
import { errorText } from "../../../lib/api";
import { ago } from "../../../lib/format";
import { createCapture, listCaptures, normalizeCaptureUrl, type Capture } from "../../../lib/space-entries";
import { Button, toast } from "../../../ui/atoms";
import { Icon } from "../../../ui/icons";
import { Empty, Field, Segmented, Tag, inputClass, textareaClass } from "../../assistant/parts";
import { t } from "../../../i18n";
import { captureStatusLabel } from "./labels";
import { PanelError, PanelLoading } from "./EntryBits";

export function CaptureEntryPanel({ slug, spaceTitle, readOnly, onMutated }: {
  slug: string;
  spaceTitle: string;
  readOnly?: boolean;
  onMutated?: () => void;
}) {
  const [captures, setCaptures] = useState<Capture[] | null>(null);
  const [loadError, setLoadError] = useState(false);
  const [kind, setKind] = useState<"text" | "url">("text");
  const [text, setText] = useState("");
  const [url, setUrl] = useState("");
  const [formError, setFormError] = useState("");
  const [busy, setBusy] = useState(false);

  const load = useCallback(async () => {
    setLoadError(false);
    try {
      setCaptures(await listCaptures());
    } catch {
      setLoadError(true);
    }
  }, []);

  useEffect(() => {
    void load();
  }, [load]);

  const submit = async () => {
    setFormError("");
    const note = text.trim();
    const link = url.trim();
    if (kind === "text" && !note) {
      setFormError(t("space-entries.capture_note_required"));
      return;
    }
    if (kind === "url") {
      if (!link) {
        setFormError(t("space-entries.capture_note_required"));
        return;
      }
      if (!normalizeCaptureUrl(link)) {
        setFormError(t("space-entries.capture_link_invalid"));
        return;
      }
    }
    setBusy(true);
    try {
      await createCapture({
        text: kind === "text" ? note : undefined,
        url: kind === "url" ? link : undefined,
        kind,
        spaceHint: slug,
      });
      toast(t("space-entries.capture_added", { space: spaceTitle || slug }), "ok");
      setText("");
      setUrl("");
      await load();
      onMutated?.();
    } catch (e) {
      toast(errorText(e), "error");
    } finally {
      setBusy(false);
    }
  };

  return (
    <div data-testid="space-entry-panel-captures" className="flex flex-col gap-4">
      {!readOnly && (
        <div className="flex flex-col gap-2.5 rounded-card bg-inset p-3">
          <Segmented
            label={t("space-entries.captures_title")}
            value={kind}
            onChange={setKind}
            testId="space-capture-kind"
            options={[
              { v: "text", label: t("space-entries.capture_kind_note"), testId: "space-capture-kind-text" },
              { v: "url", label: t("space-entries.capture_kind_link"), testId: "space-capture-kind-url" },
            ]}
          />
          {kind === "text" ? (
            <Field label={t("space-entries.capture_kind_note")}>
              <textarea
                data-testid="space-capture-text"
                className={textareaClass}
                rows={3}
                value={text}
                placeholder={t("space-entries.capture_note_placeholder", { space: spaceTitle || slug })}
                onChange={(e) => setText(e.target.value)}
              />
            </Field>
          ) : (
            <Field label={t("space-entries.capture_kind_link")}>
              <input
                data-testid="space-capture-url"
                className={inputClass}
                type="url"
                inputMode="url"
                value={url}
                placeholder={t("space-entries.capture_link_placeholder")}
                onChange={(e) => setUrl(e.target.value)}
                onKeyDown={(e) => {
                  if (e.key === "Enter") void submit();
                }}
              />
            </Field>
          )}
          {formError && <p role="alert" data-testid="space-capture-form-error" className="text-label text-red">{formError}</p>}
          <Button
            tone="primary"
            icon="plus"
            busy={busy}
            disabled={busy}
            testId="space-capture-submit"
            onClick={() => void submit()}
          >
            {busy ? t("space-entries.capture_adding") : t("space-entries.capture_add")}
          </Button>
        </div>
      )}

      <section>
        <h3 className="mb-1.5 px-1 text-[12px] font-medium text-ink-3">{t("space-entries.capture_list_title")}</h3>
        {captures === null && !loadError && <PanelLoading />}
        {loadError && <PanelError onRetry={() => void load()} />}
        {captures && captures.length === 0 && (
          <Empty icon="write" title={t("space-entries.capture_empty")} />
        )}
        {captures && captures.length > 0 && (
          <ul data-testid="space-capture-list" className="divide-y divide-line overflow-hidden rounded-card bg-surface shadow-card">
            {captures.map((c) => (
              <li key={c.id} data-testid="space-capture-row" className="flex min-w-0 items-start gap-3 px-4 py-3">
                <span className="mt-0.5 flex size-7 shrink-0 items-center justify-center rounded-full bg-inset text-accent-ink">
                  <Icon name={c.kind === "url" ? "link" : "write"} size={13} />
                </span>
                <div className="min-w-0 flex-1">
                  <p className="break-words text-[13px] leading-relaxed text-ink">{c.text || c.url || c.id}</p>
                  {c.sort?.title && c.sort.title !== c.text && (
                    <p className="mt-0.5 truncate text-label text-ink-3">{c.sort.title}</p>
                  )}
                  <p className="mt-1 flex flex-wrap items-center gap-x-2 gap-y-1 text-submeta text-ink-3">
                    <Tag tone={c.status === "failed" ? "red" : c.status === "filed" ? "green" : c.status === "new" ? "attention" : "neutral"}>
                      {captureStatusLabel(c.status)}
                    </Tag>
                    <span>{t("space-entries.capture_source_web")}</span>
                    {c.created_at && <span>{ago(c.created_at)}</span>}
                    {c.filed_to?.ref && <span data-testid="space-capture-filed">{t("space-entries.capture_filed_ref", { ref: c.filed_to.ref })}</span>}
                  </p>
                </div>
              </li>
            ))}
          </ul>
        )}
      </section>
    </div>
  );
}
