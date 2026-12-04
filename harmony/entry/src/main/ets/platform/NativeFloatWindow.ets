import { display, floatView, window } from '@kit.ArkUI';
import { abilityAccessCtrl } from '@kit.AbilityKit';
import type { common, Permissions } from '@kit.AbilityKit';
import { deviceInfo } from '@kit.BasicServicesKit';
import type { ClientModel } from '../models/ClientModel';
import type { ResourceRow } from '../models/Wire';
import type {
  DetachedSubwindowOpenInput,
  DetachedWindowDescriptor,
  DetachedWindowKind,
  FloatViewRunState,
  FloatViewSizeLimits,
  MultiWindowSnapshot
} from '../core/MultiWindowState';
import {
  canOpenDetachedSubwindow,
  createInitialMultiWindowSnapshot,
  isDetachedOwnerStillValid,
  isTabletOr2in1Device,
  listActiveSubwindows,
  registerDetachedSubwindow,
  resolveFloatViewSizePx,
  resolveSubwindowGeometry,
  shouldStopFloatViewOnForget,
  subwindowNameForKind,
  subwindowsToCloseOnDisconnect,
  subwindowsToCloseOnForgetHub,
  subwindowsToCloseOnScopeChange,
  unregisterDetachedSubwindow
} from '../core/MultiWindowState';

export interface FloatViewHandle {
  setUIContext(path: string, storage?: LocalStorage): Promise<void>;
  setWindowSize(size: window.Size): Promise<void>;
  start(): Promise<void>;
  stop(): Promise<void>;
  restoreMainWindow(wantParameters?: Record<string, Object>): Promise<void>;
  onStateChange(cb: (info: floatView.FloatViewStateChangeInfo) => void): void;
  offStateChange(cb?: (info: floatView.FloatViewStateChangeInfo) => void): void;
}

export interface SubWindowHandle {
  loadContent(path: string, storage: LocalStorage): Promise<void>;
  resize(width: number, height: number): Promise<void>;
  moveWindowTo(x: number, y: number): Promise<void>;
  showWindow(): Promise<void>;
  destroyWindow(): Promise<void>;
  onSubWindowClose(cb: () => void): void;
  offSubWindowClose(cb?: () => void): void;
}

export interface DisplayMetricsPx {
  readonly widthPx: number;
  readonly heightPx: number;
  readonly density: number;
}

export interface FloatWindowPlatformAdapter {
  isSessionManagerAvailable(): boolean;
  isFloatViewEnabled(): boolean;
  getFloatViewLimits(): FloatViewSizeLimits | undefined;
  requestFloatViewPermission(context: common.Context): Promise<boolean>;
  createFloatView(context: common.UIAbilityContext): Promise<FloatViewHandle | undefined>;
  createSubWindow(stage: window.WindowStage, name: string): Promise<SubWindowHandle | undefined>;
  getDisplayMetrics(): DisplayMetricsPx;
  getDeviceType(): string;
  showMainWindow(stage: window.WindowStage): Promise<void>;
}

export interface OpenDetachedSubwindowRequest {
  readonly kind: DetachedWindowKind;
  readonly owner: ClientModel;
  readonly row: ResourceRow;
  readonly title?: string;
  readonly tab?: number;
  readonly windowWidthVp?: number;
}

export interface FloatPulseSummary {
  readonly hubId: string;
  readonly scope: string;
  readonly connected: boolean;
  readonly needsYou: number;
  readonly working: number;
  readonly unread: number;
  readonly topPendingTitle: string;
  readonly topPendingMachine: string;
  readonly topPendingSession: string;
}

export const DETACHED_WINDOW_PAGE_PATH: string = 'pages/DetachedWindowPage';

function safeCanIUse(syscap: string): boolean {
  try {
    return typeof canIUse === 'function' && canIUse(syscap);
  } catch (_) {
    return false;
  }
}

