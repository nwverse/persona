import { LengthMetrics } from '@kit.ArkUI';
import {
  FILE_EDIT_MAX_BYTES,
  FileConflictDetail,
  NormalizedEditText,
  normalizeEditText,
  validEntryFileName
} from '../core/RemoteFileEdit';
import { Colors } from '../design/Colors';
import { ButtonStyles } from '../design/Controls';
import { PersonaSectionLabel, PersonaSheetHeader } from '../design/NormalizedPrimitives';
import { PhoneStyle } from '../design/PhoneStyle';
import { tr, trError } from '../design/Strings';
import { Tokens } from '../design/Tokens';
import { SessionWorkspace } from '../models/SessionWorkspace';
import { toastCenter } from '../models/ToastCenter';
import { Haptics } from '../platform/Haptics';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';

/**
 * Remote File Editor supporting Quick Edit (`POST /files/write`), New File creation,
 * Machine File CAS Save (`PUT /files/content`), 412 sensitive confirmation, and
 * 4-way 409 `file_changed` recovery.
 */
@ComponentV2
export struct FileEditSheet {
  @Require @Param workspace: SessionWorkspace;
  @Param mode: 'edit' | 'create' | 'cas' = 'edit';
  @Param folderPath: string = '';
  @Event onSaved: (savedPath: string) => void = (_path: string) => {};
  @Event onClose: () => void = () => {};

  @Local private env: NativeEnvironment = nativeEnvironment;
  @Local private paneWidth: number = 0;
  @Local private fileNameDraft: string = '';
  @Local private draftText: string = '';
  @Local private baselineBody: string = '';
  @Local private lineMeta: NormalizedEditText = { body: '', crlf: false, bom: false };
  @Local private conflictDetail: FileConflictDetail | undefined = undefined;
  @Local private sensitiveReason: string = '';
  @Local private sensitivePending: boolean = false;
  @Local private errorText: string = '';
  @Local private saving: boolean = false;

  @Computed get isCompact(): boolean { return this.env.isCompactSlab || Tokens.isCompactWidth(this.paneWidth); }
  @Computed get isDirty(): boolean {
    if (this.mode === 'create') return this.fileNameDraft.trim().length > 0 || this.draftText.length > 0;
    return this.draftText !== this.baselineBody;
  }
  @Computed get estimatedBytes(): number { return this.draftText.length * 2; }

  aboutToAppear(): void {
    this.errorText = '';
    this.conflictDetail = undefined;
    this.sensitivePending = false;
    this.sensitiveReason = '';
    if (this.mode === 'create') {
      this.fileNameDraft = '';
      this.lineMeta = { body: '', crlf: false, bom: false };
      this.baselineBody = '';
      this.draftText = '';
    } else {
      const normalized = normalizeEditText(this.workspace.selectedFileText || '');
      this.lineMeta = normalized;
      this.baselineBody = normalized.body;
      this.draftText = normalized.body;
      this.fileNameDraft = this.workspace.selectedFileName || this.workspace.selectedFile.split('/').pop() || '';
    }
  }

  private targetPath(): string {
    if (this.mode === 'create') {
      const base = (this.folderPath || this.workspace.currentPath || this.workspace.cwd).replace(/[\\/]+$/, '');
      const sep = base.includes('\\') && !base.includes('/') ? '\\' : '/';
      return base + sep + this.fileNameDraft.trim();
    }
    return this.workspace.selectedFile;
  }

  private canSubmit(): boolean {
    if (this.saving || !this.workspace.canWriteTextFiles()) return false;
    if (this.estimatedBytes > FILE_EDIT_MAX_BYTES) return false;
    if (this.mode === 'create') return validEntryFileName(this.fileNameDraft);
    return this.isDirty && !!this.targetPath();
  }

  private async save(forceOverwrite: boolean = false, confirmSensitive: boolean = false): Promise<void> {
    if (this.saving) return;
    const path = this.targetPath();
    if (!path) return;
    this.saving = true;
    this.errorText = '';
    try {
      const ending: 'lf' | 'crlf' = this.lineMeta.crlf ? 'crlf' : 'lf';
      if (this.mode === 'cas') {
        const res = await this.workspace.saveMachineFileContent(
          path,
          this.draftText,
          this.conflictDetail?.mtime || this.workspace.selectedFileMtime,
          this.conflictDetail?.sha256 || this.workspace.selectedFileSha256,
          this.conflictDetail?.revision || this.workspace.selectedFileRevision,
          confirmSensitive,
          this.workspace.cwd,
          ending,
          this.lineMeta.bom
        );
        if (res.ok) {
          this.conflictDetail = undefined;
          this.sensitivePending = false;
          this.baselineBody = this.draftText;
          Haptics.success();
          toastCenter.success(tr('file_edit_saved'));
          this.onSaved(path);
          this.onClose();
          return;
        }
        if (res.sensitiveConfirmationRequired) {
          this.sensitivePending = true;
          this.sensitiveReason = res.sensitiveReason;
          return;
        }
        if (res.status === 409 && res.conflict) {
          this.conflictDetail = res.conflict;
          return;
        }
        this.errorText = tr('file_edit_save_failed').replace('{error}', trError(res.error || 'failed'));
        return;
      }

      const res = await this.workspace.writeQuickFile(
        path,
        this.draftText,
        this.mode === 'create',
        this.mode === 'create' ? '' : (this.conflictDetail?.revision || this.workspace.selectedFileRevision),
        this.mode === 'create' ? '' : (this.conflictDetail?.sha256 || this.workspace.selectedFileSha256),
        forceOverwrite,
        ending,
        this.lineMeta.bom
      );
      if (res.ok) {
        this.conflictDetail = undefined;
        this.baselineBody = this.draftText;
        Haptics.success();
        toastCenter.success(tr('file_edit_saved'));
        this.onSaved(res.path || path);
        this.onClose();
        return;
      }
      if (res.status === 409 && res.conflict) {
        this.conflictDetail = res.conflict;
        return;
      }
      this.errorText = tr('file_edit_save_failed').replace('{error}', trError(res.error || 'failed'));
    } finally {
      this.saving = false;
    }
  }

