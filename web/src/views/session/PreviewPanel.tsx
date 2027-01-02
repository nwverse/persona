// The dev server preview panel (docs/web/preview.md, #150): a session's dev server as the headless browser on its computer
// draws it, beside the chat. Pick a server (the project's .claude/launch.json, the ports the session's agents serve,
// another port), use the page (pointer, wheel, keys, the address bar, back / forward / reload, desktop or phone size),
// take a screenshot into the message box, or pick an element and comment on it for the agent. Logic in lib/preview.ts.
import { useCallback, useEffect, useLayoutEffect, useMemo, useReducer, useRef, useState } from "react";
import { api, ApiError, enc, errorText, isAbort } from "../../lib/api";
import { signSocketURL } from "../../lib/url-sign";
import { readElementBounds, sameBounds, type PaneBounds } from "../../lib/comment-marks";
import { addCodeComment, commentKey } from "../../lib/comment-target";
import { sendDraft } from "../../lib/drafts";
import {
  addressOf, buttonName, canvasFit, commandLine, DIRECT_IFRAME_SANDBOX, DIRECT_LOAD_TIMEOUT_MS, directOriginURL, editCommand,
  elementQuote, frameImageMime, frameLogicalSize, initialPreviewMode, keyMessage, LAUNCH_EXAMPLE, modsOf, normalizeSelectOpen,
  parseBinary, parseDirectNav, parsePreviewGrant, parseUnreachableMessage, PHONE_SIZE, PREVIEW_ORIGIN_FEATURE,
  PREVIEW_RESIZE_DEBOUNCE_MS, previewOptions, previewPortKey, previewProblems, previewSocketURL, previewURLOrigin,
  previewViewportSize, remotePreviewSocketURL, safeExternal, samePreviewSize, toPage, type PickedElement, type PreviewGrant,
  type PreviewMessage, type PreviewMode, type PreviewOption, type PreviewSelectState, type PreviewServers, type PreviewSize,
} from "../../lib/preview";
import { browserSigninsPath, type RemoteBrowserCookieProfile } from "../../lib/cookies";
import { classifyLinkURL } from "../../lib/link-routing-engine";
import { sessionCan } from "../../lib/format";
import { hasFinePointer, NARROW, useMedia } from "../../lib/viewport";
import { keepPreview, keptPreview } from "../../lib/panel-memory";
import { navigate } from "../../lib/router";
import { hubHas, useStore } from "../../lib/store";
import { usePublicUIPlacements } from "../../lib/ui-placements-client";
import { Button, cx, Dialog, IconButton, Menu, Spinner, toast, useMenu } from "../../ui/atoms";
import type { MenuItem } from "../../ui/menu-model";
import { Icon } from "../../ui/icons";
import { SelectListbox } from "../../ui/SelectListbox";
import { hasKey, t } from "../../i18n";
import { PanelHeader } from "../../ui/PanelHeader";
import { FILE_PREVIEW_PORT, FILE_PREVIEW_SIGNINS, projectFilePreviewToolbar, type ProjectedFilePreviewToolbar } from "./files/file-preview-toolbar-placements";
import { Empty } from "./files/parts";
import { LineBox } from "./files/LineComment";
import { RemotePrivateConfirm } from "./RemotePrivateConfirm";
import { initialPreviewRemotePrivateState, reducePreviewRemotePrivateState, type RemotePrivateNeed } from "../../lib/preview-remote-state";
import {
  nodePreviewWebRTCAdvertised, PreviewRTCClient, RTC_CONNECT_TIMEOUT_MS, rtcSignalPath,
  type RTCFallbackReason, type RTCSignal, type RTCState,
} from "../../lib/preview-rtc";
import {
  handoffIdentityKey, machineSupportsOpenURL, parseBlockedHandoffMessage, parsePageHandoffMessage,
  safeHandoffHTTPURL, type PreviewHandoffReason,
} from "../../lib/preview-handoff";
import { PreviewHandoffControl } from "./PreviewHandoffControl";

const RECOVERY_PROBE_MS = 4000;
// Phone preview frame shape shared by the direct iframe, canvas and video surfaces.
const PHONE_FRAME_CLASS = "rounded-[18px] shadow-overlay";

/** The server last shown for a session, so the panel opens on it again (lib/panel-memory.ts, kept in this browser). */
function remembered(mid: string, sid: string): { port: number; path: string } | null {
  return keptPreview(mid, sid);
}

function remember(mid: string, sid: string, port: number, path: string) {
  keepPreview(mid, sid, { port, path });
}

type Phase =
  | { kind: "loading" }
  | { kind: "old" }
  | { kind: "failed"; error: string }
  | { kind: "choose" }
  | { kind: "starting"; option: PreviewOption; terminal?: string; since: number }
  | { kind: "live"; port: number; path: string; name: string };

export interface PreviewPanelProps {
  mid: string;
  sid: string;
  cwd: string;
  port?: number;
  path?: string;
  /** Remote URL browser mode (docs/web/preview.md "Remote URL browser"); mutually exclusive with port/path. */
  url?: string;
  allowPrivateNetwork?: boolean;
  /** For a remote browser opened from another machine, the machine/session whose chat takes element comments. */
  sourceMid?: string;
  sourceSid?: string;
  onClose: () => void;
}

