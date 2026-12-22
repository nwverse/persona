import { hilog } from '@kit.PerformanceAnalysisKit';
import { bundleManager } from '@kit.AbilityKit';
import { BackupExtensionAbility, type BundleVersion, fileIo } from '@kit.CoreFileKit';
import { preferences } from '@kit.ArkData';
import { util } from '@kit.ArkTS';
import {
  BACKUP_MANIFEST_FILENAME,
  BACKUP_MANIFEST_MAX_BYTES,
  BACKUP_MANIFEST_TMP_FILENAME,
  BACKUP_SAFE_PREF_STORES,
  type BackupPrimitiveValue,
  buildBackupExtensionResultJson,
  parseAndValidateBackupManifestForRestore,
  resolveSafeBackupFilePath,
  sanitizeBackupManifestForExport
} from '../core/BackupMigrationPolicy';

const DOMAIN: number = 0x0000;
const TAG: string = 'PersonaBackup';

type ManifestReadStatus = 'ok' | 'missing' | 'empty' | 'too_large' | 'io_error';

interface ManifestReadResult {
  status: ManifestReadStatus;
  content: string;
}

interface StoreReadResult {
  stores: Record<string, Record<string, Object>>;
  failedStores: number;
}

/**
 * Privacy-safe `BackupExtensionAbility`.
 * Exports and restores ONLY positive-allowlisted UI preference keys from allowlisted stores via
 * a bounded, secret-scrubbed UTF-8 JSON manifest (`<= 64 KiB`). Never backs up credentials,
 * databases, recordings, attachments, or demo/health/widget caches, and never logs pref values.
 */
export default class EntryBackupAbility extends BackupExtensionAbility {
  private resolveInstalledVersionCode(): number {
    try {
      const info = bundleManager.getBundleInfoForSelfSync(bundleManager.BundleFlag.GET_BUNDLE_INFO_DEFAULT);
      const ver = info?.versionCode;
      if (typeof ver === 'number' && Number.isSafeInteger(ver) && ver > 0) {
        return ver;
      }
    } catch (_) {}
    return 0;
  }

  private async readAllowlistedStores(): Promise<StoreReadResult> {
    const out: Record<string, Record<string, Object>> = {};
    let failedStores = 0;
    for (let i = 0; i < BACKUP_SAFE_PREF_STORES.length; i++) {
      const storeName = BACKUP_SAFE_PREF_STORES[i];
      try {
        const store = await preferences.getPreferences(this.context, storeName);
        const all = await store.getAll();
        if (all && typeof all === 'object' && !Array.isArray(all)) {
          out[storeName] = all as Record<string, Object>;
        } else {
          failedStores++;
        }
      } catch (_) {
        failedStores++;
      }
    }
    return { stores: out, failedStores: failedStores };
  }

  private unlinkQuietly(filePath: string): void {
    try {
      if (filePath && fileIo.accessSync(filePath)) {
        fileIo.unlinkSync(filePath);
      }
    } catch (_) {}
  }

  private writeFileAtomically(targetPath: string, tmpPath: string, content: string): void {
    let file: fileIo.File | undefined = undefined;
    try {
      // Remove any stale temp file before starting the write.
      this.unlinkQuietly(tmpPath);
      const encoder = new util.TextEncoder();
      const bytes = encoder.encodeInto(content);
      file = fileIo.openSync(tmpPath, fileIo.OpenMode.CREATE | fileIo.OpenMode.READ_WRITE | fileIo.OpenMode.TRUNC);
      let offset = 0;
      while (offset < bytes.byteLength) {
        const sliceBuf = bytes.buffer.slice(
          bytes.byteOffset + offset,
          bytes.byteOffset + bytes.byteLength
        );
        const written = fileIo.writeSync(file.fd, sliceBuf);
        if (typeof written !== 'number' || !Number.isSafeInteger(written) || written <= 0 || written > sliceBuf.byteLength) {
          throw new Error('backup_incomplete_write');
        }
        offset += written;
      }
      fileIo.fsyncSync(file.fd);
      fileIo.closeSync(file);
      file = undefined;
      fileIo.renameSync(tmpPath, targetPath);
      this.unlinkQuietly(tmpPath);
    } catch (_) {
      if (file !== undefined) {
        try {
          fileIo.closeSync(file);
        } catch (_) {}
      }
      this.unlinkQuietly(tmpPath);
      throw new Error('backup_write_failed');
    }
  }

