// "Browser" (ego lite) on a computer's page while the hub's extension ego is on (docs/plans/plan-ego-browser.md, iOS
// BrowserSection; G107): the switch that lets the assistant drive the computer's browser, and how far that is: "Install
// ego lite" when it is not there (macOS and Windows); its first-run setup as steps (open it on the computer or over the
// page's View screen, import a browser's data, finish, check again); "Ready" with what is left (its usage statistics)
// ticked or not. Linux uses a local Chromium CDP browser, so it gets setup guidance instead of install or first-run
// steps. Once its setup is done, its sign-ins (BrowserLogins) follow. The hub is asked again when the page opens, and
// every 2 s while a job runs or the setup is under way and the tab is shown. Only the latest answer for the computer
// shown now lands: one for a computer opened before, or an older one, is dropped. Copy follows the machine's OS.
import { pastHub } from "../../lib/api";
import { browserOS, browserView, browserWatching, type BrowserAction, type BrowserStep, type MachineBrowser } from "../../lib/browser";
import type { RemoteBrowserCookieProfile } from "../../lib/cookies";
import { Button, cx, EASE, Spinner } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { Switch } from "../settings/SettingsParts";
import { BrowserLogins } from "./BrowserLogins";
import { useMachineExtensionControl } from "./useMachineExtensionControl";
import { t } from "../../i18n";

/**
 * Placeholder passed by MachineDetail when a node advertises remote browser profiles but the hub omits the assistant
 * browser object (the ego extension is off). BrowserSection renders only BrowserLogins for it and never reads or
 * changes assistant browser settings.
 */
export const REMOTE_ONLY_BROWSER: MachineBrowser = { enabled: false };

export function BrowserSection({ mid, browser, online, os, remoteBrowserCookies = false, initialCookieProfile }: {
  mid: string;
  browser: MachineBrowser;
  online: boolean;
  /** Machine.os: "darwin", "linux", "windows", or anything else as unknown. Absent or blank reads as macOS (older hubs). */
  os?: string;
  remoteBrowserCookies?: boolean;
  initialCookieProfile?: RemoteBrowserCookieProfile;
}) {
  if (browser === REMOTE_ONLY_BROWSER) {
    return remoteBrowserCookies
      ? <BrowserLogins mid={mid} online={online} os={os} remoteBrowserCookies assistantAvailable={false} initialProfile={initialCookieProfile} />
      : null;
  }
  return <AssistantBrowserSection mid={mid} browser={browser} online={online} os={os} remoteBrowserCookies={remoteBrowserCookies} initialCookieProfile={initialCookieProfile} />;
}