class WrappedFloatViewHandle implements FloatViewHandle {
  private readonly controller: floatView.FloatViewController;
  constructor(controller: floatView.FloatViewController) {
    this.controller = controller;
  }
  setUIContext(path: string, storage?: LocalStorage): Promise<void> {
    return this.controller.setUIContext(path, storage);
  }
  setWindowSize(size: window.Size): Promise<void> {
    return this.controller.setWindowSize(size);
  }
  start(): Promise<void> {
    return this.controller.start();
  }
  stop(): Promise<void> {
    return this.controller.stop();
  }
  restoreMainWindow(wantParameters?: Record<string, Object>): Promise<void> {
    return this.controller.restoreMainWindow(wantParameters);
  }
  onStateChange(cb: (info: floatView.FloatViewStateChangeInfo) => void): void {
    this.controller.onStateChange(cb);
  }
  offStateChange(cb?: (info: floatView.FloatViewStateChangeInfo) => void): void {
    this.controller.offStateChange(cb);
  }
}

class WrappedSubWindowHandle implements SubWindowHandle {
  private readonly win: window.Window;
  constructor(win: window.Window) {
    this.win = win;
  }
  loadContent(path: string, storage: LocalStorage): Promise<void> {
    return this.win.loadContent(path, storage);
  }
  resize(width: number, height: number): Promise<void> {
    return this.win.resize(width, height);
  }
  moveWindowTo(x: number, y: number): Promise<void> {
    return this.win.moveWindowTo(x, y);
  }
  showWindow(): Promise<void> {
    return this.win.showWindow();
  }
  destroyWindow(): Promise<void> {
    return this.win.destroyWindow();
  }
  onSubWindowClose(cb: () => void): void {
    try { this.win.on('subWindowClose', cb); } catch (_) {}
  }
  offSubWindowClose(cb?: () => void): void {
    try { this.win.off('subWindowClose', cb); } catch (_) {}
  }
}

function wrapFloatViewController(controller: floatView.FloatViewController): FloatViewHandle {
  return new WrappedFloatViewHandle(controller);
}

function wrapSubWindow(win: window.Window): SubWindowHandle {
  return new WrappedSubWindowHandle(win);
}

class DefaultFloatWindowPlatformAdapter implements FloatWindowPlatformAdapter {
  isSessionManagerAvailable(): boolean {
    return safeCanIUse('SystemCapability.Window.SessionManager');
  }

  isFloatViewEnabled(): boolean {
    if (!this.isSessionManagerAvailable()) return false;
    try {
      return typeof floatView?.isFloatViewEnabled === 'function' && floatView.isFloatViewEnabled();
    } catch (_) {
      return false;
    }
  }

  getFloatViewLimits(): FloatViewSizeLimits | undefined {
    try {
      if (typeof floatView?.getFloatViewLimits !== 'function') return undefined;
      const limits = floatView.getFloatViewLimits(floatView.FloatViewTemplateType.ROUNDED_RECTANGLE);
      if (!limits) return undefined;
      return {
        minWidth: limits.minSize?.width || 120,
        minHeight: limits.minSize?.height || 80,
        maxWidth: limits.maxSize?.width || 1200,
        maxHeight: limits.maxSize?.height || 900
      };
    } catch (_) {
      return undefined;
    }
  }

  async requestFloatViewPermission(context: common.Context): Promise<boolean> {
    try {
      const perm = 'ohos.permission.FLOAT_VIEW' as Permissions;
      const atManager = abilityAccessCtrl.createAtManager();
      const res = await atManager.requestPermissionsFromUser(context, [perm]);
      if (res && Array.isArray(res.authResults) && res.authResults.length > 0) {
        return res.authResults[0] === 0;
      }
      return true;
    } catch (_) {
      // Some platforms do not require/support user_grant dialog for FLOAT_VIEW; let start() decide.
      return true;
    }
  }

  async createFloatView(context: common.UIAbilityContext): Promise<FloatViewHandle | undefined> {
    if (!this.isFloatViewEnabled()) return undefined;
    try {
      const controller = await floatView.create({
        context: context,
        templateType: floatView.FloatViewTemplateType.ROUNDED_RECTANGLE,
        isConfirmOnClose: false
      });
      return wrapFloatViewController(controller);
    } catch (_) {
      return undefined;
    }
  }

