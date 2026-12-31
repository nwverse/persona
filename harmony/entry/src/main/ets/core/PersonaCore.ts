import native from 'libpersona_core_ohos.so';
import type { Action, ChatPatch, CoreConfig, Effect, LaunchPatch } from './rustcore/WireTypes';
import { decodeChatPatch, decodeEffect, decodeLaunchPatch, encodeAction, encodeCoreConfig } from '../generated/Wire';

export interface CoreHost {
  changed(version: number): void;
  changedChat?(chat: string, version: number): void;
  run(effect: Effect): void;
}

export interface BorrowedCorePort {
  dispatch(action: Action): boolean;
  drain(chat: string): ChatPatch | null;
  drainLaunch(scope: string): LaunchPatch | null;
  flush(timeoutMillis: number): boolean;
}

/** The only ArkTS owner of a NAPI runtime handle. Transport remains in the native client. */
export class PersonaCore {
  private handle: number | null = null;

  open(host: CoreHost, config?: CoreConfig): void {
    if (this.handle !== null) throw new Error('core is already open');
    const bytes = config ? encodeCoreConfig(config) : native.coreConfig();
    if (host.changedChat) {
      this.handle = native.coreCreateWithChat(bytes, host.changed, host.changedChat,
        (bytes: Uint8Array): void => host.run(decodeEffect(bytes)));
    } else {
      this.handle = native.coreCreate(bytes, host.changed,
        (bytes: Uint8Array): void => host.run(decodeEffect(bytes)));
    }
  }

  /** Taskpool passes only a registry number, never the owning object or its NAPI callbacks. */
  async withWorkerHandle<T>(work: (handle: number) => Promise<T>): Promise<T> {
    if (this.handle === null) throw new Error('core is closed');
    return work(this.handle);
  }

  /** The serialized storage owner retains close responsibility if the taskpool refuses the join. */
  async closeOnWorker(join: (handle: number) => Promise<void>): Promise<void> {
    const handle = this.handle;
    if (handle === null) return;
    await join(handle);
    this.handle = null;
  }

  static joinWorker(handle: number): void { native.coreClose(handle); }

  /** The registry leases each call. This borrowed view has no open/close authority. */
  static workerPort(handle: number): BorrowedCorePort {
    const view = new PersonaCore();
    view.handle = handle;
    return view;
  }

  dispatch(action: Action): boolean {
    const handle = this.handle;
    if (handle === null) return false;
    return native.coreDispatch(handle, encodeAction(action));
  }

  drain(chat: string): ChatPatch | null {
    const handle = this.handle;
    if (handle === null) return null;
    return decodeChatPatch(native.coreDrain(handle, chat));
  }

  drainLaunch(scope: string): LaunchPatch | null {
    const handle = this.handle;
    if (handle === null) return null;
    return decodeLaunchPatch(native.coreDrainLaunch(handle, scope));
  }

  /** Tests, background storage and shutdown only; never wait for this on the UI thread. */
  flush(timeoutMillis: number): boolean {
    const handle = this.handle;
    return handle !== null && native.coreFlush(handle, timeoutMillis);
  }

  close(): void {
    const handle = this.handle;
    if (handle === null) return;
    this.handle = null;
    native.coreClose(handle);
  }
}