function AssistantBrowserSection({ mid, browser, online, os, remoteBrowserCookies, initialCookieProfile }: {
  mid: string;
  browser: MachineBrowser;
  online: boolean;
  os?: string;
  remoteBrowserCookies: boolean;
  initialCookieProfile?: RemoteBrowserCookieProfile;
}) {
  const kind = (os ?? "").trim() ? browserOS(os) : "darwin";
  const { shown, enabled, saving, acting, checking, toggle, postAction, recheck } = useMachineExtensionControl({
    mid,
    resource: "browser",
    initial: browser,
    online,
    // the hub asks the computer for up to 45 s (extmgr/browser.go)
    readTimeoutMs: pastHub(45_000),
    pollEvery: (s) => (browserWatching(s, online, kind) ? 2000 : 0),
    toggleError: (on, error) =>
      on ? t("machines-browsersection.turn_on_failed", { error }) : t("machines-browsersection.turn_off_failed", { error }),
  });

  const v = browserView(shown, online, kind);
  const allowText = t(kind === "windows" ? "machines-browsersection.allow_windows" : kind === "linux" ? "machines-browsersection.allow_linux" : kind === "unknown" ? "machines-browsersection.allow_unknown" : "machines-browsersection.allow");
  const allowDetail = t(kind === "linux" ? "machines-browsersection.allow_detail_linux" : kind === "unknown" ? "machines-browsersection.allow_detail_unknown" : "machines-browsersection.allow_detail");
  const installDetail = t(kind === "darwin" ? "machines-browsersection.install_detail" : kind === "windows" ? "machines-browsersection.install_detail_windows" : "machines-browsersection.install_detail_unknown");
  const action = (title: string, what: BrowserAction, prominent = false) => (
    <Button tone={prominent ? "primary" : "secondary"} busy={acting} onClick={() => void postAction(what)}>
      {title}
    </Button>
  );
  const recheckButton = (
    <Button tone="secondary" busy={checking} onClick={() => void recheck()}>
      {t("machines-browsersection.recheck")}
    </Button>
  );

  return (
    <>
      <section data-testid="browser-section">
        <div className="mb-2.5 flex min-h-7 items-center gap-2 px-1">
          <h2 className="text-meta font-medium text-ink">{t("machines-browsersection.title")}</h2>
        </div>
        <div className="overflow-hidden rounded-card bg-surface shadow-card" style={{ animation: `fade-up 420ms ${EASE} both` }}>
          <div className="flex items-center gap-3 px-4 py-3">
            <div className="min-w-0 flex-1">
              <div className="truncate text-meta text-ink">{allowText}</div>
              <div className="mt-0.5 truncate text-submeta text-ink-3">{allowDetail}</div>
            </div>
            {saving && <Spinner />}
            <Switch on={enabled} onChange={(on) => void toggle(on)} disabled={saving || !online} label={allowText} />
          </div>
          {v.kind !== "off" && (
            <div className="flex flex-col items-start gap-2.5 border-t border-line px-4 py-3">
              {v.kind === "offline" && <Line text={t("machines-browsersection.offline")} />}
              {v.kind === "installing" && (
                <>
                  <p className="flex items-center gap-2 text-tree-row text-ink-2" role="status">
                    <Spinner />
                    {v.text}
                  </p>
                  {action(t("common.cancel"), "cancel")}
                </>
              )}
              {v.kind === "install" && (
                <>
                  <Line text={v.text} />
                  <p className="text-submeta leading-relaxed text-ink-3">{installDetail}</p>
                  {action(v.retry ? t("machines-browsersection.reinstall") : t("machines-browsersection.install"), "install", true)}
                </>
              )}
              {v.kind === "setup" && (
                <>
                  {v.running ? (
                    <p className="flex items-center gap-2 text-tree-row text-ink-2" role="status">
                      <Spinner />
                      {v.text}
                    </p>
                  ) : (
                    <Line text={v.text} />
                  )}
                  <Steps steps={v.steps} />
                  <div className="flex flex-wrap gap-2">
                    {action(t("machines-browsersection.open"), "open", true)}
                    {recheckButton}
                  </div>
                </>
              )}
              {v.kind === "unready" && (
                <>
                  <Line text={v.text} />
                  {v.hint && <p className="text-submeta leading-relaxed text-ink-3">{v.hint}</p>}
                  {recheckButton}
                </>
              )}
              {v.kind === "ready" && (
                <>
                  <Line text={v.text} ok />
                  <Steps steps={v.steps} />
                  {v.recheck && recheckButton}
                </>
              )}
            </div>
          )}
        </div>
      </section>
      {(shown.set_up || remoteBrowserCookies) && (
        <BrowserLogins
          mid={mid}
          online={online}
          os={os}
          remoteBrowserCookies={remoteBrowserCookies}
          assistantAvailable={Boolean(shown.set_up)}
          initialProfile={initialCookieProfile}
        />
      )}
    </>
  );
}

/** Numbered steps; a done one is ticked and quieter (iOS GrantGuide). */
function Steps({ steps }: { steps: BrowserStep[] }) {
  let n = 0;
  return (
    <ol className="flex flex-col gap-1.5">
      {steps.map((step) => {
        if (!step.done) n++;
        return (
          <li key={step.id} data-step={step.id} className="flex items-start gap-2 text-label leading-relaxed">
            <span
              aria-label={step.done ? t("machines-browsersection.step_done") : t("machines-browsersection.step_todo")}
              className={cx("mt-[2px] flex size-4 shrink-0 items-center justify-center rounded-full text-[10.5px] font-semibold tabular-nums", step.done ? "bg-green-tint text-green" : "bg-accent-tint text-accent-ink")}
            >
              {step.done ? <Icon name="check" size={9} stroke={2.8} /> : n}
            </span>
            <span className={cx("min-w-0 break-words", step.done ? "text-ink-3" : "text-ink-2")}>{step.text}</span>
          </li>
        );
      })}
    </ol>
  );
}

function Line({ text, ok }: { text: string; ok?: boolean }) {
  return (
    <p className="flex items-start gap-2 text-tree-row" role="status">
      <span className={cx("mt-[3px] flex size-3.5 shrink-0 items-center justify-center rounded-full", ok ? "bg-green-tint text-green" : "bg-orange-tint text-orange")}>
        <Icon name={ok ? "check" : "info"} size={9} stroke={2.8} />
      </span>
      <span className={cx("min-w-0 break-words", ok ? "text-ink" : "text-ink-2")}>{text}</span>
    </p>
  );
}