  async createSubWindow(stage: window.WindowStage, name: string): Promise<SubWindowHandle | undefined> {
    try {
      const subWin = await stage.createSubWindow(name);
      return wrapSubWindow(subWin);
    } catch (_) {
      return undefined;
    }
  }

  getDisplayMetrics(): DisplayMetricsPx {
    try {
      const d = display.getDefaultDisplaySync();
      const metrics: DisplayMetricsPx = {
        widthPx: Number.isFinite(d.width) && d.width > 0 ? d.width : 1920,
        heightPx: Number.isFinite(d.height) && d.height > 0 ? d.height : 1080,
        density: Number.isFinite(d.densityPixels) && d.densityPixels > 0 ? d.densityPixels : 2.0
      };
      return metrics;
    } catch (_) {
      const fallback: DisplayMetricsPx = { widthPx: 1920, heightPx: 1080, density: 2.0 };
      return fallback;
    }
  }

  getDeviceType(): string {
    try {
      return deviceInfo?.deviceType || 'phone';
    } catch (_) {
      return 'phone';
    }
  }

  async showMainWindow(stage: window.WindowStage): Promise<void> {
    try {
      const main = stage.getMainWindowSync();
      await main.showWindow();
    } catch (_) {}
  }
}

/**
 * Coordinates API 26 `@ohos.window.floatView` Always-on-Top Live Fleet Pulse windows
 * and `windowStage.createSubWindow` multi-window detach (`Code` / `Terminal` / `ComputerScreen`).
 * All platform calls are guarded by capability checks and `try/catch` for compact phone safety.
 */
@ObservedV2
export class NativeFloatWindow {
  @Trace floatViewSupported: boolean = false;
  @Trace floatViewState: FloatViewRunState = 'idle';
  @Trace floatPulseActive: boolean = false;
  @Trace codeSubWindowOpen: boolean = false;
  @Trace terminalSubWindowOpen: boolean = false;
  @Trace screenSubWindowOpen: boolean = false;
  @Trace lastErrorCode: string = '';

  @Trace pulseHubId: string = '';
  @Trace pulseScope: string = '';
  @Trace pulseConnected: boolean = false;
  @Trace pulseNeedsYou: number = 0;
  @Trace pulseWorking: number = 0;
  @Trace pulseUnread: number = 0;
  @Trace pulseTopTitle: string = '';
  @Trace pulseTopMachine: string = '';
  @Trace pulseTopSession: string = '';

  private adapter: FloatWindowPlatformAdapter = new DefaultFloatWindowPlatformAdapter();
  private windowStage: window.WindowStage | undefined;
  private abilityContext: common.UIAbilityContext | undefined;
  private snapshot: MultiWindowSnapshot = createInitialMultiWindowSnapshot();
  private subWindows: Map<DetachedWindowKind, SubWindowHandle> = new Map();
  private subCloseCallbacks: Map<DetachedWindowKind, () => void> = new Map();
  private ownersByScope: Map<string, ClientModel> = new Map();
  private rowsByWindowKey: Map<string, ResourceRow> = new Map();
  private floatController: FloatViewHandle | undefined;
  private floatStateCb: ((info: floatView.FloatViewStateChangeInfo) => void) | undefined;
  private restoreHandler: ((routePayload?: Record<string, Object>) => void) | undefined;
  private openingFloat: boolean = false;
  private openingKinds: Set<DetachedWindowKind> = new Set();

  setAdapterForTest(adapter?: FloatWindowPlatformAdapter): void {
    this.adapter = adapter || new DefaultFloatWindowPlatformAdapter();
    this.refreshFloatSupport();
  }

  bindWindowStage(stage: window.WindowStage, context?: common.UIAbilityContext): void {
    this.windowStage = stage;
    if (context) this.abilityContext = context;
    this.refreshFloatSupport();
  }

  bindAbilityContext(context: common.UIAbilityContext): void {
    this.abilityContext = context;
    this.refreshFloatSupport();
  }