  private readManifestSafely(targetPath: string): ManifestReadResult {
    try {
      if (!fileIo.accessSync(targetPath)) {
        return { status: 'missing', content: '' };
      }
      const stat = fileIo.statSync(targetPath);
      if (!stat || typeof stat.size !== 'number' || !Number.isFinite(stat.size)) {
        return { status: 'io_error', content: '' };
      }
      if (stat.size <= 0) {
        return { status: 'empty', content: '' };
      }
      if (stat.size > BACKUP_MANIFEST_MAX_BYTES) {
        return { status: 'too_large', content: '' };
      }
      const content = fileIo.readTextSync(targetPath, { length: stat.size });
      if (typeof content !== 'string' || !content.trim()) {
        return { status: 'empty', content: '' };
      }
      if (new util.TextEncoder().encodeInto(content).byteLength !== stat.size || content.includes('\uFFFD')) {
        return { status: 'io_error', content: '' };
      }
      return { status: 'ok', content: content };
    } catch (_) {
      return { status: 'io_error', content: '' };
    }
  }

  // Only the named file in application filesDir is in backup_config.includes.
  // fullBackupOnly unpacks it below backupDir/restore, never over live stores.
  private manifestDirectory(restoring: boolean): string {
    const staging = this.context?.backupDir || '';
    if (!resolveSafeBackupFilePath(staging, BACKUP_MANIFEST_FILENAME)) return '';
    // Older extension contexts supplied only a staging directory.
    if (!this.context.getApplicationContext) return staging;
    const files = this.context.getApplicationContext().filesDir;
    if (files !== '/data/storage/el2/base/files') return '';
    return restoring ? staging.replace(/\/+$/, '') + '/restore' + files : files;
  }

  private cleanupTempFiles(): void {
    try {
      const backupDir = this.manifestDirectory(false);
      const tmpPath = resolveSafeBackupFilePath(backupDir, BACKUP_MANIFEST_TMP_FILENAME);
      this.unlinkQuietly(tmpPath);
    } catch (_) {}
  }

  async onBackup(): Promise<void> {
    await this.onBackupEx('');
  }

  async onBackupEx(_backupInfo: string): Promise<string> {
    try {
      const backupDir = this.manifestDirectory(false);
      const targetPath = resolveSafeBackupFilePath(backupDir, BACKUP_MANIFEST_FILENAME);
      const tmpPath = resolveSafeBackupFilePath(backupDir, BACKUP_MANIFEST_TMP_FILENAME);
      if (!targetPath || !tmpPath) {
        return buildBackupExtensionResultJson(-1, 'invalid_backup_dir');
      }
      const readResult = await this.readAllowlistedStores();
      if (readResult.failedStores > 0) {
        // Never overwrite a known-good manifest with a partial export.
        return buildBackupExtensionResultJson(-1, 'backup_read_incomplete');
      }
      const installedVer = this.resolveInstalledVersionCode();
      if (installedVer <= 0) {
        return buildBackupExtensionResultJson(-1, 'installed_version_unavailable');
      }
      const exported = sanitizeBackupManifestForExport(readResult.stores, Date.now(), installedVer);
      this.writeFileAtomically(targetPath, tmpPath, exported.json);
      hilog.info(
        DOMAIN,
        TAG,
        'backup ok stores=%{public}d keys=%{public}d skipped=%{public}d',
        exported.exportedStores,
        exported.exportedKeys,
        exported.skippedKeys
      );
      return buildBackupExtensionResultJson(0, 'ok');
    } catch (_) {
      this.cleanupTempFiles();
      return buildBackupExtensionResultJson(-1, 'backup_failed');
    }
  }