export function PreviewPanel({ mid, sid, cwd, port, path, url, allowPrivateNetwork, sourceMid, sourceSid, onClose }: PreviewPanelProps) {
  const remoteMode = Boolean(url);
  const remoteURL = url ?? "";
  const remoteClassification = remoteMode ? classifyLinkURL(remoteURL) : null;
  const remoteOrigin = remoteMode ? previewURLOrigin(remoteURL) : null;
  const remoteBlocked = remoteMode && (remoteClassification === "metadata" || remoteClassification === "invalid");
  // One private-network confirmation flow for the whole remote URL preview: the initial literal gate, a private
  // navigation the node blocked, and a private policy error on the live stream all become one request rendered by
  // the single confirmation bar below. The pure reducer keeps stale confirm callbacks and pending navigation sound.
  const [remoteState, dispatchRemoteState] = useReducer(
    reducePreviewRemotePrivateState,
    { remoteMode, classification: remoteClassification, allowPrivateNetwork },
    initialPreviewRemotePrivateState,
  );
  const remotePrivateAllowed = remoteState.allowed;
  const remoteConfirm = remoteState.confirm;
  const remotePendingNav = remoteState.pendingNav;
  const remoteNeedConfirm = remoteMode && remoteClassification === "private" && !remotePrivateAllowed;
  const remoteReady = remoteMode && !remoteBlocked && !remoteNeedConfirm;
  const remoteTitle = remoteOrigin ? remoteOrigin.replace(/^https?:\/\//, "") : t("preview.remote_title");
  const remoteBlockedText = remoteClassification === "metadata" ? t("preview.blocked_metadata") : t("preview.blocked_invalid");
  const session = useStore((s) => (s.sessions[mid] ?? []).find((x) => x.session_id === sid));
  const machine = useStore((s) => s.machines.find((m) => m.id === mid));
  const hasPreviewOrigin = useStore((s) => hubHas(s.features, PREVIEW_ORIGIN_FEATURE));
  const machineName = machine?.name || mid;
  const webrtcHint = nodePreviewWebRTCAdvertised(machine);
  const supportsOpenURL = machineSupportsOpenURL(machine);
  const hostnames = useMemo(() => (machine?.hostname ? [machine.hostname] : []), [machine?.hostname]);
  const ports = session?.ports;
  // A server runs in a new tab of the session's terminal workspace; a runtime engine's session (Paseo's) names a workspace with none.
  const startable = Boolean(session?.workspace_id) && sessionCan(session, "terminal");
  const [servers, setServers] = useState<PreviewServers | null>(null);
  const [phase, setPhase] = useState<Phase>(() =>
    remoteReady
      ? { kind: "live", port: 0, path: "/", name: remoteTitle }
      : remoteMode
        ? { kind: "failed", error: remoteBlocked ? remoteBlockedText : t("preview.private_confirm_title") }
        : { kind: "loading" },
  );
  const [confirm, setConfirm] = useState<PreviewOption | null>(null);
  const [starting, setStarting] = useState(false);
  const [other, setOther] = useState(false);
  // Remembers automatic fallback and explicit mode choices per (machine, port) within this panel session.
  const [fallbackPorts, setFallbackPorts] = useState<Record<string, boolean>>({});
  const [manualModes, setManualModes] = useState<Record<string, PreviewMode>>({});
  const options = useMemo(() => previewOptions(servers, ports ?? []), [servers, ports]);
  const menu = useMenu();
  const closeMenu = useRef(menu.close);
  closeMenu.current = menu.close;
  const portsRef = useRef(ports);
  portsRef.current = ports;
  const scopeGen = useRef(0);
  const loadSeq = useRef(0);
  const loadAbort = useRef<AbortController | null>(null);

  // `current` says whether the caller still wants the reply: one that comes back after the panel moved on changes nothing.
  const load = useCallback(async (current: () => boolean = () => true) => {
    const seq = ++loadSeq.current;
    const active = () => seq === loadSeq.current && current();
    loadAbort.current?.abort();
    const ac = new AbortController();
    loadAbort.current = ac;
    try {
      const res = await api<PreviewServers>(`/machines/${enc(mid)}/preview/servers?cwd=${enc(cwd)}`, { signal: ac.signal });
      if (!active()) return null;
      setServers(res);
      return res;
    } catch (e) {
      if (!active() || isAbort(e)) return null;
      if (e instanceof ApiError && e.code === "node_outdated") setPhase({ kind: "old" });
      else setPhase({ kind: "failed", error: errorText(e) });
      return null;
    } finally {
      if (loadAbort.current === ac) loadAbort.current = null;
    }
  }, [mid, cwd]);

  const show = useCallback(
    (o: { port: number; path: string; name: string }) => {
      remember(mid, sid, o.port, o.path);
      setPhase({ kind: "live", ...o });
    },
    [mid, sid],
  );

  // first: the servers, then the one asked for (a link), the one shown last time, or the first running one
  useEffect(() => {
    if (remoteMode) return;
    let gone = false;
    setServers(null);
    setPhase({ kind: "loading" });
    setConfirm(null);
    setStarting(false);
    setOther(false);
    closeMenu.current();
    void load(() => !gone).then((res) => {
      if (gone || !res) return;
      const opts = previewOptions(res, portsRef.current ?? []);
      // a server kept from before that no longer runs gives way to the first one that does (#25359); one a link asks
      // for is tried even when the list does not have it
      const want = port ? { port, path: path ?? "/" } : remembered(mid, sid);
      const pick = want ? opts.find((o) => o.port === want.port) : undefined;
      const first = opts.find((o) => o.listening);
      if (want && (pick?.listening ?? Boolean(port))) show({ port: want.port, path: want.path, name: pick?.name ?? `:${want.port}` });
      else if (first && !(port && pick)) show({ port: first.port, path: first.path, name: first.name });
      else setPhase({ kind: "choose" });
    });
    return () => {
      gone = true;
      scopeGen.current++;
      loadSeq.current++;
      loadAbort.current?.abort();
      loadAbort.current = null;
    };
    // the session's ports change as it runs: only the first look picks
  }, [load, mid, sid, port, path, show, remoteMode]);

  // If session.ports already reports the started server's port, open it immediately instead of waiting for the next poll.
  useEffect(() => {
    if (phase.kind !== "starting") return;
    const o = phase.option;
    if ((ports ?? []).some((p) => p.port === o.port)) {
      show({ port: o.port, path: o.path, name: o.name });
    }
  }, [phase, ports, show]);

  // waiting for a started server: its port, every 1.5 s, for 90 s. One read at a time and none while the tab is hidden;
  // a reply that comes back after Cancel (or any other phase) is dropped, so it can't open the page or fail the panel.
  useEffect(() => {
    if (phase.kind !== "starting") return;
    const o = phase.option;
    let stopped = false;
    let reading = false;
    const timer = setInterval(async () => {
      if (reading || document.visibilityState === "hidden") return;
      reading = true;
      const res = await load(() => !stopped);
      reading = false;
      // no reply: load already moved the panel to failed or old
      if (stopped || !res) return;
      const now = previewOptions(res, portsRef.current ?? []).find((x) => x.port === o.port);
      if (now?.listening) show({ port: o.port, path: o.path, name: o.name });
      else if (Date.now() - phase.since > 90_000) {
        toast(t("preview.start_slow", { name: o.name, port: o.port }), "error");
        setPhase({ kind: "choose" });
      }
    }, 1500);
    return () => {
      stopped = true;
      clearInterval(timer);
      if (reading) loadAbort.current?.abort();
    };
  }, [phase, load, show]);

  const start = async (o: PreviewOption) => {
    if (!startable || !session) return;
    const gen = scopeGen.current;
    setStarting(true);
    try {
      const res = await api<{ pane: string; terminal: string; port: number }>(`/machines/${enc(mid)}/preview/start`, {
        method: "POST",
        json: { cwd, name: o.name, workspace: session.workspace_id, kind: session.space_kind || session.host || "" },
      });
      if (scopeGen.current !== gen) return;
      setConfirm(null);
      setPhase({ kind: "starting", option: o, terminal: res.terminal, since: Date.now() });
    } catch (e) {
      if (scopeGen.current !== gen) return;
      toast(t("preview.start_failed", { name: o.name, error: errorText(e) }), "error");
    } finally {
      if (scopeGen.current === gen) setStarting(false);
    }
  };

  const publicPlacements = usePublicUIPlacements();
  const narrow = useMedia(NARROW);
  const previewPlacement = useMemo(
    () => projectFilePreviewToolbar(publicPlacements, narrow ? "compact" : "regular"),
    [publicPlacements, narrow],
  );
  const previewPortVis = previewPlacement.previewPort;
  const live = phase.kind === "live" ? phase : null;
  const signinsMore = remoteMode && machine?.remote_browser_cookies === true && previewPlacement.showPreviewSigninsMore;
  const items: MenuItem[] = remoteMode ? [] : [
    ...options.map((o) => ({
      key: o.key,
      label: o.name,
      hint: `:${o.port}`,
      detail: o.listening ? o.title && o.title !== o.name ? o.title : undefined : t("preview.not_running"),
      icon: "web" as const,
      checked: phase.kind === "live" && phase.port === o.port,
      radio: true,
      onSelect: () => (o.listening ? show({ port: o.port, path: o.path, name: o.name }) : o.command ? setConfirm(o) : undefined),
    })),
    // opens custom localhost port dialog from servers menu
    { key: "other", label: t("preview.other_port"), icon: "plus", divider: options.length > 0, onSelect: () => setOther(true) },
  ];
  if (remoteMode && machine?.remote_browser_cookies === true && previewPlacement.showPreviewSigninsMore) {
    // projected core/files.preview-signins overflow menu row
    items.push({
      key: "preview-signins",
      placementId: FILE_PREVIEW_SIGNINS,
      label: t("machines-browserlogins.title"),
      icon: "lock" as const,
      onSelect: () => {
        onClose();
        navigate(browserSigninsPath(mid, remotePrivateAllowed ? "remote_private_allowed" : "remote_strict"));
      },
    });
  }
  const livePortKey = live ? previewPortKey(mid, live.port) : "";
  const liveMode: PreviewMode = live
    ? initialPreviewMode({
        hasPreviewOrigin,
        rememberedFallback: Boolean(fallbackPorts[livePortKey]),
        manualChoice: manualModes[livePortKey],
      })
    : "stream";
  const rememberFallback = useCallback((portKey: string) => {
    setFallbackPorts((prev) => (prev[portKey] ? prev : { ...prev, [portKey]: true }));
    setManualModes((prev) => {
      if (!(portKey in prev)) return prev;
      const next = { ...prev };
      delete next[portKey];
      return next;
    });
  }, []);
  const fallbackForLivePort = useCallback(() => rememberFallback(livePortKey), [livePortKey, rememberFallback]);
  const selectMode = useCallback((portKey: string, nextMode: PreviewMode) => {
    if (nextMode === "direct") {
      setFallbackPorts((prev) => {
        if (!prev[portKey]) return prev;
        const next = { ...prev };
        delete next[portKey];
        return next;
      });
    }
    setManualModes((prev) => (prev[portKey] === nextMode ? prev : { ...prev, [portKey]: nextMode }));
  }, []);
  const requestRemotePrivate = useCallback((request: RemotePrivateNeed) => {
    dispatchRemoteState({ type: "request", request });
  }, []);
  const clearRemotePendingNav = useCallback(() => dispatchRemoteState({ type: "deliverPendingNav" }), []);
  const dismissRemotePrivate = () => dispatchRemoteState({ type: "dismiss" });
  const confirmRemotePrivate = () => {
    const request = remoteConfirm;
    if (!request) return;
    if (request.kind === "initial") {
      setPhase({ kind: "live", port: 0, path: "/", name: remoteTitle });
    }
    dispatchRemoteState({ type: "confirm" });
  };
  const title = live ? (remoteMode ? remoteTitle : live.name) : t("preview.title");
  const subtitle = live ? (remoteMode ? `${machineName} · ${remoteOrigin ?? remoteURL}` : `${machineName} · localhost:${live.port}`) : machineName;

  return (
    <div className="flex min-h-0 flex-1 flex-col" data-preview-panel>
      <PanelHeader
        icon="web"
        title={title}
        subtitle={subtitle}
        onClose={onClose}
        actions={
          <>
            {remoteMode && machine?.remote_browser_cookies === true && previewPlacement.showPreviewSignins && (
              <PreviewBrowserSignins
                data-ui-placement={FILE_PREVIEW_SIGNINS}
                projected={previewPlacement}
                mid={mid}
                profile={remotePrivateAllowed ? "remote_private_allowed" : "remote_strict"}
                onClose={onClose}
              />
            )}
            {remoteMode && machine?.remote_browser_cookies === true && previewPlacement.showPreviewSigninsMore
              && !((options.length > 0 || live) && previewPortVis === "more") && (
              <span data-ui-placement={FILE_PREVIEW_SIGNINS} className="inline-flex shrink-0 items-center">
                {/* projected core/files.preview-signins overflow trigger */}
                <IconButton data-ui-placement={FILE_PREVIEW_SIGNINS} icon="more" label={t("preview.more")} onClick={menu.open} active={Boolean(menu.anchor)} />
              </span>
            )}
            {(options.length > 0 || live) && previewPortVis !== "hidden" && (
              previewPortVis === "more" ? (
                <span data-ui-placement={FILE_PREVIEW_PORT} className="inline-flex shrink-0 items-center">
                  {/* projected core/files.preview-port overflow trigger */}
                  <IconButton icon="more" label={t("preview.servers")} onClick={menu.open} active={Boolean(menu.anchor)} disabled={remoteMode && !signinsMore} />
                </span>
              ) : (
                // projected core/files.preview-port switcher
                <button
                  type="button"
                  data-ui-placement={FILE_PREVIEW_PORT}
                  onClick={menu.open}
                  disabled={remoteMode}
                  aria-haspopup="menu"
                  className="flex h-7 shrink-0 items-center gap-1 rounded-[8px] px-2 text-label font-medium whitespace-nowrap text-ink-2 transition-colors hover:bg-hover hover:text-ink"
                >
                  {t("preview.servers")}
                  <Icon name="chevron" size={12} />
                </button>
              )
            )}
          </>
        }
      />
      {menu.anchor && (
        // port selection dropdown menu for core/files.preview-port
        <Menu items={items} anchor={menu.anchor} onClose={menu.close} align="right" width={260} header={t("preview.servers_header")} />
      )}
      {remoteConfirm && (
        <div className="flex shrink-0 items-center gap-2 border-b border-line bg-surface px-3 py-2 text-tree-row text-ink-2" data-preview-remote-confirm={remoteConfirm.kind}>
          <Icon name="warning" size={13} className="shrink-0 text-orange" />
          <span className="line-clamp-2 min-w-0 flex-1 [overflow-wrap:anywhere]">
            {remoteConfirm.kind === "initial"
              ? t("preview.private_confirm_detail", { host: remoteOrigin ?? remoteURL, machine: machineName })
              : t("preview.blocked_private")}
          </span>
          {/* the one explicit one-shot private-network confirmation for the remote URL preview */}
          <RemotePrivateConfirm
            secondary={remoteConfirm.kind !== "initial"}
            onConfirm={confirmRemotePrivate}
            onDismiss={remoteConfirm.kind !== "initial" ? dismissRemotePrivate : undefined}
          />
        </div>
      )}
      {live ? (
        <PreviewView
          key={`${mid}:${sid}:${live.port}:${remoteMode ? remoteURL : ""}`}
          mid={mid}
          sid={sid}
          cwd={cwd}
          port={live.port}
          path={live.path}
          machineName={machineName}
          hostnames={hostnames}
          canDirect={hasPreviewOrigin && !remoteMode}
          mode={liveMode}
          initialNotice={liveMode === "stream" && fallbackPorts[livePortKey] ? "direct_fallback" : null}
          remoteURL={remoteMode ? remoteURL : undefined}
          allowPrivate={remotePrivateAllowed}
          remotePendingNav={remotePendingNav}
          sourceMid={sourceMid}
          sourceSid={sourceSid}
          webrtcHint={webrtcHint}
          supportsOpenURL={supportsOpenURL}
          onRemotePrivateRequired={requestRemotePrivate}
          onRemotePendingNavSent={clearRemotePendingNav}
          onPath={(p) => remember(mid, sid, live.port, p)}
          onNavigatePort={(nextPort, nextPath) => {
            const pick = options.find((o) => o.port === nextPort);
            show({ port: nextPort, path: nextPath, name: pick?.name ?? `:${nextPort}` });
          }}
          onFallback={fallbackForLivePort}
          onSelectMode={(nextMode) => selectMode(livePortKey, nextMode)}
          onGone={() => {
            void load();
            setPhase({ kind: "choose" });
          }}
        />
      ) : phase.kind === "loading" ? (
        <div className="flex flex-1 items-center justify-center gap-2 text-tree-row text-ink-3">
          <Spinner />
          {t("preview.loading")}
        </div>
      ) : phase.kind === "old" ? (
        <Empty icon="info" title={t("preview.old_title")} detail={<Words>{t("preview.old_detail", { machine: machineName })}</Words>} />
      ) : phase.kind === "failed" ? (
        <Empty
          icon="info"
          title={remoteMode ? (remoteBlocked ? remoteBlockedText : t("preview.private_confirm_title")) : t("preview.load_failed")}
          detail={
            remoteMode
              ? remoteBlocked
                ? remoteOrigin ? t("preview.remote_blocked_detail", { origin: remoteOrigin }) : t("preview.blocked_invalid")
                : undefined
              : phase.error
          }
          action={
            remoteMode ? undefined : (
              // retries loading preview server list
              <Button
                icon="retry"
                onClick={() => {
                  const gen = scopeGen.current;
                  setPhase({ kind: "loading" });
                  void load(() => scopeGen.current === gen).then((r) => r && scopeGen.current === gen && setPhase({ kind: "choose" }));
                }}
              >
                {t("preview.retry")}
              </Button>
            )
          }
        />
      ) : phase.kind === "starting" ? (
        <Empty
          icon="play"
          title={t("preview.starting", { name: phase.option.name })}
          detail={<Words>{t("preview.starting_detail", { port: phase.option.port })}</Words>}
          action={
            <div className="flex items-center gap-2">
              <Spinner />
              {phase.terminal && (
                <Button tone="quiet" icon="terminal" onClick={() => navigate({ name: "terminal", mid, id: phase.terminal })}>
                  {t("preview.show_terminal")}
                </Button>
              )}
              {/* cancels waiting for dev server startup */}
              <Button tone="quiet" onClick={() => setPhase({ kind: "choose" })}>
                {t("preview.cancel")}
              </Button>
            </div>
          }
        />
      ) : (
        <Choose servers={servers} options={options} canStart={startable} onShow={show} onStart={setConfirm} onOther={() => setOther(true)} />
      )}
      <Dialog
        open={Boolean(confirm)}
        onClose={() => setConfirm(null)}
        title={confirm ? t("preview.start_title", { name: confirm.name }) : ""}
        footer={
          <>
            {/* dialog cancel action */}
            <Button tone="quiet" onClick={() => setConfirm(null)}>
              {t("preview.cancel")}
            </Button>
            {/* dialog confirm dev server start */}
            <Button tone="accent" icon="play" busy={starting} onClick={() => confirm && void start(confirm)}>
              {t("preview.start")}
            </Button>
          </>
        }
      >
        {confirm && (
          <div className="flex flex-col gap-3 text-meta leading-relaxed text-ink-2">
            <p>{t("preview.start_explain", { machine: machineName })}</p>
            <pre className="overflow-x-auto rounded-[8px] bg-inset px-3 py-2 font-mono text-label whitespace-pre-wrap text-ink shadow-hairline [overflow-wrap:anywhere]" data-preview-command>
              {commandLine(confirm)}
            </pre>
            {confirm.cwd && <p className="text-label text-ink-3">{t("preview.start_in", { cwd: confirm.cwd })}</p>}
          </div>
        )}
      </Dialog>
      <OtherPort open={other} onClose={() => setOther(false)} onOpen={(p) => show({ port: p, path: "/", name: `:${p}` })} />
    </div>
  );
}

/** Text in an empty state that breaks between words (the state's own breaks anywhere, for paths). */
function Words({ children }: { children: React.ReactNode }) {
  return <span className="break-normal">{children}</span>;
}

/** No server shown: the ones there are (Start for those not running), or how to add some. */
function Choose({ servers, options, canStart, onShow, onStart, onOther }: {
  servers: PreviewServers | null;
  options: PreviewOption[];
  canStart: boolean;
  onShow: (o: { port: number; path: string; name: string }) => void;
  onStart: (o: PreviewOption) => void;
  onOther: () => void;
}) {
  const problems = previewProblems(servers);
  if (!options.length) {
    return (
      <div className="flex min-h-0 flex-1 flex-col overflow-y-auto">
        <Empty
          icon="web"
          title={servers?.error ? t("preview.file_error") : t("preview.empty_title")}
          detail={servers?.error ?? <Words>{t("preview.empty_detail")}</Words>}
          action={
            <div className="flex flex-col items-center gap-3">
              {!servers?.error && (
                <pre className="max-w-80 rounded-[8px] bg-inset px-3 py-2 text-left font-mono text-submeta leading-[1.5] text-ink-2 shadow-hairline">{LAUNCH_EXAMPLE}</pre>
              )}
              <div className="flex items-center gap-2">
                {!servers?.error && (
                  // copies launch.json setup example in empty state
                  <Button icon="copy" onClick={() => void navigator.clipboard?.writeText(LAUNCH_EXAMPLE).then(() => toast(t("preview.copied_example"), "ok"))}>
                    {t("preview.copy_example")}
                  </Button>
                )}
                {/* opens manual port entry from empty state */}
                <Button tone="quiet" onClick={onOther}>
                  {t("preview.other_port")}
                </Button>
              </div>
            </div>
          }
        />
        <Problems problems={problems} />
      </div>
    );
  }
  return (
    <div className="flex min-h-0 flex-1 flex-col overflow-y-auto px-3 pt-3 pb-6" style={{ animation: "fade-in 160ms ease-out both" }}>
      <div className="px-1 pb-2 text-label font-medium text-ink-3">{t("preview.choose")}</div>
      <div className="flex flex-col overflow-hidden rounded-[12px] bg-surface shadow-hairline">
        {options.map((o, i) => (
          <div key={o.key} className={cx("flex min-w-0 items-center gap-3 px-3 py-2.5", i > 0 && "border-t border-line")} data-preview-server={o.name}>
            <span className={cx("size-2 shrink-0 rounded-full", o.listening ? "bg-green" : "bg-ink-3/40")} aria-hidden />
            <div className="min-w-0 flex-1">
              <div className="truncate text-meta font-medium text-ink">
                {o.name} <span className="font-normal text-ink-3">:{o.port}</span>
              </div>
              <div className="truncate font-mono text-submeta text-ink-3">
                {o.listening ? o.title || t("preview.running") : o.command ? commandLine(o) : t("preview.not_running")}
              </div>
            </div>
            {o.listening ? (
              <Button onClick={() => onShow(o)}>{t("preview.open")}</Button>
            ) : o.command && canStart ? (
              // The parent asks for confirmation before starting the server.
              <Button icon="play" onClick={() => onStart(o)}>
                {t("preview.start_short")}
              </Button>
            ) : null}
          </div>
        ))}
      </div>
      {/* opens manual port entry from chooser list */}
      <button type="button" onClick={onOther} className="mt-2 self-start rounded-[8px] px-2 py-1.5 text-tree-row font-medium whitespace-nowrap text-accent-ink transition-colors hover:bg-hover">
        {t("preview.other_port")}
      </button>
      <Problems problems={problems} className="" />
    </div>
  );
}

function Problems({ problems, className = "mx-4" }: { problems: ReturnType<typeof previewProblems>; className?: string }) {
  if (!problems.length) return null;
  return (
    <div className={cx(className, "mt-3 flex flex-col gap-1 rounded-[10px] bg-inset px-3 py-2 text-label text-ink-3 shadow-hairline")} data-preview-problems>
      <div className="font-medium text-ink-2">{t("preview.problems")}</div>
      {problems.map((p, i) => (
        <div key={i} className="truncate">
          {p.name || t("preview.unnamed")}: {hasKey(`preview.problem_${p.problem}`) ? t(`preview.problem_${p.problem}`) : p.problem}
        </div>
      ))}
    </div>
  );
}

/** Another port of that computer, typed in. */
function OtherPort({ open, onClose, onOpen }: { open: boolean; onClose: () => void; onOpen: (port: number) => void }) {
  const [value, setValue] = useState("");
  const n = Number(value);
  const ok = Number.isInteger(n) && n > 0 && n < 65536;
  const submit = () => {
    if (!ok) return;
    onClose();
    setValue("");
    onOpen(n);
  };
  return (
    <Dialog
      open={open}
      onClose={onClose}
      title={t("preview.other_title")}
      width={360}
      footer={
        <>
          {/* dialog cancel action */}
          <Button tone="quiet" onClick={onClose}>
            {t("preview.cancel")}
          </Button>
          {/* dialog open port confirmation */}
          <Button tone="accent" disabled={!ok} onClick={submit}>
            {t("preview.open")}
          </Button>
        </>
      }
    >
      <label className="flex items-center gap-2 text-meta text-ink-2">
        <span className="font-mono text-ink-3">localhost:</span>
        <input
          autoFocus
          inputMode="numeric"
          value={value}
          onChange={(e) => setValue(e.target.value.replace(/\D/g, "").slice(0, 5))}
          onKeyDown={(e) => e.key === "Enter" && submit()}
          aria-label={t("preview.other_label")}
          placeholder="3000"
          className="h-9 w-28 rounded-[8px] bg-field px-2.5 font-mono text-meta text-ink outline-none placeholder:text-ink-3 focus:shadow-[0_0_0_1.5px_var(--accent)]"
        />
      </label>
    </Dialog>
  );
}

// ── the page ──────────────────────────────────────────

type ModeNoticeCode = "direct_fallback" | "switched_for_pick" | "switched_for_shot";
type PendingAction = { kind: "pick" } | { kind: "shot"; full: boolean };

type Bar =
  | {
      kind: "blocked";
      code: string;
      error: string;
      url?: string;
      host?: string;
      handoff_eligible?: boolean;
      handoff_reason?: PreviewHandoffReason;
      handoff_url?: string;
      handoff_host?: string;
    }
  | { kind: "handoff"; reason: "app_link" | "sso_device_binding"; url: string; host: string }
  | { kind: "external"; url: string }
  | { kind: "failed"; url: string; error: string }
  | { kind: "crashed" }
  | { kind: "notice"; code: string }
  | { kind: "mode_notice"; code: ModeNoticeCode }
  | { kind: "dialog"; dialog: Extract<PreviewMessage, { t: "dialog" }> };

type Conn = { kind: "connecting" } | { kind: "open" } | { kind: "lost"; tries: number } | { kind: "error"; code: string; error: string } | { kind: "closed" };

/** One server shown: isolated-origin direct iframe (when available) or headless-browser stream, with toolbar and fallback. */
function PreviewView({ mid, sid, cwd, port, path, machineName, hostnames, canDirect, mode, initialNotice, onPath, onNavigatePort, onFallback, onSelectMode, onGone, remoteURL, allowPrivate, remotePendingNav, sourceMid, sourceSid, webrtcHint, supportsOpenURL, onRemotePrivateRequired, onRemotePendingNavSent }: {
  mid: string;
  sid: string;
  cwd: string;
  port: number;
  path: string;
  machineName: string;
  hostnames: readonly string[];
  canDirect: boolean;
  mode: PreviewMode;
  initialNotice: ModeNoticeCode | null;
  onPath: (path: string) => void;
  onNavigatePort: (port: number, path: string) => void;
  onFallback: () => void;
  onSelectMode: (mode: PreviewMode) => void;
  onGone: () => void;
  remoteURL?: string;
  allowPrivate: boolean;
  remotePendingNav: string | null;
  sourceMid?: string;
  sourceSid?: string;
  webrtcHint: boolean;
  supportsOpenURL: boolean;
  onRemotePrivateRequired: (request: RemotePrivateNeed) => void;
  onRemotePendingNavSent: () => void;
}) {
  const remote = remoteURL !== undefined;
  const pendingNavRef = useRef<string | null>(null);
  const pendingRemoteNavRef = useRef<string | null>(remotePendingNav);
  pendingRemoteNavRef.current = remotePendingNav;
  const [temporaryAction, setTemporaryAction] = useState<PendingAction["kind"] | null>(null);
  const direct = !remote && mode === "direct" && temporaryAction === null;
  const box = useRef<HTMLDivElement>(null);
  const canvas = useRef<HTMLCanvasElement>(null);
  const iframeRef = useRef<HTMLIFrameElement>(null);
  const keys = useRef<HTMLTextAreaElement>(null);
  const addressField = useRef<HTMLInputElement>(null);
  const sock = useRef<WebSocket | null>(null);
  const [conn, setConn] = useState<Conn>({ kind: "connecting" });
  const [page, setPage] = useState({ url: "", title: "", loading: true, back: false, forward: false });
  const [address, setAddress] = useState(remote ? remoteURL! : path);
  const [editing, setEditing] = useState(false);
  const [phone, setPhone] = useState(() => keptPreview(mid, sid)?.phone === true);
  const [picking, setPicking] = useState(false);
  const [picked, setPicked] = useState<PickedElement | null>(null);
  const [bar, setBar] = useState<Bar | null>(() => (initialNotice ? { kind: "mode_notice", code: initialNotice } : null));
  const dismissedHandoffRef = useRef<string | null>(null);
  useEffect(() => {
    dismissedHandoffRef.current = null;
  }, [mid, sid, remoteURL]);
  const [area, setArea] = useState<{ w: number; h: number } | null>(null);
  const [drawn, setDrawn] = useState(false);
  const [selectOpen, setSelectOpen] = useState<PreviewSelectState | null>(null);
  const selectOpenRef = useRef<PreviewSelectState | null>(null);
  const selectPopupRef = useRef<HTMLDivElement>(null);
  const suppressedPointer = useRef<number | null>(null);
  const swallowKeyUp = useRef(new Set<string>());
  const lastDrawnSeq = useRef(0);
  const pageSize = useRef({ w: 1, h: 1 });
  const at = useRef(remote ? remoteURL! : path);
  const shots = useRef(new Set<number>());
  const shotSeq = useRef(0);
  const [reconnect, setReconnect] = useState(0);
  const [grant, setGrant] = useState<PreviewGrant | null>(null);
  const [iframeSrc, setIframeSrc] = useState<string | null>(null);
  const [iframeKey, setIframeKey] = useState(0);
  const [iframeLoaded, setIframeLoaded] = useState(false);
  const [grantSeq, setGrantSeq] = useState(0);
  const [loadGen, setLoadGen] = useState(0);
  const authRetriesRef = useRef(0);
  const pendingActionRef = useRef<PendingAction | null>(null);
  const commentOwnerMid = sourceMid ?? mid;
  const commentOwnerSid = sourceSid ?? sid;
  const key = commentKey(commentOwnerMid, commentOwnerSid);
  const [previewBounds, setPreviewBounds] = useState<PaneBounds | null>(null);
  const [rtcSession, setRtcSession] = useState<{ session: string; tab: string } | null>(null);
  const [rtcState, setRtcState] = useState<{ state: RTCState; fallback: RTCFallbackReason | "" }>({ state: "idle", fallback: "" });
  const [videoStream, setVideoStream] = useState<MediaStream | null>(null);
  const [videoReady, setVideoReady] = useState(false);
  const rtc = useRef<PreviewRTCClient | null>(null);
  const videoRef = useRef<HTMLVideoElement>(null);

  useEffect(() => {
    if (!picked || !key) return;
    const sync = () => {
      const next = readElementBounds(box.current);
      setPreviewBounds((prev) => (sameBounds(prev, next) ? prev : next));
    };
    sync();
    const el = box.current;
    const ro = el && typeof ResizeObserver !== "undefined" ? new ResizeObserver(sync) : null;
    if (ro && el) ro.observe(el);
    window.addEventListener("resize", sync);
    return () => {
      ro?.disconnect();
      window.removeEventListener("resize", sync);
    };
  }, [picked, key]);

  // A pick or screenshot borrows the stream without changing the server's preferred view.
  const returnToDirect = () => {
    if (!temporaryAction) return;
    pendingActionRef.current = null;
    shots.current.clear();
    authRetriesRef.current = 0;
    setPicking(false);
    setPicked(null);
    setBar(null);
    setTemporaryAction(null);
  };

  const triggerFallback = useCallback(() => {
    setBar({ kind: "mode_notice", code: "direct_fallback" });
    onFallback();
  }, [onFallback]);

  const send = useCallback((m: Record<string, unknown>) => {
    if (rtc.current?.sendEvent(m)) return;
    const s = sock.current;
    if (s?.readyState === WebSocket.OPEN) s.send(JSON.stringify(m));
  }, []);

  // The keys field is a real editable: focusing it raises a phone's keyboard, which shrinks the panel and so the page.
  // On a touch screen only a tap that lands on the page focuses it (onPointerUp); a scroll, a pick or Go does not.
  const focusKeys = useCallback(() => keys.current?.focus({ preventScroll: true }), []);

  const dismissSelect = useCallback((notify = true, restoreFocus = true) => {
    const cur = selectOpenRef.current;
    if (!cur) return;
    selectOpenRef.current = null;
    setSelectOpen(null);
    if (notify) send({ t: "select_close", id: cur.id });
    if (restoreFocus) {
      const active = document.activeElement;
      const popup = selectPopupRef.current;
      const ours = !active || active === document.body || Boolean(popup?.contains(active));
      if (ours) focusKeys();
    }
  }, [send, focusKeys]);

  const chooseSelect = useCallback((index: number) => {
    const cur = selectOpenRef.current;
    if (!cur) return;
    const opt = cur.options.find((o) => o.index === index);
    if (!opt || opt.disabled) return;
    selectOpenRef.current = null;
    setSelectOpen(null);
    send({ t: "select_choose", id: cur.id, index });
    focusKeys();
  }, [send, focusKeys]);

  // the page's size: the panel's (desktop) or a phone's, in CSS pixels; this logical viewport is the single source
  // of truth for canvas layout, resize messages and stale-frame rejection
  const size = useMemo(() => previewViewportSize(area, phone, window.devicePixelRatio || 1), [area, phone]);
  const sizeNow = useRef(size);
  sizeNow.current = size;
  const requestedSize = useRef<PreviewSize | null>(null);
  const viewportGen = useRef(0);
  const viewportKey = size ? `${size.w}x${size.h}:${size.dpr}:${size.mobile ? 1 : 0}` : "";
  useLayoutEffect(() => {
    viewportGen.current++;
  }, [viewportKey]);

  useLayoutEffect(() => {
    const el = box.current;
    if (!el) return;
    const ro = new ResizeObserver(([e]) => setArea({ w: e.contentRect.width, h: e.contentRect.height }));
    ro.observe(el);
    return () => ro.disconnect();
  }, []);

  // direct isolated-origin mode: open port, grant one-time redemption URL, load in sandboxed iframe
  useEffect(() => {
    if (!direct) {
      setGrant(null);
      setIframeSrc(null);
      setIframeLoaded(false);
      return;
    }
    let gone = false;
    const ac = new AbortController();
    setGrant(null);
    setIframeSrc(null);
    setIframeLoaded(false);
    const openDirect = async () => {
      await api(`/machines/${enc(mid)}/ports/${port}/open`, { method: "POST", signal: ac.signal }).catch(() => undefined);
      if (gone) return;
      try {
        const raw = await api<unknown>(`/machines/${enc(mid)}/preview/grant`, {
          method: "POST",
          json: { port, path: at.current || "/" },
          signal: ac.signal,
        });
        if (gone) return;
        const parsed = parsePreviewGrant(raw);
        if (!parsed) {
          triggerFallback();
          return;
        }
        setGrant(parsed);
        setIframeSrc(parsed.url);
        setIframeKey((k) => k + 1);
        setLoadGen((n) => n + 1);
      } catch (e) {
        if (gone || isAbort(e)) return;
        triggerFallback();
      }
    };
    void openDirect();
    return () => {
      gone = true;
      ac.abort();
    };
  }, [direct, mid, port, grantSeq, triggerFallback]);

  // direct load timeout: fall back to stream if the iframe does not finish loading in time
  useEffect(() => {
    if (!direct || !iframeSrc || iframeLoaded) return;
    const timer = setTimeout(() => {
      triggerFallback();
    }, DIRECT_LOAD_TIMEOUT_MS);
    return () => clearTimeout(timer);
  }, [direct, iframeSrc, iframeLoaded, loadGen, triggerFallback]);

  // direct unreachable fallback signal from the isolated preview origin
  useEffect(() => {
    if (!direct || !grant) return;
    const onWindowMessage = (ev: MessageEvent) => {
      const msg = parseUnreachableMessage(ev, grant.origin, iframeRef.current?.contentWindow);
      if (!msg) return;
      if (msg.code === "auth_failed" && authRetriesRef.current < 1) {
        authRetriesRef.current += 1;
        setGrantSeq((n) => n + 1);
        return;
      }
      triggerFallback();
    };
    window.addEventListener("message", onWindowMessage);
    return () => window.removeEventListener("message", onWindowMessage);
  }, [direct, grant, triggerFallback]);

  // the socket: opened in stream mode once the panel's size is known, opened again after it drops (1, 2, 4, 8, 15 s)
  const ready = size !== null;
  useEffect(() => {
    if (direct || !ready) {
      setRtcSession((prev) => (prev === null ? prev : null));
      return;
    }
    // A fresh socket connection starts signaling from scratch; ready below binds the new session and tab.
    setRtcSession((prev) => (prev === null ? prev : null));
    let gone = false;
    let tries = 0;
    let timer: ReturnType<typeof setTimeout>;
    let probe: ReturnType<typeof setTimeout> | undefined;
    let restarted = false;
    const stopProbe = () => { clearTimeout(probe); probe = undefined; };
    const restart = () => {
      if (gone || restarted) return;
      restarted = true;
      stopProbe();
      setReconnect((n) => n + 1);
    };
    const recover = () => {
      if (gone || restarted || document.visibilityState === "hidden") return;
      const s = sock.current;
      if (!s || s.readyState !== WebSocket.OPEN) return restart();
      if (probe !== undefined) return;
      // A still screenshot is an existing read-only round trip. Its id is deliberately not in shots: the reply is
      // only proof that this socket is alive, never a picture added to the composer or downloaded.
      try { s.send(JSON.stringify({ t: "shot", id: ++shotSeq.current })); } catch { return restart(); }
      probe = setTimeout(restart, RECOVERY_PROBE_MS);
    };
    const foreground = () => { if (document.visibilityState === "visible") recover(); };
    setConn({ kind: "connecting" });
    setDrawn(false);
    setPicking(false);
    setPicked(null);
    const open = async () => {
      if (!remote) {
        // the hub lets a port be shown once the user opened it (an agent's always): this is that open
        try {
          await api(`/machines/${enc(mid)}/ports/${port}/open`, { method: "POST" });
        } catch (e) {
          if (gone) return;
          if (e instanceof ApiError && e.status === 404) {
            setConn({ kind: "error", code: "port_gone", error: errorText(e) });
            return;
          }
          if (e instanceof ApiError && e.status === 503) {
            setConn({ kind: "error", code: "offline", error: errorText(e) });
            return;
          }
        }
      }
      if (gone) return;
      let wsURL = "";
      const connectSize = sizeNow.current!;
      try {
        wsURL = await signSocketURL(
          remote
            ? remotePreviewSocketURL(location, mid, at.current || remoteURL!, allowPrivate, connectSize)
            : previewSocketURL(location, mid, port, at.current, connectSize),
        );
      } catch (e) {
        if (gone) return;
        setConn({ kind: "error", code: "unreachable", error: errorText(e) });
        return;
      }
      if (gone || !wsURL) {
        if (!gone) setConn({ kind: "error", code: "unreachable", error: t("preview.open_failed") });
        return;
      }
      requestedSize.current = connectSize;
      const s = new WebSocket(wsURL);
      s.binaryType = "arraybuffer";
      sock.current = s;
      lastDrawnSeq.current = 0;
      let refused = false;
      let opened = false;
      s.onopen = () => {
        opened = true;
        if (!gone && sock.current === s) setConn((c) => (c.kind === "error" ? c : { kind: "open" }));
      };
      s.onmessage = (ev) => {
        if (gone || sock.current !== s) return;
        stopProbe();
        if (typeof ev.data !== "string") {
          const b = parseBinary(ev.data as ArrayBuffer);
          if (b?.kind === "frame") {
            void draw(b.seq, b.data, b.w, b.h).finally(() => {
              if (s.readyState === WebSocket.OPEN) s.send(JSON.stringify({ t: "ack", seq: b.seq }));
            });
          } else if (b?.kind === "shot" && shots.current.delete(b.id)) {
            addShot(b.data);
            returnToDirect();
          }
          return;
        }
        let m: PreviewMessage;
        try {
          m = JSON.parse(ev.data);
        } catch {
          return;
        }
        if (m.t === "ready") {
          tries = 0;
          if (s.readyState === WebSocket.OPEN) {
            s.send(JSON.stringify({ t: "features", select: true, png: true }));
            if (pendingActionRef.current?.kind === "pick") {
              pendingActionRef.current = null;
              setPicking(true);
              s.send(JSON.stringify({ t: "pick", on: true }));
              if (hasFinePointer()) focusKeys();
            }
            const fromParent = pendingRemoteNavRef.current;
            const nav = fromParent ?? pendingNavRef.current;
            if (nav) {
              pendingNavRef.current = null;
              pendingRemoteNavRef.current = null;
              s.send(JSON.stringify({ t: "nav", url: nav }));
              if (fromParent !== null) onRemotePendingNavSent();
            }
          }
        }
        if (m.t === "ready") {
          const session = typeof m.session === "string" ? m.session : "";
          const tabRaw = typeof m.tab === "string" ? m.tab : "";
          const tab = tabRaw || "tab-1";
          const binding = /^[A-Za-z0-9_.:-]{1,128}$/;
          if (binding.test(session) && binding.test(tab)) {
            setRtcSession((prev) => (prev && prev.session === session && prev.tab === tab ? prev : { session, tab }));
          } else {
            setRtcSession((prev) => (prev === null ? prev : null));
          }
        }
        if (m.t === "error") refused = true;
        onMessage(m);
      };
      s.onclose = () => {
        if (gone || sock.current !== s) return;
        stopProbe();
        sock.current = null;
        setRtcSession((prev) => (prev === null ? prev : null));
        dismissSelect(false, false);
        if (refused) return;
        if (remote && !opened) {
          // The hub refused the URL preview before the upgrade (policy or auth); retrying silently would loop.
          setConn({ kind: "error", code: "connect_failed", error: t("preview.open_failed") });
          return;
        }
        tries++;
        setConn({ kind: "lost", tries });
        timer = setTimeout(open, Math.min(15_000, 1000 * 2 ** Math.min(tries - 1, 4)));
      };
    };
    window.addEventListener("online", recover);
    document.addEventListener("visibilitychange", foreground);
    void open();
    return () => {
      gone = true;
      window.removeEventListener("online", recover);
      document.removeEventListener("visibilitychange", foreground);
      stopProbe();
      clearTimeout(timer);
      shots.current.clear();
      dismissSelect(false, false);
      sock.current?.close();
      sock.current = null;
    };
    // a new socket for another server, mode switch, or after "Try again"; a new size goes as a message
  }, [direct, ready, mid, port, reconnect, dismissSelect, focusKeys, remote, remoteURL, allowPrivate, onRemotePendingNavSent, onRemotePrivateRequired]);

  // Dismiss an open <select> popup when the panel itself resizes or switches Desktop <-> Phone.
  const prevArea = useRef<{ w: number; h: number } | null>(null);
  useEffect(() => {
    const prev = prevArea.current;
    prevArea.current = area;
    if (prev && area && (prev.w !== area.w || prev.h !== area.h)) dismissSelect(true, true);
  }, [area, dismissSelect]);

  // A new size (the panel resized, Desktop ⇄ Phone) goes to the page after a debounce; the initial size was
  // already sent in the socket URL, so it is not echoed as a size message.
  useEffect(() => {
    if (direct || !size || conn.kind !== "open") return;
    const prev = requestedSize.current;
    if (prev && samePreviewSize(prev, size)) return;
    const id = setTimeout(() => {
      requestedSize.current = size;
      send({ t: "size", ...size });
    }, PREVIEW_RESIZE_DEBOUNCE_MS);
    return () => clearTimeout(id);
  }, [direct, size, send, conn.kind]);

  // WebRTC media/DataChannel transport for the stream: starts once ready binds the node session and tab, and
  // falls back one-way to the CDP stream on absent capability, legacy hub, timeout or transport error.
  useEffect(() => {
    if (direct || !rtcSession || !webrtcHint) {
      setRtcState((prev) => (prev.state === "idle" && prev.fallback === "" ? prev : { state: "idle", fallback: "" }));
      setVideoReady(false);
      setVideoStream((prev) => (prev === null ? prev : null));
      return;
    }
    const client = new PreviewRTCClient({
      session: rtcSession.session,
      tab: rtcSession.tab,
      capable: true,
      sendSignal: (signal: RTCSignal, abortSignal: AbortSignal) => api<unknown>(rtcSignalPath(mid), {
        method: "POST", json: signal, signal: abortSignal, timeout: RTC_CONNECT_TIMEOUT_MS,
      }),
      onState: (state, _reason, fallback) => {
        setRtcState((prev) => (prev.state === state && prev.fallback === fallback ? prev : { state, fallback }));
        if (state === "degraded_cdp" || state === "closed") {
          setVideoReady(false);
          setVideoStream((prev) => (prev === null ? prev : null));
        }
      },
      onTrack: (stream) => {
        // A newly attached track starts hidden until the <video> reports a decoded frame (loadeddata), so a stream
        // without fresh frames never hides the existing CDP canvas or claims Live playback.
        setVideoReady(false);
        setVideoStream((prev) => (prev === stream ? prev : stream));
      },
    });
    rtc.current = client;
    client.start();
    return () => {
      if (rtc.current === client) rtc.current = null;
      client.close();
    };
  }, [direct, rtcSession, mid, webrtcHint]);

  // Attach the remote video track to the <video> surface; muted inline autoplay is allowed without a gesture.
  useEffect(() => {
    const v = videoRef.current;
    if (!v) return;
    try {
      v.muted = true;
      v.srcObject = videoStream;
    } catch {
      // A DOM without srcObject support leaves the element without a stream.
    }
    if (videoStream) {
      if (v.readyState >= 2) setVideoReady(true);
      try {
        const played = v.play?.();
        if (played && typeof played.catch === "function") played.catch(() => undefined);
      } catch {
        // Autoplay refusal leaves the first frame to the controls-free muted element.
      }
    }
    return () => {
      if (videoRef.current === v) {
        try {
          v.srcObject = null;
        } catch {
          // ignore
        }
      }
    };
  }, [videoStream]);

  // Input mapping and the select overlay follow the requested logical viewport; when WebRTC video is shown the
  // CDP frame path may be idle, so keep the page size aligned with the requested viewport and DPR.
  const videoVisible = videoStream !== null && videoReady;
  useEffect(() => {
    if (videoVisible && size) pageSize.current = { w: size.w, h: size.h };
  }, [videoVisible, size]);

  const draw = async (seq: number, data: Uint8Array, w: number, h: number) => {
    const c = canvas.current;
    if (!c) return;
    const mime = frameImageMime(data);
    if (!mime) return;
    const gen = viewportGen.current;
    const expected = sizeNow.current;
    const logical = frameLogicalSize({ w, h }, expected);
    if (!logical) return;
    let bmp: ImageBitmap;
    try {
      bmp = await createImageBitmap(new Blob([data as BlobPart], { type: mime }));
    } catch {
      return;
    }
    try {
      if (canvas.current !== c || seq < lastDrawnSeq.current) return;
      const current = frameLogicalSize({ w, h }, sizeNow.current);
      if (gen !== viewportGen.current || !current) return;
      lastDrawnSeq.current = seq;
      if (c.width !== bmp.width || c.height !== bmp.height) {
        c.width = bmp.width;
        c.height = bmp.height;
      }
      c.getContext("2d")?.drawImage(bmp, 0, 0);
      pageSize.current = current;
      setDrawn(true);
      if (pendingActionRef.current?.kind === "shot") {
        const { full } = pendingActionRef.current;
        pendingActionRef.current = null;
        shoot(full);
      }
    } finally {
      bmp.close();
    }
  };

  const addShot = (png: Uint8Array) => {
    let bin = "";
    for (let i = 0; i < png.length; i += 0x8000) bin += String.fromCharCode(...png.subarray(i, i + 0x8000));
    const name = `preview-${new Date().toISOString().slice(0, 19).replace(/[:T]/g, "-")}.png`;
    if (key && sendDraft(key, { type: "image", image: { name, mime: "image/png", data: btoa(bin) } })) {
      toast(t("preview.shot_added"), "ok");
      return;
    }
    // no message box to take it: saved instead
    const a = document.createElement("a");
    a.href = URL.createObjectURL(new Blob([png as BlobPart], { type: "image/png" }));
    a.download = name;
    a.click();
    setTimeout(() => URL.revokeObjectURL(a.href), 10_000);
    toast(t("preview.shot_saved"), "ok");
  };

  const onMessage = (m: PreviewMessage) => {
    switch (m.t) {
      case "page":
        setPage(m);
        if (m.url) {
          if (remote) {
            at.current = m.url;
            if (!editingNow.current) setAddress(m.url);
          } else {
            const a = addressOf(m.url, port);
            at.current = a.startsWith("/") ? a : at.current;
            if (!editingNow.current) setAddress(a);
            if (a.startsWith("/")) onPath(a);
          }
        }
        const handoff = remote ? parsePageHandoffMessage(m) : null;
        if (handoff) {
          const identity = handoffIdentityKey(handoff);
          if (dismissedHandoffRef.current === identity) {
            // Keep a dismissed banner suppressed for repeated page events of the same handoff.
            setBar((b) => (b?.kind === "failed" || b?.kind === "crashed" || b?.kind === "blocked" || b?.kind === "handoff" ? null : b));
          } else {
            // Navigation moved to a different handoff host or URL: the old dismissal no longer applies.
            dismissedHandoffRef.current = null;
            setBar((b) => (b?.kind === "dialog" ? b : { kind: "handoff", reason: handoff.reason, url: handoff.url, host: handoff.host }));
          }
        } else {
          // Left any handoff host: clear the dismissal memory so a later visit can show the banner again.
          dismissedHandoffRef.current = null;
          setBar((b) => (b?.kind === "failed" || b?.kind === "crashed" || b?.kind === "blocked" || b?.kind === "handoff" ? null : b));
        }
        if (!m.loading && pendingActionRef.current?.kind === "shot") {
          const { full } = pendingActionRef.current;
          pendingActionRef.current = null;
          shoot(full);
        }
        break;
      case "external":
        setBar({ kind: "external", url: m.url });
        break;
      case "blocked":
        // A fresh blocked event resets any dismissed handoff memory.
        dismissedHandoffRef.current = null;
        if (remote && m.code === "link_private_network_blocked" && m.url) {
          // The panel owns the one explicit private-network confirmation; the blocked bar is for other codes.
          setBar(null);
          setPicking(false);
          onRemotePrivateRequired({ kind: "navigate", url: m.url });
        } else {
          const handoff = parseBlockedHandoffMessage(remote ? m : null);
          setBar({
            kind: "blocked", code: m.code, error: m.error, url: m.url, host: m.host,
            ...(handoff.eligible ? { handoff_eligible: true } : handoff.reason ? { handoff_eligible: false } : {}),
            ...(handoff.reason ? { handoff_reason: handoff.reason } : {}),
            ...(handoff.url ? { handoff_url: handoff.url } : {}),
            ...(handoff.host ? { handoff_host: handoff.host } : {}),
          });
        }
        break;
      case "failed":
        setBar({ kind: "failed", url: m.url, error: m.error });
        break;
      case "crashed":
        setBar({ kind: "crashed" });
        break;
      case "notice":
        setBar({ kind: "notice", code: m.code });
        break;
      case "dialog":
        setBar({ kind: "dialog", dialog: m });
        break;
      case "dialog_closed":
        setBar((b) => (b?.kind === "dialog" ? null : b));
        break;
      case "pick":
        setPicking(m.on);
        break;
      case "picked":
        setPicking(false);
        setPicked(m);
        break;
      case "pick_failed":
        setPicking(false);
        toast(t("preview.pick_failed"), "error");
        returnToDirect();
        break;
      case "shot_failed":
        if (!shots.current.delete(m.id)) break;
        toast(t("preview.shot_failed", { error: m.error }), "error");
        returnToDirect();
        break;
      case "copied":
        void navigator.clipboard?.writeText(m.text).catch(() => undefined);
        break;
      case "select_open": {
        const next = normalizeSelectOpen(m);
        if (next) {
          selectOpenRef.current = next;
          setSelectOpen(next);
        }
        break;
      }
      case "select_close":
        if (selectOpenRef.current?.id === m.id) dismissSelect(false, true);
        break;
      case "error":
        pendingActionRef.current = null;
        dismissSelect(false, false);
        setRtcSession((prev) => (prev === null ? prev : null));
        setConn({ kind: "error", code: m.code, error: m.error });
        break;
      case "closed":
        pendingActionRef.current = null;
        dismissSelect(false, false);
        setRtcSession((prev) => (prev === null ? prev : null));
        setConn({ kind: "closed" });
        break;
    }
  };
  const editingNow = useRef(editing);
  editingNow.current = editing;

  // ── input ──
  const pointer = useRef<{ id: number; x: number; y: number; scrolled: boolean; touch: boolean } | null>(null);
  const moved = useRef<{ x: number; y: number; buttons: number; mods: number } | null>(null);
  const frame = useRef(0);
  const where = (e: { clientX: number; clientY: number }) => toPage(e.clientX, e.clientY, canvas.current!.getBoundingClientRect(), pageSize.current);
  const flushMove = () => {
    frame.current = 0;
    const m = moved.current;
    moved.current = null;
    if (m) send({ t: "mouse", type: "move", x: m.x, y: m.y, buttons: m.buttons, mods: m.mods, button: m.buttons & 1 ? "left" : "none" });
  };

  // Click / tap outside an open <select> popup dismisses it; clicks inside the preview box are swallowed so they don't hit the page.
  useEffect(() => {
    if (!selectOpen) return;
    const onOutsideDown = (e: PointerEvent) => {
      const target = e.target as Node | null;
      if (target && selectPopupRef.current?.contains(target)) return;
      const inBox = Boolean(target && box.current?.contains(target));
      if (inBox) {
        e.preventDefault();
        e.stopPropagation();
        suppressedPointer.current = e.pointerId;
        dismissSelect(true, true);
      } else {
        dismissSelect(true, false);
      }
    };
    const onOutsideWheel = (e: WheelEvent) => {
      const target = e.target as Node | null;
      if (target && selectPopupRef.current?.contains(target)) return;
      if (target && box.current?.contains(target)) e.preventDefault();
      dismissSelect(true, true);
    };
    window.addEventListener("pointerdown", onOutsideDown, true);
    window.addEventListener("wheel", onOutsideWheel, { capture: true, passive: false });
    return () => {
      window.removeEventListener("pointerdown", onOutsideDown, true);
      window.removeEventListener("wheel", onOutsideWheel, true);
    };
  }, [selectOpen, dismissSelect]);

  useEffect(() => {
    const el = canvas.current;
    if (!el) return;
    const wheel = (e: WheelEvent) => {
      e.preventDefault();
      if (selectOpenRef.current) {
        dismissSelect(true, true);
        return;
      }
      const scale = e.deltaMode === 1 ? 16 : e.deltaMode === 2 ? el.clientHeight : 1;
      const p = where(e);
      send({ t: "wheel", ...p, dx: e.deltaX * scale, dy: e.deltaY * scale, mods: modsOf(e) });
    };
    el.addEventListener("wheel", wheel, { passive: false });
    return () => el.removeEventListener("wheel", wheel);
  });

  const onPointerDown = (e: React.PointerEvent<HTMLCanvasElement>) => {
    if (conn.kind !== "open") return;
    if (selectOpenRef.current) {
      e.preventDefault();
      suppressedPointer.current = e.pointerId;
      dismissSelect(true, true);
      return;
    }
    e.preventDefault();
    const touch = e.pointerType === "touch";
    if (!touch) focusKeys();
    e.currentTarget.setPointerCapture(e.pointerId);
    pointer.current = { id: e.pointerId, x: e.clientX, y: e.clientY, scrolled: false, touch };
    // a finger may be starting to scroll: its press is sent when it lifts without having moved
    if (!touch) send({ t: "mouse", type: "down", ...where(e), button: buttonName(e.button), buttons: e.buttons, clicks: e.detail || 1, mods: modsOf(e) });
  };
  const onPointerMove = (e: React.PointerEvent<HTMLCanvasElement>) => {
    if (conn.kind !== "open") return;
    if (suppressedPointer.current === e.pointerId || selectOpenRef.current) return;
    const p = pointer.current;
    if (p?.touch && p.id === e.pointerId) {
      const dx = p.x - e.clientX;
      const dy = p.y - e.clientY;
      if (p.scrolled || Math.hypot(dx, dy) > 8) {
        p.scrolled = true;
        p.x = e.clientX;
        p.y = e.clientY;
        const r = canvas.current!.getBoundingClientRect();
        send({ t: "wheel", ...where(e), dx: (dx * pageSize.current.w) / r.width, dy: (dy * pageSize.current.h) / r.height, mods: 0 });
      }
      return;
    }
    moved.current = { ...where(e), buttons: e.buttons, mods: modsOf(e) };
    if (!frame.current) frame.current = requestAnimationFrame(flushMove);
  };
  const onPointerUp = (e: React.PointerEvent<HTMLCanvasElement>) => {
    if (suppressedPointer.current === e.pointerId) {
      suppressedPointer.current = null;
      return;
    }
    const p = pointer.current;
    pointer.current = null;
    if (conn.kind !== "open" || selectOpenRef.current) return;
    if (frame.current) {
      cancelAnimationFrame(frame.current);
      flushMove();
    }
    const at = where(e);
    if (p?.touch) {
      if (!p.scrolled) {
        send({ t: "mouse", type: "move", ...at });
        send({ t: "mouse", type: "down", ...at, button: "left", buttons: 1, clicks: 1, mods: 0 });
        send({ t: "mouse", type: "up", ...at, button: "left", clicks: 1, mods: 0 });
        // a tap may have landed in a field of the page (a pick types nothing)
        if (!picking) focusKeys();
      }
      return;
    }
    send({ t: "mouse", type: "up", ...at, button: buttonName(e.button), buttons: e.buttons, clicks: e.detail || 1, mods: modsOf(e) });
  };

  const onKey = (e: React.KeyboardEvent<HTMLTextAreaElement>, type: "down" | "up") => {
    if (conn.kind !== "open") return;
    if (selectOpenRef.current) {
      e.preventDefault();
      e.stopPropagation();
      return;
    }
    if (type === "up" && swallowKeyUp.current.delete(e.key)) {
      e.preventDefault();
      e.stopPropagation();
      return;
    }
    if (type === "down" && e.key === "Escape" && picking) {
      e.preventDefault();
      e.stopPropagation();
      togglePick(false);
      return;
    }
    if (type === "down") {
      const cmd = editCommand(e);
      if (cmd) {
        e.preventDefault();
        send({ t: "cmd", name: cmd });
        return;
      }
      // ⌘V / Ctrl+V: the paste event brings the text
      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === "v") return;
    }
    const m = keyMessage(e.nativeEvent, type);
    if (!m) return;
    // the page has the keys, Esc and Tab too (not the side panel's Esc, nor the page's focus order)
    e.preventDefault();
    e.stopPropagation();
    send(m);
  };

  const togglePick = (on: boolean) => {
    if (direct) {
      pendingActionRef.current = { kind: "pick" };
      setBar(null);
      setTemporaryAction("pick");
      return;
    }
    dismissSelect(true, false);
    setPicking(on);
    send({ t: "pick", on });
    if (!on) returnToDirect();
    // for Esc; a touch screen cancels with the bar's button instead of a keyboard
    if (on && hasFinePointer()) focusKeys();
  };
  const shoot = (full: boolean) => {
    if (direct) {
      pendingActionRef.current = { kind: "shot", full };
      setBar(null);
      setTemporaryAction("shot");
      return;
    }
    const id = ++shotSeq.current;
    shots.current.add(id);
    send({ t: "shot", id, full });
  };
  const closeComment = () => {
    setPicked(null);
    returnToDirect();
  };
  const reloadDirect = () => {
    authRetriesRef.current = 0;
    const resolved = grant && iframeLoaded ? directOriginURL(grant.origin, at.current || "/") : null;
    if (resolved) {
      setIframeLoaded(false);
      setIframeSrc(resolved);
      setIframeKey((k) => k + 1);
      setLoadGen((n) => n + 1);
    } else {
      setGrantSeq((n) => n + 1);
    }
  };
  const go = (s: string) => {
    const v = s.trim();
    if (!v) return;
    if (direct) {
      setEditing(false);
      const target = parseDirectNav(v, port, hostnames);
      if (target.kind === "same_port") {
        at.current = target.path;
        setAddress(target.path);
        onPath(target.path);
        setBar((b) => (b?.kind === "external" ? null : b));
        authRetriesRef.current = 0;
        const resolved = grant && iframeLoaded ? directOriginURL(grant.origin, target.path) : null;
        if (resolved) {
          setIframeLoaded(false);
          setIframeSrc(resolved);
          setIframeKey((k) => k + 1);
          setLoadGen((n) => n + 1);
        } else {
          setGrantSeq((n) => n + 1);
        }
      } else if (target.kind === "other_port") {
        onNavigatePort(target.port, target.path);
      } else if (target.kind === "external") {
        setBar({ kind: "external", url: target.url });
        setAddress(at.current);
      } else {
        setAddress(at.current);
      }
      addressField.current?.blur();
      return;
    }
    dismissSelect(true, false);
    setEditing(false);
    send({ t: "nav", url: v });
    // a touch screen puts its keyboard away instead
    if (hasFinePointer()) focusKeys();
    else addressField.current?.blur();
  };
  const shotMenu = useMenu();
  const moreMenu = useMenu();

  const lost = !direct && conn.kind === "lost";
  const stopped = !direct && (conn.kind === "error" || conn.kind === "closed");
  // A remote private address that was refused (a private DNS answer) or whose page is still a private URL before
  // the owner's one-shot confirmation asks the panel for its single confirmation bar, even when the optional picker
  // placement is hidden.
  const needPrivateReconnect = remote && !allowPrivate && conn.kind === "error" &&
    (conn.code === "link_private_network_blocked" || classifyLinkURL(page.url || remoteURL!) === "private");
  useEffect(() => {
    if (needPrivateReconnect) onRemotePrivateRequired({ kind: "reconnect" });
  }, [needPrivateReconnect, onRemotePrivateRequired]);
  // the picture, letterboxed into the panel at the requested viewport's proportions (a phone's is narrower than
  // the panel). The CSS box depends only on the requested logical viewport and the panel area, never on a
  // transient frame or backing size, so a late/mismatched frame cannot shrink or bounce the canvas.
  const fit = useMemo(() => {
    if (!area || !size) return null;
    return canvasFit(area, size, { mobile: phone, dpr: window.devicePixelRatio || 1 });
  }, [area, size, phone]);
  const directPhoneFit = useMemo(() => {
    if (!area) return { w: PHONE_SIZE.w, h: PHONE_SIZE.h, scale: 1 };
    return canvasFit(area, PHONE_SIZE, { mobile: true, dpr: window.devicePixelRatio || 1 });
  }, [area]);
  const transportKind: "webrtc" | "connecting" | "cdp" =
    rtcState.state === "webrtc" && videoVisible
      ? "webrtc"
      : rtcState.state === "connecting" || rtcState.state === "webrtc"
        ? "connecting"
        : "cdp";
  const transportLabel = transportKind === "webrtc"
    ? t("preview.transport_webrtc")
    : transportKind === "connecting"
      ? t("preview.transport_connecting")
      : t("preview.transport_cdp");
  const pageLabel = page.title || (remote ? previewURLOrigin(remoteURL!) ?? remoteURL! : `localhost:${port}`);

  return (
    <div className="flex min-h-0 flex-1 flex-col">
      <div className="flex h-11 shrink-0 items-center gap-1 border-b border-line px-2">
        {!direct && (
          <>
            {/* browser history back navigation */}
            <IconButton icon="arrowLeft" label={t("preview.back")} onClick={() => { dismissSelect(true, false); send({ t: "back" }); }} disabled={!page.back || conn.kind !== "open"} />
            {/* browser history forward navigation */}
            <IconButton icon="arrowRight" label={t("preview.forward")} onClick={() => { dismissSelect(true, false); send({ t: "forward" }); }} disabled={!page.forward || conn.kind !== "open"} />
          </>
        )}
        {/* reloads embedded dev preview page */}
        <IconButton
          icon="retry"
          label={t("preview.reload")}
          onClick={() => {
            if (direct) reloadDirect();
            else {
              dismissSelect(true, false);
              send({ t: "reload" });
            }
          }}
          disabled={direct ? !grant && !iframeSrc : conn.kind !== "open"}
        />
        <form
          className="min-w-0 flex-1"
          onSubmit={(e) => {
            e.preventDefault();
            go(address);
          }}
        >
          <input
            ref={addressField}
            value={address}
            onFocus={(e) => {
              dismissSelect(true, false);
              setEditing(true);
              e.currentTarget.select();
            }}
            onBlur={() => {
              setEditing(false);
              setAddress(direct ? at.current : remote ? page.url || remoteURL! : addressOf(page.url, port) || at.current);
            }}
            onChange={(e) => setAddress(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === "Escape" && !e.nativeEvent.isComposing && e.nativeEvent.keyCode !== 229) {
                e.preventDefault();
                e.stopPropagation();
                e.currentTarget.blur();
              }
            }}
            aria-label={t("preview.address")}
            spellCheck={false}
            className="h-8 w-full min-w-0 rounded-[8px] bg-field px-2.5 font-mono text-label text-ink outline-none placeholder:text-ink-3 focus:shadow-[0_0_0_1.5px_var(--accent)]"
            data-preview-address
          />
        </form>
        {(direct ? !iframeLoaded : page.loading && conn.kind === "open") && <Spinner />}
        {!direct && (
          // shows the active preview transport (WebRTC media or CDP stream fallback)
          <span
            data-preview-transport={transportKind}
            title={t("preview.transport_label", { transport: transportLabel })}
            aria-label={t("preview.transport_label", { transport: transportLabel })}
            className="shrink-0 rounded-full bg-inset px-2 py-0.5 text-meta font-medium text-ink-3"
          >
            {transportLabel}
          </span>
        )}
        {/* switches desktop vs phone viewport simulation */}
        <IconButton icon={phone ? "phone" : "monitor"} label={phone ? t("preview.size_phone") : t("preview.size_desktop")} active={phone} onClick={() => { dismissSelect(true, false); setPhone(!phone); keepPreview(mid, sid, { port, phone: !phone }); }} />
        {/* toggles element picker for preview comments */}
        {!remote && (
          <IconButton icon="target" label={t("preview.pick")} active={!direct && picking} onClick={() => togglePick(!picking)} disabled={!direct && (conn.kind !== "open" || (temporaryAction !== null && !picking))} />
        )}
        <IconButton icon="image" label={t("preview.screenshot")} onClick={shotMenu.open} disabled={temporaryAction !== null || (!direct && conn.kind !== "open")} />
        {shotMenu.anchor && (
          // screenshot capture menu
          <Menu
            items={[
              // captures visible viewport screenshot
              { key: "view", label: t("preview.shot_view"), icon: "image", onSelect: () => shoot(false) },
              // captures full page screenshot
              { key: "full", label: t("preview.shot_full"), icon: "expand", onSelect: () => shoot(true) },
            ]}
            anchor={shotMenu.anchor}
            onClose={shotMenu.close}
            align="right"
            header={key ? t("preview.shot_header") : t("preview.shot_header_save")}
          />
        )}
        {canDirect && (
          <>
            {/* opens preview transport mode menu */}
            <IconButton icon="more" label={t("preview.more")} onClick={moreMenu.open} />
            {moreMenu.anchor && (
              // preview transport mode menu
              <Menu
                items={[
                  direct
                    ? // switches preview transport to stream mode
                      {
                        key: "mode_stream",
                        label: t("preview.mode_stream"),
                        icon: "monitor",
                        onSelect: () => {
                          pendingActionRef.current = null;
                          setBar((b) => (b?.kind === "mode_notice" ? null : b));
                          onSelectMode("stream");
                        },
                      }
                    : // switches preview transport to direct iframe mode
                      {
                        key: "mode_direct",
                        label: t("preview.mode_direct"),
                        icon: "web",
                        onSelect: () => {
                          if (temporaryAction) {
                            returnToDirect();
                            return;
                          }
                          pendingActionRef.current = null;
                          setPicking(false);
                          setPicked(null);
                          authRetriesRef.current = 0;
                          setBar((b) => (b?.kind === "mode_notice" ? null : b));
                          onSelectMode("direct");
                        },
                      },
                ]}
                anchor={moreMenu.anchor}
                onClose={moreMenu.close}
                align="right"
              />
            )}
          </>
        )}
      </div>
      {temporaryAction && (
        <PreviewBar
          bar={{ kind: "mode_notice", code: temporaryAction === "pick" ? "switched_for_pick" : "switched_for_shot" }}
          onClose={returnToDirect}
          send={send}
          mid={mid}
          supportsOpenURL={supportsOpenURL}
          allowPrivate={allowPrivate}
        />
      )}
      {!direct && picking && (
        <div className="flex shrink-0 items-center gap-2 border-b border-line bg-accent/[0.08] px-3 py-1.5 text-label text-ink-2" data-preview-picking>
          <Icon name="target" size={13} className="shrink-0 text-accent-ink" />
          <span className="min-w-0 flex-1 truncate">{t("preview.picking")}</span>
          {/* exits active element picker mode */}
          <button type="button" onClick={() => togglePick(false)} className="shrink-0 rounded-[6px] px-1.5 py-0.5 font-medium whitespace-nowrap text-accent-ink hover:bg-hover">
            {t("preview.cancel")}
          </button>
        </div>
      )}
      {bar && (
        <PreviewBar
          bar={bar}
          onClose={() => {
            if (bar.kind === "handoff") dismissedHandoffRef.current = handoffIdentityKey(bar);
            setBar(null);
          }}
          send={send}
          mid={mid}
          supportsOpenURL={supportsOpenURL}
          allowPrivate={allowPrivate}
        />
      )}
      <div ref={box} className={cx("relative flex min-h-0 flex-1 overflow-hidden", phone ? "items-center justify-center bg-inset p-4" : "items-start justify-start bg-page")}>
        {direct ? (
          <>
            <div
              className={cx("relative overflow-hidden bg-white", phone ? PHONE_FRAME_CLASS : "size-full")}
              style={phone ? { width: directPhoneFit.w, height: directPhoneFit.h } : undefined}
              data-preview-phone-frame={phone ? "" : undefined}
            >
              {iframeSrc && (
                <iframe
                  key={iframeKey}
                  ref={iframeRef}
                  src={iframeSrc}
                  sandbox={DIRECT_IFRAME_SANDBOX}
                  referrerPolicy="no-referrer"
                  title={t("preview.page_label", { title: `localhost:${port}` })}
                  onLoad={() => setIframeLoaded(true)}
                  onError={() => triggerFallback()}
                  className={cx("block border-0 bg-white transition-opacity duration-200", !phone && "size-full", !iframeLoaded && "opacity-0")}
                  style={
                    phone
                      ? {
                          width: PHONE_SIZE.w,
                          height: PHONE_SIZE.h,
                          transform: directPhoneFit.scale < 1 ? `scale(${directPhoneFit.scale})` : undefined,
                          transformOrigin: "top left",
                        }
                      : undefined
                  }
                  data-preview-iframe
                />
              )}
            </div>
            {!iframeLoaded && (
              <div className="pointer-events-none absolute inset-0 flex flex-col items-center justify-center gap-2 text-label text-ink-3">
                <Spinner />
                {t("preview.direct_connecting")}
              </div>
            )}
          </>
        ) : (
          <>
            <canvas
              ref={canvas}
              tabIndex={-1}
              aria-label={t("preview.page_label", { title: pageLabel })}
              onPointerDown={onPointerDown}
              onPointerMove={onPointerMove}
              onPointerUp={onPointerUp}
              onPointerCancel={(e) => {
                if (suppressedPointer.current === e.pointerId) suppressedPointer.current = null;
                pointer.current = null;
              }}
              onContextMenu={(e) => e.preventDefault()}
              className={cx(
                "block touch-none bg-white transition-opacity duration-200 select-none",
                phone && PHONE_FRAME_CLASS,
                picking ? "cursor-crosshair" : "cursor-default",
                videoVisible ? "opacity-0" : cx((lost || stopped) && drawn && "opacity-40", !drawn && "opacity-0"),
              )}
              style={fit ? { width: fit.w, height: fit.h } : undefined}
              data-preview-canvas
            />
            {videoStream && (
              // WebRTC video track surface: same logical viewport box as the canvas, events fall through to it
              <video
                ref={videoRef}
                autoPlay
                playsInline
                muted
                aria-label={t("preview.page_label", { title: pageLabel })}
                data-preview-video
                data-preview-video-ready={videoReady ? "true" : "false"}
                onLoadedData={() => setVideoReady(true)}
                onEmptied={() => setVideoReady(false)}
                onError={() => setVideoReady(false)}
                className={cx(
                  "pointer-events-none absolute bg-white object-fill transition-opacity duration-200",
                  phone ? `top-1/2 left-1/2 -translate-x-1/2 -translate-y-1/2 ${PHONE_FRAME_CLASS}` : "top-0 left-0",
                  videoReady ? cx((lost || stopped) && "opacity-40") : "opacity-0",
                )}
                style={fit ? { width: fit.w, height: fit.h } : undefined}
              />
            )}
            {selectOpen && (
              <SelectListbox
                select={selectOpen}
                pageSize={size ?? pageSize.current}
                fit={fit}
                area={area}
                boxRef={box}
                canvasRef={canvas}
                keysRef={keys}
                popupRef={selectPopupRef}
                label={t("preview.select_label")}
                emptyLabel={t("preview.select_empty")}
                onChoose={chooseSelect}
                onDismiss={() => dismissSelect(true, true)}
                onSwallowKeyUp={(k) => swallowKeyUp.current.add(k)}
              />
            )}
            {/* the keyboard's target: typed keys, an input method's text and a paste go to the page from here */}
            <textarea
              ref={keys}
              aria-label={t("preview.keyboard_label")}
              autoCapitalize="off"
              autoCorrect="off"
              spellCheck={false}
              className="pointer-events-none absolute top-0 left-0 size-px resize-none opacity-0"
              onKeyDown={(e) => onKey(e, "down")}
              onKeyUp={(e) => onKey(e, "up")}
              onPaste={(e) => {
                if (selectOpenRef.current) return;
                const text = e.clipboardData.getData("text/plain");
                e.preventDefault();
                if (text) send({ t: "text", text });
              }}
              onCompositionEnd={(e) => {
                if (selectOpenRef.current) {
                  e.currentTarget.value = "";
                  return;
                }
                if (e.data) send({ t: "text", text: e.data });
                e.currentTarget.value = "";
              }}
              onInput={(e) => {
                // a phone's keyboard types without key codes: what landed here goes as text
                const el = e.currentTarget;
                if (selectOpenRef.current) {
                  el.value = "";
                  return;
                }
                if ((e.nativeEvent as InputEvent).isComposing || !el.value) return;
                send({ t: "text", text: el.value });
                el.value = "";
              }}
            />
            {!drawn && !videoVisible && !stopped && (
              <div className="absolute inset-0 flex flex-col items-center justify-center gap-2 text-tree-row text-ink-3">
                <Spinner />
                {t("preview.connecting", { machine: machineName })}
              </div>
            )}
            {lost && (
              <div className="absolute top-3 left-1/2 flex -translate-x-1/2 items-center gap-2 rounded-full bg-surface px-3 py-1.5 text-label text-ink-2 shadow-overlay" data-preview-lost>
                <Spinner />
                {t("preview.reconnecting")}
              </div>
            )}
            {stopped && (
              <div className="absolute inset-0 flex bg-page/80">
                <Stopped conn={conn} port={port} machineName={machineName} onRetry={() => {
                  setConn({ kind: "connecting" });
                  setReconnect((n) => n + 1);
                }} onGone={onGone} />
              </div>
            )}
          </>
        )}
      </div>
      {picked && key && (
        <LineBox
          where={`${picked.selector} · ${addressOf(picked.url, port)}`}
          bounds={previewBounds}
          onCancel={closeComment}
          onAdd={(body) => {
            addCodeComment(key, elementQuote(picked, { mid: commentOwnerMid, sid: commentOwnerSid, cwd, port }), body);
            closeComment();
          }}
        />
      )}
      {picked && !key && (
        <div className="flex shrink-0 items-center gap-2 border-t border-line px-3 py-2 text-label text-ink-3">
          <span className="min-w-0 flex-1 truncate">{t("preview.no_box")}</span>
          {/* closes picked-element banner */}
          <Button tone="quiet" onClick={closeComment}>
            {t("preview.cancel")}
          </Button>
        </div>
      )}
    </div>
  );
}