  unbindWindowStage(): void {
    this.windowStage = undefined;
  }

  setRestoreActionHandler(handler?: (routePayload?: Record<string, Object>) => void): void {
    this.restoreHandler = handler;
  }

  refreshFloatSupport(): boolean {
    let supported = false;
    try {
      supported = this.adapter.isFloatViewEnabled();
    } catch (_) {
      supported = false;
    }
    this.floatViewSupported = supported;
    if (!supported && this.floatViewState === 'idle') {
      this.floatViewState = 'unsupported';
    } else if (supported && this.floatViewState === 'unsupported') {
      this.floatViewState = 'idle';
    }
    return supported;
  }

  isPCOrTablet(): boolean {
    return isTabletOr2in1Device(this.adapter.getDeviceType());
  }

  hasWindowStage(): boolean {
    return !!this.windowStage;
  }

  currentSnapshot(): MultiWindowSnapshot {
    return this.snapshot;
  }

  private syncKindFlags(): void {
    this.codeSubWindowOpen = !!this.snapshot.activeSubwindows['code'];
    this.terminalSubWindowOpen = !!this.snapshot.activeSubwindows['terminal'];
    this.screenSubWindowOpen = !!this.snapshot.activeSubwindows['screen'];
  }

  private windowRowKey(kind: DetachedWindowKind, scope: string, machineId: string, sessionId: string): string {
    return [kind, scope, machineId, sessionId].join('|');
  }

  registerOwner(owner: ClientModel): void {
    const scope = typeof owner.scope === 'function' ? owner.scope() : '';
    if (scope) {
      this.ownersByScope.set(scope, owner);
    }
  }

  resolveOwner(scope: string, expectedHubId: string): ClientModel | undefined {
    const owner = this.ownersByScope.get(scope);
    if (!owner) return undefined;
    if (!isDetachedOwnerStillValid(
      expectedHubId,
      scope,
      owner.profile?.id || '',
      owner.scope(),
      owner.connected,
      owner.demo
    )) {
      return undefined;
    }
    return owner;
  }

  resolveDetachedRow(
    kind: DetachedWindowKind,
    scope: string,
    machineId: string,
    sessionId: string
  ): ResourceRow | undefined {
    const cached = this.rowsByWindowKey.get(this.windowRowKey(kind, scope, machineId, sessionId));
    if (cached) return cached;
    const owner = this.ownersByScope.get(scope);
    if (!owner) return undefined;
    if (kind === 'screen') {
      return owner.machines.concat(owner.directoryMachines).find((m: ResourceRow) => m.id === machineId);
    }
    return owner.sessions.concat(owner.directorySessions).find((s: ResourceRow) =>
      s.machine === machineId && (s.session || s.id) === sessionId
    );
  }

  updatePulseSummary(summary: FloatPulseSummary): void {
    this.pulseHubId = summary.hubId;
    this.pulseScope = summary.scope;
    this.pulseConnected = summary.connected;
    this.pulseNeedsYou = summary.needsYou;
    this.pulseWorking = summary.working;
    this.pulseUnread = summary.unread;
    this.pulseTopTitle = summary.topPendingTitle;
    this.pulseTopMachine = summary.topPendingMachine;
    this.pulseTopSession = summary.topPendingSession;
  }