  private async saveAsCopy(): Promise<void> {
    if (this.saving) return;
    this.saving = true;
    this.errorText = '';
    try {
      const ending: 'lf' | 'crlf' = this.lineMeta.crlf ? 'crlf' : 'lf';
      const outcome = await this.workspace.saveSelectedAsCopy(this.draftText, ending, this.lineMeta.bom);
      if (outcome.ok) {
        this.conflictDetail = undefined;
        const leaf = outcome.path.split('/').pop() || outcome.path;
        Haptics.success();
        toastCenter.success(tr('file_edit_saved_as').replace('{name}', leaf));
        this.onSaved(outcome.path);
        this.onClose();
        return;
      }
      this.errorText = tr('file_edit_save_failed').replace('{error}', trError(outcome.error || 'failed'));
    } finally {
      this.saving = false;
    }
  }

  private async reloadRemote(): Promise<void> {
    if (this.saving) return;
    this.saving = true;
    this.errorText = '';
    try {
      const ok = await this.workspace.reloadSelectedFile();
      if (ok) {
        const normalized = normalizeEditText(this.workspace.selectedFileText || '');
        this.lineMeta = normalized;
        this.baselineBody = normalized.body;
        this.draftText = normalized.body;
        this.conflictDetail = undefined;
        Haptics.selection();
      } else {
        this.errorText = trError(this.workspace.fileError || 'failed');
      }
    } finally {
      this.saving = false;
    }
  }

  private confirmClose(): void {
    if (this.saving) return;
    if (!this.isDirty) {
      this.onClose();
      return;
    }
    this.getUIContext().showAlertDialog({
      title: tr('file_edit_discard_title'),
      message: tr('file_edit_discard_message'),
      primaryButton: { value: tr('file_edit_keep_editing'), action: () => {} },
      secondaryButton: { value: tr('file_edit_discard_confirm'), action: () => this.onClose() }
    });
  }

