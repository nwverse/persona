import native from 'libpersona_core_ohos.so';
import type { Action, ChatPatch, CoreConfig, Effect, LaunchPatch, SyncCommand, SyncReply } from './rustcore/WireTypes';
import {
  decodeChatPatch, decodeEffect, decodeLaunchPatch, decodeSyncReply, encodeAction, encodeCoreConfig, encodeSyncCommand
} from '../generated/Wire';

export type SyncExecutor = (handle: number, bytes: Uint8Array) => Promise<Uint8Array>;

export interface CoreHost {
  changed(version: number): void;
  changedChat?(chat: string, version: number): void;
  run(effect: Effect): void;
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

  /** The executor must run the blocking registry call off the UI thread. Never publish a retired reply. */
  async sync(command: SyncCommand, execute: SyncExecutor): Promise<SyncReply> {
    const handle = this.handle;
    if (handle === null) throw new Error('core is closed');
    const bytes = await execute(handle, encodeSyncCommand(command));
    if (this.handle !== handle) throw new Error('core is closed');
    return decodeSyncReply(bytes);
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

  /** Tests and shutdown only; never wait for this on the UI thread. */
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