  async openFloatPulse(summary?: FloatPulseSummary): Promise<boolean> {
    if (summary) {
      this.updatePulseSummary(summary);
    }
    if (this.openingFloat) return false;
    if (!this.abilityContext) {
      this.lastErrorCode = 'float_no_context';
      return false;
    }
    if (!this.refreshFloatSupport()) {
      this.lastErrorCode = 'float_unsupported';
      return false;
    }
    if (!this.pulseHubId && !this.pulseScope) {
      this.lastErrorCode = 'float_no_profile';
      return false;
    }
    if (this.floatController && (this.floatViewState === 'running' || this.floatViewState === 'hidden')) {
      return true;
    }

    this.openingFloat = true;
    this.lastErrorCode = '';
    try {
      const granted = await this.adapter.requestFloatViewPermission(this.abilityContext);
      if (!granted) {
        this.lastErrorCode = 'float_permission_denied';
        return false;
      }
      const controller = await this.adapter.createFloatView(this.abilityContext);
      if (!controller) {
        this.lastErrorCode = 'float_create_failed';
        return false;
      }
      this.floatController = controller;
      const stateCb = (info: floatView.FloatViewStateChangeInfo): void => {
        this.handleFloatStateChange(info);
      };
      this.floatStateCb = stateCb;
      controller.onStateChange(stateCb);

      const storage = new LocalStorage();
      storage.setOrCreate('mode', 'float_pulse');
      storage.setOrCreate('hubId', this.pulseHubId);
      storage.setOrCreate('scope', this.pulseScope);
      storage.setOrCreate('title', 'Live Fleet Pulse');
      await controller.setUIContext(DETACHED_WINDOW_PAGE_PATH, storage);
      const metrics = this.adapter.getDisplayMetrics();
      const limits = this.adapter.getFloatViewLimits();
      const targetSize = resolveFloatViewSizePx(limits, metrics.density);
      try {
        await controller.setWindowSize({ width: targetSize.widthPx, height: targetSize.heightPx });
      } catch (_) {}

      await controller.start();
      this.setFloatState('running', this.pulseScope, this.pulseHubId);
      return true;
    } catch (_) {
      this.lastErrorCode = 'float_start_failed';
      await this.closeFloatPulse();
      return false;
    } finally {
      this.openingFloat = false;
    }
  }

  private setFloatState(state: FloatViewRunState, scope: string = '', hubId: string = ''): void {
    this.floatViewState = state;
    this.floatPulseActive = state === 'running' || state === 'hidden';
    this.snapshot = {
      activeSubwindows: this.snapshot.activeSubwindows,
      floatViewState: state,
      floatViewScope: state === 'running' || state === 'hidden' ? scope : '',
      floatViewHubId: state === 'running' || state === 'hidden' ? hubId : '',
      statusBar: this.snapshot.statusBar
    };
  }

  private handleFloatStateChange(info: floatView.FloatViewStateChangeInfo): void {
    const s = info?.state;
    if (s === floatView.FloatViewState.STARTED || s === floatView.FloatViewState.IN_SIDEBAR || s === floatView.FloatViewState.IN_FLOATING_BALL) {
      this.setFloatState('running', this.pulseScope, this.pulseHubId);
    } else if (s === floatView.FloatViewState.HIDDEN) {
      this.setFloatState('hidden', this.pulseScope, this.pulseHubId);
    } else if (s === floatView.FloatViewState.STOPPED || s === floatView.FloatViewState.ERROR) {
      this.cleanupFloatControllerRefs();
      this.setFloatState(this.floatViewSupported ? 'idle' : 'unsupported');
    }
  }

  private cleanupFloatControllerRefs(): void {
    const ctrl = this.floatController;
    const cb = this.floatStateCb;
    this.floatController = undefined;
    this.floatStateCb = undefined;
    if (ctrl) {
      try { ctrl.offStateChange(cb); } catch (_) {}
    }
  }

  async closeFloatPulse(): Promise<void> {
    const ctrl = this.floatController;
    this.cleanupFloatControllerRefs();
    if (ctrl) {
      try { await ctrl.stop(); } catch (_) {}
    }
    this.setFloatState(this.floatViewSupported ? 'idle' : 'unsupported');
  }

  async toggleFloatPulse(summary?: FloatPulseSummary): Promise<boolean> {
    if (this.floatPulseActive) {
      await this.closeFloatPulse();
      return false;
    }
    return await this.openFloatPulse(summary);
  }

  async focusMainWindow(routePayload?: Record<string, Object>): Promise<void> {
    if (this.floatController && this.floatPulseActive) {
      try {
        await this.floatController.restoreMainWindow(routePayload);
      } catch (_) {}
    }
    if (this.windowStage) {
      await this.adapter.showMainWindow(this.windowStage);
    }
    if (this.restoreHandler) {
      try {
        this.restoreHandler(routePayload);
      } catch (_) {}
    }
  }