  build() {
    Column({ space: 0 }) {
      PersonaSheetHeader({
        title: tr(this.mode === 'create' ? 'file_edit_new_file' : 'file_edit'),
        subtitle: this.mode === 'create' ? (this.folderPath || this.workspace.currentPath) : (this.fileNameDraft + (this.isDirty ? ' · ' + tr('file_edit_edited') : '')),
        closeIdentity: 'files.edit.close',
        trailingLabel: this.saving ? tr('sending') : tr('save'),
        trailingIdentity: 'files.edit.save',
        showDivider: true,
        onClose: () => this.confirmClose(),
        onTrailing: () => {
          if (this.canSubmit()) void this.save(false, false);
        }
      })

      Scroll() {
        Column({ space: Tokens.spaceM }) {
          if (this.mode === 'create') {
            Column({ space: Tokens.spaceXs }) {
              PersonaSectionLabel({ text: tr('name') })
              TextInput({ text: this.fileNameDraft, placeholder: tr('file_edit_new_file_placeholder') })
                .fontSize(Tokens.typeSize('bodyUi', this.isCompact))
                .minFontScale(Tokens.typeMinScale('bodyUi'))
                .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                .fontColor(Colors.ink)
                .backgroundColor(Colors.sheetCard)
                .borderRadius(Tokens.radiusControl)
                .constraintSize({ minHeight: Tokens.controlTouch })
                .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
                .onChange((val: string) => { this.fileNameDraft = val; })
                .id('files.edit.filename')
            }.width('100%').alignItems(HorizontalAlign.Start)
          }

          if (this.sensitivePending) {
            Column({ space: Tokens.spaceS }) {
              Text(tr('file_edit_sensitive_title'))
                .fontSize(Tokens.typeSize('cardTitle', this.isCompact))
                .minFontScale(Tokens.typeMinScale('cardTitle'))
                .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                .fontWeight(FontWeight.Bold)
                .fontColor(Colors.danger)
              Text(tr('file_edit_sensitive_message')
                .replace('{name}', this.fileNameDraft)
                .replace('{reason}', this.sensitiveReason || 'sensitive'))
                .fontSize(Tokens.typeSize('secondary', this.isCompact))
                .minFontScale(Tokens.typeMinScale('secondary'))
                .maxFontScale(Tokens.typeMaxScale('secondary'))
                .fontColor(Colors.ink)
              Flex({ wrap: FlexWrap.Wrap, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center, space: { main: LengthMetrics.vp(Tokens.spaceS), cross: LengthMetrics.vp(Tokens.spaceS) } }) {
                Button(tr('cancel')).attributeModifier(ButtonStyles.secondary)
                  .onClick(() => { this.sensitivePending = false; })
                Button(tr('file_edit_sensitive_confirm')).attributeModifier(ButtonStyles.primary)
                  .onClick(() => { this.sensitivePending = false; void this.save(false, true); })
                  .id('files.edit.sensitive.confirm')
              }.width('100%')
            }
            .width('100%')
            .padding(Tokens.spaceM)
            .backgroundColor(Colors.dangerWash)
            .borderRadius(Tokens.radiusCard)
            .id('files.edit.sensitive_panel')
          }

          if (this.conflictDetail) {
            Column({ space: Tokens.spaceS }) {
              Text(tr('file_edit_changed_title').replace('{name}', this.fileNameDraft))
                .fontSize(Tokens.typeSize('cardTitle', this.isCompact))
                .minFontScale(Tokens.typeMinScale('cardTitle'))
                .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                .fontWeight(FontWeight.Bold)
                .fontColor(Colors.needs)
              Text(tr('file_edit_changed_message'))
                .fontSize(Tokens.typeSize('secondary', this.isCompact))
                .minFontScale(Tokens.typeMinScale('secondary'))
                .maxFontScale(Tokens.typeMaxScale('secondary'))
                .fontColor(Colors.ink)
              Flex({ wrap: FlexWrap.Wrap, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center, space: { main: LengthMetrics.vp(Tokens.spaceS), cross: LengthMetrics.vp(Tokens.spaceS) } }) {
                Button(tr('file_edit_save_copy')).attributeModifier(ButtonStyles.secondary)
                  .onClick(() => { void this.saveAsCopy(); })
                  .id('files.edit.conflict.copy')
                Button(tr('file_edit_reload_new')).attributeModifier(ButtonStyles.secondary)
                  .onClick(() => { void this.reloadRemote(); })
                  .id('files.edit.conflict.reload')
                Button(tr('file_edit_overwrite_anyway')).attributeModifier(ButtonStyles.primary)
                  .onClick(() => { void this.save(true, false); })
                  .id('files.edit.conflict.overwrite')
                Button(tr('file_edit_keep_editing')).attributeModifier(ButtonStyles.quiet)
                  .onClick(() => { this.conflictDetail = undefined; })
                  .id('files.edit.conflict.keep')
              }.width('100%')
            }
            .width('100%')
            .padding(Tokens.spaceM)
            .backgroundColor(Colors.workingWash)
            .borderRadius(Tokens.radiusCard)
            .id('files.edit.conflict_panel')
          }

          if (this.errorText) {
            Text(this.errorText)
              .fontSize(Tokens.typeSize('secondary', this.isCompact))
              .minFontScale(Tokens.typeMinScale('secondary'))
              .maxFontScale(Tokens.typeMaxScale('secondary'))
              .fontColor(Colors.danger)
              .width('100%')
              .id('files.edit.error')
          }

          TextArea({ text: this.draftText, placeholder: '' })
            .fontFamily('monospace')
            .fontSize(Tokens.typeSize('codeBlock', this.isCompact))
            .minFontScale(Tokens.typeMinScale('codeBlock'))
            .maxFontScale(Tokens.typeMaxScale('codeBlock'))
            .fontColor(Colors.ink)
            .backgroundColor(Colors.sheetCard)
            .borderRadius(Tokens.radiusCard)
            .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: Colors.hairlineGlass, radius: Tokens.radiusCard })
            .padding(Tokens.spaceM)
            .width('100%')
            .constraintSize({ minHeight: 280 })
            .onChange((val: string) => { this.draftText = val; })
            .id('files.edit.textarea')

          if (this.saving) {
            LoadingProgress().width(Tokens.controlBar).height(Tokens.controlBar)
          }
        }
        .width('100%')
        .padding(Tokens.spaceL)
        .alignItems(HorizontalAlign.Start)
      }
      .layoutWeight(1)
      .width('100%')
      .align(Alignment.TopStart)
    }
    .width('100%')
    .height('100%')
    .backgroundColor(Colors.sheetBackground)
    .onAreaChange((_old: Area, area: Area) => {
      const w = Number(area.width);
      if (Number.isFinite(w) && w > 0 && Math.abs(w - this.paneWidth) > 0.5) this.paneWidth = w;
    })
    .id('files.edit.sheet')
  }
}
