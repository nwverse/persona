import { hilog } from '@kit.PerformanceAnalysisKit';
import { BackupExtensionAbility, BundleVersion, fileIo } from '@kit.CoreFileKit';
import { preferences } from '@kit.ArkData';
import {
  BACKUP_MANIFEST_FILENAME,
  BACKUP_MANIFEST_MAX_BYTES,
  BACKUP_MANIFEST_TMP_FILENAME,
  BACKUP_SAFE_PREF_STORES,
  buildBackupExtensionResultJson,
  parseAndValidateBackupManifestForRestore,
  resolveSafeBackupFilePath,
  sanitizeBackupManifestForExport
} from '../core/BackupMigrationPolicy';

const DOMAIN: number = 0x0000;
const TAG: string = 'PersonaBackup';

/**
 * Privacy-safe `BackupExtensionAbility` (Wave 76).
 * Exports and restores ONLY allowlisted UI preference stores via a bounded, secret-scrubbed
 * JSON manifest (`<= 64 KiB`). Never backs up credentials, databases, recordings, attachments,
 * or demo/health/widget caches, and never logs preference values.
 */
export default class EntryBackupAbility extends BackupExtensionAbility {
  private async readAllowlistedStores(): Promise<Record<string, Record<string, Object>>> {
    const out: Record<string, Record<string, Object>> = {};
    for (let i = 0; i < BACKUP_SAFE_PREF_STORES.length; i++) {
      const storeName = BACKUP_SAFE_PREF_STORES[i];
      try {
        const store = await preferences.getPreferences(this.context, storeName);
        const all = await store.getAll();
        if (all && typeof all === 'object' && !Array.isArray(all)) {
          out[storeName] = all as Record<string, Object>;
        }
      } catch (_) {}
    }
    return out;
  }

  private writeFileAtomically(targetPath: string, tmpPath: string, content: string): void {
    let file: fileIo.File | undefined = undefined;
    try {
      file = fileIo.openSync(tmpPath, fileIo.OpenMode.CREATE | fileIo.OpenMode.READ_WRITE | fileIo.OpenMode.TRUNC);
      fileIo.writeSync(file.fd, content);
      fileIo.closeSync(file);
      file = undefined;
      fileIo.renameSync(tmpPath, targetPath);
    } catch (err) {
      if (file !== undefined) {
        try {
          fileIo.closeSync(file);
        } catch (_) {}
      }
      throw new Error(String((err as Error)?.message || 'backup_write_failed'));
    }
  }

  private readManifestSafely(targetPath: string): string {
    try {
      if (!fileIo.accessSync(targetPath)) return '';
      const stat = fileIo.statSync(targetPath);
      if (!stat || typeof stat.size !== 'number' || stat.size <= 0 || stat.size > BACKUP_MANIFEST_MAX_BYTES) {
        return '';
      }
      const content = fileIo.readTextSync(targetPath);
      return typeof content === 'string' ? content : '';
    } catch (_) {
      return '';
    }
  }

  private cleanupTempFiles(): void {
    try {
      const backupDir = this.context?.backupDir || '';
      const tmpPath = resolveSafeBackupFilePath(backupDir, BACKUP_MANIFEST_TMP_FILENAME);
      if (tmpPath && fileIo.accessSync(tmpPath)) {
        fileIo.unlinkSync(tmpPath);
      }
    } catch (_) {}
  }

  async onBackup(): Promise<void> {
    await this.onBackupEx('');
  }

  async onBackupEx(_backupInfo: string): Promise<string> {
    try {
      const backupDir = this.context?.backupDir || '';
      const targetPath = resolveSafeBackupFilePath(backupDir, BACKUP_MANIFEST_FILENAME);
      const tmpPath = resolveSafeBackupFilePath(backupDir, BACKUP_MANIFEST_TMP_FILENAME);
      if (!targetPath || !tmpPath) {
        return buildBackupExtensionResultJson(-1, 'invalid_backup_dir');
      }
      const rawStores = await this.readAllowlistedStores();
      const exported = sanitizeBackupManifestForExport(rawStores, Date.now(), 0);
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

  async onRestore(bundleVersion: BundleVersion): Promise<void> {
    await this.onRestoreEx(bundleVersion, '');
  }

  async onRestoreEx(bundleVersion: BundleVersion, _restoreInfo: string): Promise<string> {
    try {
      const backupDir = this.context?.backupDir || '';
      const targetPath = resolveSafeBackupFilePath(backupDir, BACKUP_MANIFEST_FILENAME);
      if (!targetPath) {
        return buildBackupExtensionResultJson(-1, 'invalid_backup_dir');
      }
      const rawJson = this.readManifestSafely(targetPath);
      if (!rawJson) {
        return buildBackupExtensionResultJson(0, 'no_manifest');
      }
      const validation = parseAndValidateBackupManifestForRestore(rawJson, bundleVersion?.code || 0);
      if (!validation.ok) {
        hilog.info(DOMAIN, TAG, 'restore rejected reason=%{public}s', validation.reason);
        return buildBackupExtensionResultJson(0, validation.reason);
      }
      const storeNames = Object.keys(validation.entries);
      let appliedKeys = 0;
      for (let i = 0; i < storeNames.length; i++) {
        const storeName = storeNames[i];
        const kv = validation.entries[storeName];
        try {
          const store = await preferences.getPreferences(this.context, storeName);
          const keys = Object.keys(kv);
          for (let k = 0; k < keys.length; k++) {
            const key = keys[k];
            await store.put(key, kv[key]);
            appliedKeys++;
          }
          await store.flush();
        } catch (_) {}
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