  async openSubWindow(request: OpenDetachedSubwindowRequest): Promise<boolean> {
    const kind = request.kind;
    if (this.openingKinds.has(kind)) return false;
    if (!this.windowStage) {
      this.lastErrorCode = 'subwindow_no_stage';
      return false;
    }
    const owner = request.owner;
    const row = request.row;
    const scope = owner.scope();
    const hubId = owner.profile?.id || (owner.demo ? 'demo' : '');
    const manager = owner.profile?.manager || row.manager || '';
    const machineId = kind === 'screen' ? row.id : row.machine;
    const sessionId = kind === 'screen' ? '' : (row.session || row.id);

    const openInput: DetachedSubwindowOpenInput = {
      hubId: hubId,
      scope: scope,
      connected: owner.connected,
      demo: owner.demo,
      machineId: machineId,
      sessionId: sessionId,
      windowWidthVp: request.windowWidthVp || 1280,
      isPCOrTablet: this.isPCOrTablet()
    };
    if (!canOpenDetachedSubwindow(kind, openInput)) {
      this.lastErrorCode = 'subwindow_ineligible';
      return false;
    }

    this.openingKinds.add(kind);
    this.lastErrorCode = '';
    try {
      // Tear down any previous subwindow of the same kind before creating a fresh bound window.
      if (this.subWindows.has(kind)) {
        await this.closeSubWindow(kind);
      }
      this.registerOwner(owner);
      this.rowsByWindowKey.set(this.windowRowKey(kind, scope, machineId, sessionId), row);

      const windowName = subwindowNameForKind(kind);
      const subWin = await this.adapter.createSubWindow(this.windowStage, windowName);
      if (!subWin) {
        this.lastErrorCode = 'subwindow_create_failed';
        return false;
      }

      const tab = typeof request.tab === 'number' ? request.tab : (kind === 'terminal' ? 2 : 0);
      const title = (request.title || row.title || row.id || 'Persona').trim();
      const storage = new LocalStorage();
      storage.setOrCreate('mode', kind);
      storage.setOrCreate('hubId', hubId);
      storage.setOrCreate('manager', manager);
      storage.setOrCreate('scope', scope);
      storage.setOrCreate('machineId', machineId);
      storage.setOrCreate('sessionId', sessionId);
      storage.setOrCreate('title', title);
      storage.setOrCreate('tab', tab);
      storage.setOrCreate('windowName', windowName);

      try {
        await subWin.loadContent(DETACHED_WINDOW_PAGE_PATH, storage);
      } catch (_) {
        try { await subWin.destroyWindow(); } catch (_) {}
        this.lastErrorCode = 'subwindow_load_failed';
        return false;
      }

      const metrics = this.adapter.getDisplayMetrics();
      const geom = resolveSubwindowGeometry(kind, metrics.widthPx, metrics.heightPx, metrics.density);
      try { await subWin.resize(geom.widthPx, geom.heightPx); } catch (_) {}
      try { await subWin.moveWindowTo(geom.xPx, geom.yPx); } catch (_) {}

      const closeCb = (): void => {
        this.handleNativeSubWindowClosed(kind);
      };
      this.subCloseCallbacks.set(kind, closeCb);
      subWin.onSubWindowClose(closeCb);

      await subWin.showWindow();

      const desc: DetachedWindowDescriptor = {
        kind: kind,
        windowName: windowName,
        hubId: hubId,
        manager: manager,
        scope: scope,
        machineId: machineId,
        sessionId: sessionId,
        title: title,
        tab: tab,
        openedAtMs: Date.now()
      };
      this.subWindows.set(kind, subWin);
      this.snapshot = registerDetachedSubwindow(this.snapshot, desc);
      this.syncKindFlags();
      return true;
    } catch (_) {
      this.lastErrorCode = 'subwindow_open_failed';
      await this.closeSubWindow(kind);
      return false;
    } finally {
      this.openingKinds.delete(kind);
    }
  }