  private async applySettings(store: preferences.Preferences, entries: Record<string, BackupPrimitiveValue>): Promise<number> {
    let before: Record<string, preferences.ValueType>;
    try {
      before = await store.getAll() as Record<string, preferences.ValueType>;
    } catch (_) {
      throw new Error('restore_read_failed');
    }
    if (!before || typeof before !== 'object' || Array.isArray(before)) throw new Error('invalid_preferences');
    const changed = Object.keys(entries).filter((key: string): boolean => before[key] !== entries[key]);
    if (changed.length === 0) return 0;
    let written = 0;
    try {
      for (const key of changed) {
        await store.put(key, entries[key]);
        written++;
      }
      await store.flush();
      return written;
    } catch (_) {
      // A failed flush still mutates the shared Preferences cache. Undo just
      // this attempt so a retry cannot mistake those values for durable writes.
      for (let i = 0; i < written; i++) {
        const key = changed[i];
        try {
          if (await store.get(key, '') !== entries[key]) continue;
          if (before[key] === undefined) await store.delete(key);
          else await store.put(key, before[key]);
        } catch (_) {}
      }
      throw new Error('restore_write_failed');
    }
  }

  async onRestore(bundleVersion: BundleVersion): Promise<void> {
    await this.onRestoreEx(bundleVersion, '');
  }

  // The legacy and extended callbacks can overlap. Serialize the comparisons
  // with the writes so neither observes a second restore's unflushed cache.
  private restoreQueue: Promise<void> = Promise.resolve();

  onRestoreEx(bundleVersion: BundleVersion, _restoreInfo: string): Promise<string> {
    const sourceCode = bundleVersion?.code ?? 0;
    const result = this.restoreQueue.then((): Promise<string> => this.restoreManifest(sourceCode));
    this.restoreQueue = result.then((): void => {}, (): void => {});
    return result;
  }

  private async restoreManifest(sourceCode: number): Promise<string> {
    try {
      const backupDir = this.manifestDirectory(true);
      const targetPath = resolveSafeBackupFilePath(backupDir, BACKUP_MANIFEST_FILENAME);
      if (!targetPath) {
        return buildBackupExtensionResultJson(-1, 'invalid_backup_dir');
      }
      const readResult = this.readManifestSafely(targetPath);
      if (readResult.status === 'missing') {
        return buildBackupExtensionResultJson(0, 'no_manifest');
      }
      if (readResult.status !== 'ok') {
        hilog.info(DOMAIN, TAG, 'restore manifest error status=%{public}s', readResult.status);
        return buildBackupExtensionResultJson(
          -1,
          readResult.status === 'too_large'
            ? 'manifest_too_large'
            : readResult.status === 'empty'
              ? 'empty_manifest'
              : 'manifest_read_error'
        );
      }
      const installedVer = this.resolveInstalledVersionCode();
      if (installedVer <= 0) {
        hilog.info(DOMAIN, TAG, 'restore rejected reason=installed_version_unavailable');
        return buildBackupExtensionResultJson(-1, 'installed_version_unavailable');
      }
      const validation = parseAndValidateBackupManifestForRestore(
        readResult.content,
        installedVer,
        Date.now(),
        sourceCode
      );
      if (!validation.ok) {
        hilog.info(DOMAIN, TAG, 'restore rejected reason=%{public}s', validation.reason);
        return buildBackupExtensionResultJson(-1, validation.reason);
      }
      const storeNames = Object.keys(validation.entries);
      let appliedKeys = 0;
      let failedStores = 0;
      for (let i = 0; i < storeNames.length; i++) {
        const storeName = storeNames[i];
        const kv = validation.entries[storeName];
        try {
          const store = await preferences.getPreferences(this.context, storeName);
          appliedKeys += await this.applySettings(store, kv);
        } catch (_) {
          failedStores++;
        }
      }
      if (failedStores > 0) {
        hilog.info(
          DOMAIN,
          TAG,
          'restore incomplete applied=%{public}d failedStores=%{public}d rejected=%{public}d',
          appliedKeys,
          failedStores,
          validation.rejectedKeys
        );
        return buildBackupExtensionResultJson(
          -1,
          appliedKeys > 0 ? 'partial_restore' : 'restore_failed'
        );
      }
      hilog.info(
        DOMAIN,
        TAG,
        'restore ok stores=%{public}d applied=%{public}d rejected=%{public}d',
        validation.acceptedStores,
        appliedKeys,
        validation.rejectedKeys
      );
      return buildBackupExtensionResultJson(0, 'ok');
    } catch (_) {
      return buildBackupExtensionResultJson(-1, 'restore_failed');
    }
  }

  async onRelease(_scenario: number): Promise<void> {
    this.cleanupTempFiles();
    await Promise.resolve();
  }
}
