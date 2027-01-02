// Shared masked-account text renderer for all subscription quota surfaces.
// Never places the raw email string in the DOM; replaces everything after the first 2 local-part chars
// with a fixed-length mosaic block styled purely through existing design tokens.
import { Fragment, type ReactNode } from "react";
import { t as tr } from "../i18n";
import { usageAccountMaskParts } from "../lib/usage-account-mask";

export function renderUsageAccountText(text: string, hidden: boolean): ReactNode {
  const parts = usageAccountMaskParts(text, hidden);
  if (parts.length === 1 && parts[0].kind === "text") return text;
  const hiddenLabel = tr("usage.account_hidden");
  return (
    <>
      {parts.map((part, idx) =>
        part.kind === "text" ? (
          <Fragment key={idx}>{part.text}</Fragment>
        ) : (
          <span key={idx} data-usage-masked="">
            {part.prefix && <span aria-hidden="true">{part.prefix}</span>}
            <span
              aria-hidden="true"
              data-usage-mosaic=""
              className={part.prefix ? "usage-account-mosaic ml-0.5" : "usage-account-mosaic"}
            />
            <span className="sr-only">{hiddenLabel}</span>
          </span>
        ),
      )}
    </>
  );
}

export function UsageAccountText({ text, hidden }: { text: string; hidden: boolean }) {
  return <>{renderUsageAccountText(text, hidden)}</>;
}