  private handleNativeSubWindowClosed(kind: DetachedWindowKind): void {
    const win = this.subWindows.get(kind);
    const cb = this.subCloseCallbacks.get(kind);
    if (win) {
      win.offSubWindowClose(cb);
    }
    this.subWindows.delete(kind);
    this.subCloseCallbacks.delete(kind);
    this.snapshot = unregisterDetachedSubwindow(this.snapshot, kind);
    this.syncKindFlags();
  }

  async closeSubWindow(kind: DetachedWindowKind): Promise<void> {
    const win = this.subWindows.get(kind);
    const cb = this.subCloseCallbacks.get(kind);
    this.subWindows.delete(kind);
    this.subCloseCallbacks.delete(kind);
    if (win) {
      win.offSubWindowClose(cb);
      try { await win.destroyWindow(); } catch (_) {}
    }
    this.snapshot = unregisterDetachedSubwindow(this.snapshot, kind);
    this.syncKindFlags();
  }

  async toggleSubWindow(request: OpenDetachedSubwindowRequest): Promise<boolean> {
    const existing = this.snapshot.activeSubwindows[request.kind];
    if (existing) {
      await this.closeSubWindow(request.kind);
      return false;
    }
    return await this.openSubWindow(request);
  }

  async closeAllSubWindows(): Promise<void> {
    const open = listActiveSubwindows(this.snapshot);
    for (const desc of open) {
      await this.closeSubWindow(desc.kind);
    }
    for (const kind of Array.from(this.subWindows.keys())) {
      await this.closeSubWindow(kind);
    }
    this.rowsByWindowKey.clear();
    this.syncKindFlags();
  }

  async reconcileScope(nextScope: string, nextHubId: string, connectedOrDemo: boolean): Promise<void> {
    if (!connectedOrDemo) {
      const toClose = subwindowsToCloseOnDisconnect(this.snapshot, nextHubId, nextScope, false);
      for (const desc of toClose) {
        await this.closeSubWindow(desc.kind);
      }
      return;
    }
    const stale = subwindowsToCloseOnScopeChange(this.snapshot, nextScope, nextHubId);
    for (const desc of stale) {
      await this.closeSubWindow(desc.kind);
    }
  }

  syncFromModel(model: ClientModel): void {
    this.registerOwner(model);
    const scope = typeof model.scope === 'function' ? model.scope() : '';
    const hubId = model.profile?.id || (model.demo ? 'demo' : '');
    const stillActive = model.connected || model.demo;
    if (!stillActive) {
      const toClose = subwindowsToCloseOnDisconnect(this.snapshot, hubId, scope, false);
      for (const desc of toClose) {
        this.closeSubWindow(desc.kind).catch(() => {});
      }
    } else {
      const stale = subwindowsToCloseOnScopeChange(this.snapshot, scope, hubId);
      for (const desc of stale) {
        this.closeSubWindow(desc.kind).catch(() => {});
      }
    }
  }

  async forgetProfile(hubId: string): Promise<void> {
    const cleanId = (hubId || '').trim();
    if (!cleanId) return;
    const toClose = subwindowsToCloseOnForgetHub(this.snapshot, cleanId);
    for (const desc of toClose) {
      await this.closeSubWindow(desc.kind);
    }
    if (shouldStopFloatViewOnForget(this.snapshot, cleanId)) {
      await this.closeFloatPulse();
    }
    for (const key of Array.from(this.ownersByScope.keys())) {
      const owner = this.ownersByScope.get(key);
      if (owner && (owner.profile?.id === cleanId || !owner.profile?.id)) {
        this.ownersByScope.delete(key);
      }
    }
  }

  async shutdown(): Promise<void> {
    await this.closeAllSubWindows();
    await this.closeFloatPulse();
    this.ownersByScope.clear();
    this.rowsByWindowKey.clear();
    this.restoreHandler = undefined;
    this.windowStage = undefined;
    this.abilityContext = undefined;
    this.snapshot = createInitialMultiWindowSnapshot();
    this.syncKindFlags();
  }
}

export const nativeFloatWindow: NativeFloatWindow = new NativeFloatWindow();