/** Why the page is not shown any more, and what to do. */
function Stopped({ conn, port, machineName, onRetry, onGone }: { conn: Conn; port: number; machineName: string; onRetry: () => void; onGone: () => void }) {
  if (conn.kind === "closed") return <Empty icon="web" title={t("preview.closed")} action={
    // reopens closed preview stream
    <Button icon="retry" onClick={onRetry}>{t("preview.reopen")}</Button>
  } />;
  if (conn.kind !== "error") return null;
  switch (conn.code) {
    case "no_browser":
      return <Empty icon="web" title={t("preview.no_browser_title", { machine: machineName })} detail={<Words>{t("preview.no_browser_detail")}</Words>} action={
        // retries preview after browser error
        <Button icon="retry" onClick={onRetry}>{t("preview.retry")}</Button>
      } />;
    case "port_gone":
      return (
        <Empty
          icon="web"
          title={t("preview.port_gone", { port })}
          detail={<Words>{t("preview.port_gone_detail")}</Words>}
          action={
            <div className="flex gap-2">
              {/* retries missing port connection */}
              <Button icon="retry" onClick={onRetry}>{t("preview.retry")}</Button>
              {/* returns to server list after port closed */}
              <Button tone="quiet" onClick={onGone}>{t("preview.servers")}</Button>
            </div>
          }
        />
      );
    case "offline":
      return <Empty icon="machine" title={t("preview.offline", { machine: machineName })} action={
        // retries offline preview connection
        <Button icon="retry" onClick={onRetry}>{t("preview.retry")}</Button>
      } />;
    case "node_outdated":
      return <Empty icon="info" title={t("preview.old_title")} detail={<Words>{t("preview.old_detail", { machine: machineName })}</Words>} />;
    default:
      return <Empty icon="info" title={t("preview.open_failed")} detail={conn.error} action={
        // retries failed preview connection
        <Button icon="retry" onClick={onRetry}>{t("preview.retry")}</Button>
      } />;
  }
}

