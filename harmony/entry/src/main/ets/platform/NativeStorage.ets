import { taskpool } from '@kit.ArkTS';
import { fileIo } from '@kit.CoreFileKit';
import type { BusinessError } from '@kit.BasicServicesKit';
import { PersonaCore } from '../core/PersonaCore';
import { executeStorageBatch, storageDiagnostic } from '../core/CoreStorageDriver';
import type { StorageBatch, StorageCoreClient } from '../core/CoreStorageDriver';

@Concurrent
async function execute(handle: number, batch: StorageBatch): Promise<string> {
  return executeStorageBatch(PersonaCore.workerPort(handle), batch);
}

@Concurrent
function joinStorage(handle: number): void {
  PersonaCore.joinWorker(handle);
}

/** The handle and its callbacks live in the ability. Encoding, waiting and draining run only in taskpool. */
export class NativeStorage implements StorageCoreClient {
  private core: PersonaCore = new PersonaCore();
  private rejected: boolean = false;

  constructor() {
    this.core.open({
      changed: (): void => { /* The task drains once after its own queue barrier. */ },
      run: (): void => {
        this.rejected = true;
        storageDiagnostic('rejected');
      }
    });
  }

  async execute(batch: StorageBatch): Promise<string> {
    if (this.rejected) throw new Error('storage_rejected');
    return this.core.withWorkerHandle(async (handle: number): Promise<string> => {
      return await taskpool.execute(new taskpool.Task(execute, handle, batch)) as string;
    });
  }

  async close(): Promise<void> {
    await this.core.closeOnWorker(async (handle: number): Promise<void> => {
      await taskpool.execute(new taskpool.Task(joinStorage, handle));
    });
  }
}

async function removeTree(path: string, depth: number): Promise<void> {
  try {
    const stat = await fileIo.lstat(path);
    if (!stat.isDirectory() || stat.isSymbolicLink()) {
      await fileIo.unlink(path);
      return;
    }
    // Hub / manager / chats. Never follow a link or escape the owned subtree on a malformed entry.
    if (depth > 2) throw new Error('cache_unavailable');
    for (const name of await fileIo.listFile(path)) {
      if (!name || name === '.' || name === '..' || name.includes('/') || name.includes('\\')) throw new Error('cache_unavailable');
      await removeTree(path + '/' + name, depth + 1);
    }
    await fileIo.rmdir(path);
  } catch (error) {
    // Another cache eviction may remove any one child. Its siblings still need cleaning.
    if ((error as BusinessError).code !== 13900002) throw error as Error;
  }
}

export async function eraseCoreDirectory(path: string): Promise<void> {
  try { await removeTree(path, 0); } catch (_) {
    storageDiagnostic('erase');
    throw new Error('cache_unavailable');
  }
}