/** Direct entry from the remote URL preview to the target computer's Browser sign-ins settings. */
function PreviewBrowserSignins({ projected, mid, profile, onClose }: {
  "data-ui-placement"?: string;
  projected: ProjectedFilePreviewToolbar;
  mid: string;
  profile: RemoteBrowserCookieProfile;
  onClose: () => void;
}) {
  const openSettings = () => {
    onClose();
    navigate(browserSigninsPath(mid, profile));
  };
  return projected.showPreviewSignins && (
    <span data-ui-placement={FILE_PREVIEW_SIGNINS} className="inline-flex shrink-0 items-center">
      <IconButton
        data-ui-placement={FILE_PREVIEW_SIGNINS}
        icon="lock"
        label={t("machines-browserlogins.title")}
        onClick={openSettings}
        testId="preview-browser-signins"
      />
    </span>
  );
}

/** A line over the page: a link it wanted to open elsewhere, a load that failed, a dialog it is waiting on. */
function PreviewBar({ bar, onClose, send, mid, supportsOpenURL, allowPrivate }: {
  bar: Bar;
  onClose: () => void;
  send: (m: Record<string, unknown>) => void;
  mid: string;
  supportsOpenURL: boolean;
  allowPrivate: boolean;
}) {
  const [answer, setAnswer] = useState(bar.kind === "dialog" ? (bar.dialog.default ?? "") : "");
  const row = "flex shrink-0 items-center gap-2 border-b border-line bg-surface px-3 py-2 text-tree-row text-ink-2";
  if (bar.kind === "blocked" || bar.kind === "handoff") {
    const blocked = bar.kind === "blocked";
    const handoffURL = blocked
      ? (bar.handoff_eligible === true && bar.handoff_reason === "custom_scheme" ? safeHandoffHTTPURL(bar.handoff_url) : null)
      : safeHandoffHTTPURL(bar.url);
    const text = blocked
      ? handoffURL
        ? t("preview.handoff_custom_blocked")
        : bar.code === "link_metadata_blocked"
          ? t("preview.blocked_metadata")
          : bar.code === "link_private_network_blocked"
            ? t("preview.blocked_private")
            : t("preview.blocked_invalid")
      : bar.reason === "app_link"
        ? t("preview.handoff_app_link")
        : t("preview.handoff_sso_device_binding");
    return (
      <div
        className={cx(row, "flex-wrap")}
        data-preview-bar={blocked ? "blocked" : "handoff"}
        data-preview-blocked-code={blocked ? bar.code : undefined}
        data-preview-handoff-reason={blocked ? bar.handoff_reason : bar.reason}
        data-preview-handoff-eligible={blocked ? (handoffURL ? "true" : "false") : undefined}
        data-preview-handoff-host={blocked ? undefined : bar.host}
      >
        {blocked
          ? <Icon name="warning" size={13} className="shrink-0 text-orange" />
          : <Icon name="external" size={13} className="shrink-0 text-ink-3" />}
        <span className="line-clamp-2 min-w-0 flex-1 [overflow-wrap:anywhere]" title={bar.host || text}>{text}</span>
        {handoffURL && (
          <PreviewHandoffControl key={handoffURL} mid={mid} url={handoffURL} supportsOpenURL={supportsOpenURL} allowPrivate={allowPrivate} />
        )}
        <IconButton icon="x" label={t("preview.dismiss")} size={24} iconSize={13} onClick={onClose} />
      </div>
    );
  }
  if (bar.kind === "external") {
    const url = safeExternal(bar.url);
    return (
      <div className={row} data-preview-bar="external">
        <Icon name="external" size={13} className="shrink-0 text-ink-3" />
        <span className="line-clamp-2 min-w-0 flex-1 [overflow-wrap:anywhere]" title={bar.url}>
          {t("preview.external", { url: bar.url })}
        </span>
        {url && (
          <a href={url} target="_blank" rel="noopener noreferrer" onClick={onClose} className="shrink-0 rounded-[6px] px-1.5 py-0.5 font-medium whitespace-nowrap text-accent-ink hover:bg-hover">
            {t("preview.open_tab")}
          </a>
        )}
        <IconButton icon="x" label={t("preview.dismiss")} size={24} iconSize={13} onClick={onClose} />
      </div>
    );
  }
  if (bar.kind === "dialog") {
    const d = bar.dialog;
    const answerIt = (accept: boolean) => {
      send({ t: "dialog", accept, text: accept ? answer : "" });
      onClose();
    };
    return (
      <div className={cx(row, "flex-wrap")} data-preview-bar="dialog">
        <Icon name="info" size={13} className="shrink-0 text-ink-3" />
        <span className="min-w-0 flex-1 [overflow-wrap:anywhere]">{d.kind === "beforeunload" ? t("preview.leave") : d.message}</span>
        {d.kind === "prompt" && (
          <input
            autoFocus
            value={answer}
            onChange={(e) => setAnswer(e.target.value)}
            onKeyDown={(e) => {
              if (e.nativeEvent.isComposing || e.nativeEvent.keyCode === 229) return;
              if (e.key === "Enter") {
                e.preventDefault();
                answerIt(true);
              } else if (e.key === "Escape") {
                e.preventDefault();
                e.stopPropagation();
                answerIt(false);
              }
            }}
            className="h-7 min-w-0 flex-1 rounded-[6px] bg-field px-2 text-tree-row text-ink outline-none"
          />
        )}
        {d.kind !== "alert" && (
          // dismisses remote browser dialog
          <Button tone="quiet" onClick={() => answerIt(false)}>
            {t("preview.cancel")}
          </Button>
        )}
        {/* accepts remote browser dialog */}
        <Button tone="accent" onClick={() => answerIt(true)}>
          {t("preview.ok")}
        </Button>
      </div>
    );
  }
  if (bar.kind === "mode_notice") {
    const text = t(`preview.${bar.code}`);
    const fallback = bar.code === "direct_fallback";
    return (
      <div className={row} data-preview-bar="notice" data-preview-notice={bar.code}>
        <Icon name={fallback ? "warning" : "info"} size={13} className={cx("shrink-0", fallback ? "text-orange" : "text-ink-3")} />
        <span className="line-clamp-2 min-w-0 flex-1 [overflow-wrap:anywhere]" title={text}>
          {text}
        </span>
        {fallback
          ? // dismisses fallback transport notice
            <IconButton icon="x" label={t("preview.dismiss")} size={24} iconSize={13} onClick={onClose} />
          : // returns from temporary stream action to direct preview
            <Button tone="secondary" className="touch-hit" onClick={onClose}>{t("preview.return_direct")}</Button>}
      </div>
    );
  }
  const text = bar.kind === "failed" ? t("preview.failed", { error: bar.error }) : bar.kind === "crashed" ? t("preview.crashed") : hasKey(`preview.notice_${bar.code}`) ? t(`preview.notice_${bar.code}`) : bar.code;
  return (
    <div className={row} data-preview-bar={bar.kind}>
      <Icon name="warning" size={13} className="shrink-0 text-orange" />
      <span className="min-w-0 flex-1 truncate" title={text}>
        {text}
      </span>
      {bar.kind !== "notice" && (
        // reloads crashed or failed preview tab
        <button type="button" onClick={() => send({ t: "reload" })} className="shrink-0 rounded-[6px] px-1.5 py-0.5 font-medium whitespace-nowrap text-accent-ink hover:bg-hover">
          {t("preview.reload")}
        </button>
      )}
      <IconButton icon="x" label={t("preview.dismiss")} size={24} iconSize={13} onClick={onClose} />
    </div>
  );
}
