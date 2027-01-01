import { LengthMetrics } from '@kit.ArkUI';
import { SUPERVISION_SCOPES, supervisionScopeKey, supervisionScopeOf } from '../../core/ExecutionPermission';
import { PhoneStyle } from '../../design/PhoneStyle';
import { Colors } from '../../design/Colors';
import { ButtonStyles } from '../../design/Controls';
import { PersonaSheetHeader } from '../../design/NormalizedPrimitives';
import { Tokens } from '../../design/Tokens';
import { tr } from '../../design/Strings';
import {
  AUTOMATION_TIERS,
  CREDENTIAL_SUB_DOMAINS,
  CREDENTIAL_TIERS,
  EXTERNAL_TRIGGER_TIERS,
  OUTWARD_SUB_DOMAINS,
  PERSONAL_TIERS,
  SELECTABLE_PERMISSION_PRESETS,
  WORKSPACE_TIERS,
  draftFieldUnknown,
  permissionAutomationTierDescKey,
  permissionAutomationTierLabelKey,
  permissionCredentialDomainLabelKey,
  permissionCredentialTierDescKey,
  permissionCredentialTierLabelKey,
  permissionExternalTierDescKey,
  permissionExternalTierLabelKey,
  permissionPersonalDomainLabelKey,
  permissionPersonalTierDescKey,
  permissionPersonalTierLabelKey,
  permissionPolicyDraftDirty,
  permissionPolicyDraftPreset,
  permissionPolicyMigrationNeedsReview,
  permissionPresetDescKey,
  permissionPresetLabelKey,
  permissionWorkspaceTierDescKey,
  permissionWorkspaceTierLabelKey,
  type AutomationTier,
  type CredentialSubDomain,
  type CredentialTier,
  type ExternalTriggerTier,
  type OutwardSubDomain,
  type PermissionPolicyDraft,
  type PermissionPolicyState,
  type PersonalTier,
  type SelectablePermissionPreset,
  type WorkspaceTier
} from '../../core/PermissionPolicy.ts';
import { ClientModel } from '../../models/ClientModel';
import { PhoneAgentSettings } from '../../models/PhoneAgentSettings';
import { settingsV2StateStore } from '../../models/SettingsV2State';
import { toastCenter } from '../../models/ToastCenter';
import { Wire } from '../../models/Wire';
import { Haptics } from '../../platform/Haptics';
import { NativeEnvironment, nativeEnvironment } from '../../platform/NativeEnvironment';

@ComponentV2
export struct PermissionPolicyHomeSection {
  @Require @Param model:ClientModel;
  @Param elevated:boolean=false;
  @Require @Param form:PhoneAgentSettings;
  @Local private environment:NativeEnvironment=nativeEnvironment;
  @Local private policyConfirmOpen:boolean=false;
  @Local private policyEpoch:number=0;
  private mounted:boolean=false;

  aboutToAppear():void { this.mounted = true; }
  aboutToDisappear():void { this.mounted = false; this.policyConfirmOpen = false; }

  @Computed get policyState():PermissionPolicyState { return this.form.permissionPolicyState(); }
  @Computed get policyAvailable():boolean { return this.policyState.available; }
  @Computed get policyDraft():PermissionPolicyDraft { return this.form.permissionPolicyDraft; }
  @Computed get policyDirty():boolean { return permissionPolicyDraftDirty(this.policyState, this.policyDraft); }
  @Computed get policySaving():boolean { return this.form.permissionPolicySaving; }
  @Computed get policyCanEdit():boolean {
    return !this.form.permissionPolicySaving && !this.form.saving && !this.form.loading && !this.form.error &&
      this.model.connected && !Wire.bool(this.form.data,'read_only');
  }
  @Computed get policyPreset():string { return permissionPolicyDraftPreset(this.policyState, this.policyDraft); }
  @Computed get policyNeedsMigrationReview():boolean { return permissionPolicyMigrationNeedsReview(this.policyState); }
  @Computed get policyMigrationBodyKey():string {
    const migration = this.policyState.migration;
    if (migration.legacyMixed) return 'permission_policy_migration_mixed_body';
    if (migration.sourceKnown && migration.source === 'invalid_stored_policy') return 'permission_policy_migration_invalid_body';
    return 'permission_policy_migration_legacy_body';
  }
  @Computed get policyCanReconfirm():boolean {
    return this.policyCanEdit && this.policyState.available && this.policyState.unknownFields.length === 0;
  }
  @Computed get supervisionScope():string { return supervisionScopeOf(this.form.data); }
  @Builder supervisionMenu() {
    Menu() {
      ForEach(Wire.has(this.form.data,'agent_card_supervision') ? SUPERVISION_SCOPES : ['main_only','off'], (scope:string) => {
        MenuItem({content:tr(supervisionScopeKey(scope))}).selectIcon(true).selected(this.supervisionScope===scope)
          .onClick(()=>{ this.setSupervisionScope(scope); }).id('settings.permission_policy.supervision_scope.'+scope)
      }, (scope:string)=>scope)
    }
  }
  private setSupervisionScope(scope:string):void {
    if (!this.policyCanEdit || this.form.savingAgentPermissions) return;
    Haptics.tap();
    this.form.setAgentCardSupervision(scope).catch(()=>undefined);
  }

  private policyValueLabel(field:string, knownKey:string):string {
    return tr(draftFieldUnknown(this.policyDraft, field) ? 'permission_policy_value_custom' : knownKey);
  }
  private policyValueDesc(field:string, knownKey:string):string {
    return tr(draftFieldUnknown(this.policyDraft, field) ? 'permission_policy_value_custom_desc' : knownKey);
  }
  private personalTierOf(domain:OutwardSubDomain):PersonalTier {
    if (domain === 'money_spending') return this.policyDraft.policy.personal.moneySpending.tier;
    if (domain === 'health_privacy') return this.policyDraft.policy.personal.healthPrivacy.tier;
    return this.policyDraft.policy.personal.speakingAsOwner.tier;
  }
  private personalSelected(domain:OutwardSubDomain, tier:PersonalTier):boolean {
    return !draftFieldUnknown(this.policyDraft, 'personal.' + domain + '.tier') && this.personalTierOf(domain) === tier;
  }
  private credentialTierOf(domain:CredentialSubDomain):CredentialTier {
    if (domain === 'passwords_login') return this.policyDraft.policy.credentials.passwordsLogin.tier;
    if (domain === 'second_factor') return this.policyDraft.policy.credentials.secondFactor.tier;
    if (domain === 'device_physical_lock') return this.policyDraft.policy.credentials.devicePhysicalLock.tier;
    return this.policyDraft.policy.credentials.policySettingsMutation.tier;
  }
  private credentialSelected(domain:CredentialSubDomain, tier:CredentialTier):boolean {
    return !draftFieldUnknown(this.policyDraft, 'credentials.' + domain + '.tier') && this.credentialTierOf(domain) === tier;
  }
  private choosePolicyPreset(preset:SelectablePermissionPreset):void {
    if (!this.policyCanEdit || this.policySaving) return;
    Haptics.tap();
    this.form.selectPermissionPolicyPreset(preset);
  }
  private chooseWorkspaceTier(tier:WorkspaceTier):void {
    if (!this.policyCanEdit || this.policySaving) return;
    Haptics.tap();
    this.form.setPermissionPolicyWorkspaceTier(tier);
  }
  private chooseConfirmHighRisk(enabled:boolean):void {
    if (!this.policyCanEdit || this.policySaving) return;
    if (enabled === this.policyDraft.policy.workspace.confirmHighRiskChanges) return;
    Haptics.tap();
    this.form.setPermissionPolicyConfirmHighRisk(enabled);
  }
  private choosePersonalTier(domain:OutwardSubDomain, tier:PersonalTier):void {
    if (!this.policyCanEdit || this.policySaving) return;
    Haptics.tap();
    this.form.setPermissionPolicyPersonalTier(domain, tier);
  }
  private chooseCredentialTier(domain:CredentialSubDomain, tier:CredentialTier):void {
    if (!this.policyCanEdit || this.policySaving) return;
    Haptics.tap();
    this.form.setPermissionPolicyCredentialTier(domain, tier);
  }
  private chooseAutomationTier(tier:AutomationTier):void {
    if (!this.policyCanEdit || this.policySaving) return;
    Haptics.tap();
    this.form.setPermissionPolicyAutomationTier(tier);
  }
  private chooseExternalTier(tier:ExternalTriggerTier):void {
    if (!this.policyCanEdit || this.policySaving) return;
    Haptics.tap();
    this.form.setPermissionPolicyExternalTier(tier);
  }
  private onDiscardPolicyDraft():void {
    if (this.policySaving) return;
    Haptics.tap();
    this.form.discardPermissionPolicyDraft();
    this.policyEpoch++;
  }
  private onSavePolicyDraft():void {
    if (!this.policyCanEdit || this.policySaving || !this.policyDirty) return;
    Haptics.tap();
    void this.savePermissionPolicy(false);
  }
  private async savePermissionPolicy(confirmEscalation:boolean):Promise<void> {
    const ok = await this.form.savePermissionPolicy(confirmEscalation);
    if (!this.mounted) return;
    if (ok) {
      this.policyConfirmOpen = false;
      settingsV2StateStore.ingestAssistantRecord(this.model, this.form.data);
      toastCenter.success(tr('permission_policy_saved'));
      this.form.loadAgentPermissions().catch(()=>undefined);
    } else if (this.form.permissionPolicyConfirmationRequired) {
      this.policyConfirmOpen = true;
    }
  }
  private onMigrationAction(action:'reconfirm'|'strict_control'):void {
    if (!this.policyCanEdit || this.policySaving) return;
    Haptics.tap();
    void this.applyMigrationAction(action);
  }
  private async applyMigrationAction(action:'reconfirm'|'strict_control'):Promise<void> {
    const ok = await this.form.applyPermissionPolicyMigrationAction(action);
    if (!this.mounted) return;
    if (ok) {
      this.policyConfirmOpen = false;
      settingsV2StateStore.ingestAssistantRecord(this.model, this.form.data);
      toastCenter.success(tr('permission_policy_saved'));
      this.form.loadAgentPermissions().catch(()=>undefined);
    } else if (this.form.permissionPolicyConfirmationRequired) {
      this.policyConfirmOpen = true;
    }
  }
  private onCancelPolicyConfirm():void {
    if (this.policySaving) return;
    Haptics.tap();
    this.policyConfirmOpen = false;
    this.form.cancelPermissionPolicyConfirmation();
    this.policyEpoch++;
  }
  private onConfirmPolicyEscalation():void {
    if (this.policySaving) return;
    Haptics.tap();
    void this.confirmPolicySave();
  }
  private async confirmPolicySave():Promise<void> {
    const ok = await this.form.confirmPendingPermissionPolicySave();
    if (!this.mounted) return;
    if (ok) {
      this.policyConfirmOpen = false;
      settingsV2StateStore.ingestAssistantRecord(this.model, this.form.data);
      toastCenter.success(tr('permission_policy_saved'));
      this.form.loadAgentPermissions().catch(()=>undefined);
    } else if (this.form.permissionPolicyConfirmationRequired) {
      this.policyConfirmOpen = true;
    }
  }

  @Builder private policyConfirmSheetBuilder() {
    Column({ space: Tokens.spaceM }) {
      PersonaSheetHeader({
        title: tr('permission_policy_confirm_title'),
        closeIdentity: 'settings.permission_policy.confirm.close',
        onClose: () => this.onCancelPolicyConfirm()
      })

      Column({ space: Tokens.spaceM }) {
        if (this.form.permissionPolicyNotice) {
          Text(tr(this.form.permissionPolicyNotice))
            .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.danger)
            .padding(Tokens.spaceM)
            .width('100%')
            .backgroundColor(Colors.dangerWash)
            .borderRadius(Tokens.radiusCard)
            .id('settings.permission_policy.confirm.notice')
        }

        Text(tr('permission_policy_confirm_intro'))
          .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('bodyUi'))
          .maxFontScale(Tokens.typeMaxScale('bodyUi'))
          .fontColor(Colors.ink)
          .width('100%')

        Column({ space: Tokens.spaceS }) {
          Text('• ' + tr('permission_policy_boundary_read_only'))
            .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.secondary).width('100%')
          Text('• ' + tr('permission_policy_boundary_irreversible'))
            .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.secondary).width('100%')
          Text('• ' + tr('permission_policy_boundary_credentials'))
            .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.secondary).width('100%')
          Text('• ' + tr('permission_policy_boundary_physical_lock'))
            .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.secondary).width('100%')
          Text('• ' + tr('permission_policy_boundary_privacy_outbound'))
            .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.secondary).width('100%')
        }
        .width('100%')
        .padding(Tokens.spaceM)
        .backgroundColor(Colors.card(true))
        .borderRadius(Tokens.radiusCard)

        Row({ space: Tokens.spaceS }) {
          Button(tr('cancel'), { type: ButtonType.Capsule })
            .attributeModifier(ButtonStyles.secondaryFor(this.environment.isCompactSlab))
            .fontSize(Tokens.typeSize('buttonSecondary', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('buttonSecondary'))
            .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
            .layoutWeight(1)
            .constraintSize({ minHeight: Tokens.controlBar })
            .enabled(!this.policySaving)
            .onClick(() => this.onCancelPolicyConfirm())
            .id('settings.permission_policy.confirm.cancel')
          Button(this.policySaving ? tr('saving') : tr('permission_policy_confirm_action'), { type: ButtonType.Capsule })
            .attributeModifier(ButtonStyles.primaryFor(this.environment.isCompactSlab))
            .fontSize(Tokens.typeSize('buttonPrimary', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('buttonPrimary'))
            .maxFontScale(Tokens.typeMaxScale('buttonPrimary'))
            .layoutWeight(1)
            .constraintSize({ minHeight: Tokens.controlBar })
            .enabled(!this.policySaving)
            .accessibilityText(tr('permission_policy_confirm_action'))
            .onClick(() => this.onConfirmPolicyEscalation())
            .id('settings.permission_policy.confirm.submit')
        }
        .width('100%')
      }
      .width('100%')
      .padding({ left: PhoneStyle.page, right: PhoneStyle.page, bottom: Tokens.spaceXl })
    }
    .width('100%')
    .height('100%')
    .backgroundColor(Colors.sheetBackground)
    .id('settings.permission_policy.confirm')
  }


  build() {
      ListItem() {
        Column() {
          Text(tr('permission_policy_title'))
            .fontSize(Tokens.typeSize('cardTitle', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('cardTitle'))
            .maxFontScale(Tokens.typeMaxScale('cardTitle'))
            .fontWeight(600).fontColor(PhoneStyle.settingsSecondary).width('100%').textAlign(TextAlign.Start)
            .padding({left:20,right:20,top:6,bottom:6}).id('settings.permission_policy_heading')
          Column({space:Tokens.spaceS}) {
            Text(tr('permission_policy_scope_intro'))
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(PhoneStyle.settingsSecondary)
              .width('100%')
              .padding({left:20,right:20,top:12})
              .id('settings.permission_policy.scope_intro')

            if (this.policyNeedsMigrationReview) {
              Column({space:Tokens.spaceS}) {
                Text(tr('permission_policy_migration_title'))
                  .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('bodyUi'))
                  .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                  .fontWeight(FontWeight.Medium)
                  .fontColor(PhoneStyle.settingsLabel)
                  .width('100%')
                Text(tr(this.policyMigrationBodyKey))
                  .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(PhoneStyle.settingsSecondary)
                  .width('100%')
                Row({space:Tokens.spaceS}) {
                  Button(tr('permission_policy_migration_reconfirm'), { type: ButtonType.Capsule })
                    .attributeModifier(ButtonStyles.secondaryFor(this.environment.isCompactSlab))
                    .fontSize(Tokens.typeSize('buttonSecondary', this.environment.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('buttonSecondary'))
                    .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
                    .constraintSize({ minHeight: Tokens.controlBar })
                    .enabled(this.policyCanReconfirm && !this.policySaving && !this.policyDirty)
                    .onClick(() => this.onMigrationAction('reconfirm'))
                    .id('settings.permission_policy.migration.reconfirm')
                  Button(tr('permission_policy_migration_downgrade'), { type: ButtonType.Capsule })
                    .attributeModifier(ButtonStyles.secondaryFor(this.environment.isCompactSlab))
                    .fontSize(Tokens.typeSize('buttonSecondary', this.environment.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('buttonSecondary'))
                    .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
                    .constraintSize({ minHeight: Tokens.controlBar })
                    .enabled(this.policyCanEdit && !this.policySaving && !this.policyDirty)
                    .onClick(() => this.onMigrationAction('strict_control'))
                    .id('settings.permission_policy.migration.downgrade')
                }.width('100%')
              }
              .width('100%')
              .alignItems(HorizontalAlign.Start)
              .padding(Tokens.spaceM)
              .margin({left:16,right:16})
              .backgroundColor(Colors.control)
              .borderRadius(Tokens.radiusControl)
              .id('settings.permission_policy.migration_banner')
            }

            if (this.policyDirty || this.policySaving) {
              Column({space:Tokens.spaceS}) {
                Text(this.policySaving ? tr('saving') : tr('permission_policy_unsaved'))
                  .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(PhoneStyle.settingsSecondary)
                  .width('100%')
                Row({space:Tokens.spaceS}) {
                  Button(tr('permission_policy_discard'), { type: ButtonType.Capsule })
                    .attributeModifier(ButtonStyles.secondaryFor(this.environment.isCompactSlab))
                    .fontSize(Tokens.typeSize('buttonSecondary', this.environment.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('buttonSecondary'))
                    .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
                    .layoutWeight(1)
                    .constraintSize({ minHeight: Tokens.controlBar })
                    .enabled(!this.policySaving)
                    .onClick(() => this.onDiscardPolicyDraft())
                    .id('settings.permission_policy.discard')
                  Button(tr('permission_policy_save'), { type: ButtonType.Capsule })
                    .attributeModifier(ButtonStyles.primaryFor(this.environment.isCompactSlab))
                    .fontSize(Tokens.typeSize('buttonPrimary', this.environment.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('buttonPrimary'))
                    .maxFontScale(Tokens.typeMaxScale('buttonPrimary'))
                    .layoutWeight(1)
                    .constraintSize({ minHeight: Tokens.controlBar })
                    .enabled(this.policyCanEdit && !this.policySaving)
                    .onClick(() => this.onSavePolicyDraft())
                    .id('settings.permission_policy.save')
                }.width('100%')
              }
              .width('100%')
              .alignItems(HorizontalAlign.Start)
              .padding(Tokens.spaceM)
              .margin({left:16,right:16})
              .backgroundColor(Colors.control)
              .borderRadius(Tokens.radiusControl)
              .id('settings.permission_policy.unsaved')
            } else {
              Text(tr('permission_policy_saved_state'))
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(PhoneStyle.settingsSecondary)
                .width('100%')
                .padding({left:20,right:20})
                .id('settings.permission_policy.saved_state')
            }

            if (this.form.permissionPolicyNotice) {
              Text(tr(this.form.permissionPolicyNotice))
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.danger)
                .width('100%')
                .padding({left:20,right:20})
                .id('settings.permission_policy.notice')
            }

            Column({space:Tokens.spaceS}) {
              Text(tr('permission_policy_presets_title'))
                .fontSize(Tokens.typeSize('cardTitle', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('cardTitle'))
                .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                .fontWeight(FontWeight.Medium)
                .fontColor(PhoneStyle.settingsLabel)
                .width('100%').textAlign(TextAlign.Start)
              Text(tr('permission_policy_current_preset').replace('{preset}', tr(permissionPresetLabelKey(this.policyPreset, true))))
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(PhoneStyle.settingsSecondary)
                .width('100%').textAlign(TextAlign.Start)
                .id('settings.permission_policy.current_preset')
              ForEach(SELECTABLE_PERMISSION_PRESETS.slice(), (preset:SelectablePermissionPreset) => {
                Button({ type: ButtonType.Normal }) {
                  Column({ space: Tokens.spaceXxs }) {
                    Text(tr(permissionPresetLabelKey(preset, true)))
                      .fontSize(Tokens.typeSize('cardTitle', this.environment.isCompactSlab))
                      .minFontScale(Tokens.typeMinScale('cardTitle'))
                      .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                      .fontWeight(this.policyPreset === preset ? FontWeight.Medium : FontWeight.Normal)
                      .fontColor(this.policyPreset === preset ? Colors.selectedFilterInk : PhoneStyle.settingsLabel)
                      .width('100%').textAlign(TextAlign.Start)
                    Text(tr(permissionPresetDescKey(preset, true)))
                      .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                      .minFontScale(Tokens.typeMinScale('caption'))
                      .maxFontScale(Tokens.typeMaxScale('caption'))
                      .fontColor(PhoneStyle.settingsSecondary)
                      .width('100%').textAlign(TextAlign.Start)
                  }.width('100%').alignItems(HorizontalAlign.Start)
                }
                .width('100%')
                .padding(Tokens.spaceM)
                .backgroundColor(this.policyPreset === preset ? Colors.selectedFilterFill : Colors.control)
                .borderRadius(Tokens.radiusControl)
                .enabled(this.policyCanEdit && !this.policySaving)
                .accessibilityText(tr(permissionPresetLabelKey(preset, true)) + ' · ' + tr(permissionPresetDescKey(preset, true)))
                .onClick(() => this.choosePolicyPreset(preset))
                .id('settings.permission_policy.preset.' + preset)
              }, (preset:SelectablePermissionPreset) => 'policy.preset:' + preset + ':' + this.policyPreset + ':' + String(this.policyEpoch))
            }.width('100%').padding({left:16,right:16}).alignItems(HorizontalAlign.Start)

            Divider().strokeWidth(Tokens.divider).color(PhoneStyle.settingsSeparator).margin({left:20,right:20})

            Column({space:Tokens.spaceXs}) {
              Text(tr('permission_policy_block_workspace'))
                .fontSize(Tokens.typeSize('cardTitle', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('cardTitle'))
                .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                .fontWeight(FontWeight.Medium)
                .fontColor(PhoneStyle.settingsLabel)
                .width('100%').textAlign(TextAlign.Start)
              Text(tr('permission_policy_block_workspace_desc'))
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(PhoneStyle.settingsSecondary)
                .width('100%')
            }.width('100%').padding({left:20,right:20,top:4}).alignItems(HorizontalAlign.Start)

            Column({space:0}) {
              ForEach(WORKSPACE_TIERS.slice(), (tier:WorkspaceTier, ix:number) => {
                Row({space:Tokens.spaceS}) {
                  Radio({ value: tier, group: 'persona-policy-workspace' })
                    .checked(!draftFieldUnknown(this.policyDraft, 'workspace.tier') && this.policyDraft.policy.workspace.tier === tier)
                    .enabled(this.policyCanEdit && !this.policySaving)
                    .onChange((isChecked:boolean) => {
                      if (isChecked) this.chooseWorkspaceTier(tier);
                    })
                    .accessibilityText(this.policyValueLabel('workspace.tier', permissionWorkspaceTierLabelKey(tier)))
                    .id('settings.permission_policy.workspace.' + tier)
                  Column({space:Tokens.spaceXxs}) {
                    Text(this.policyValueLabel('workspace.tier', permissionWorkspaceTierLabelKey(tier)))
                      .fontSize(Tokens.typeSize('cardTitle', this.environment.isCompactSlab))
                      .minFontScale(Tokens.typeMinScale('cardTitle'))
                      .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                      .fontWeight(!draftFieldUnknown(this.policyDraft, 'workspace.tier') && this.policyDraft.policy.workspace.tier === tier ? FontWeight.Medium : FontWeight.Normal)
                      .fontColor(PhoneStyle.settingsLabel)
                      .width('100%').textAlign(TextAlign.Start)
                    Text(this.policyValueDesc('workspace.tier', permissionWorkspaceTierDescKey(tier)))
                      .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                      .minFontScale(Tokens.typeMinScale('caption'))
                      .maxFontScale(Tokens.typeMaxScale('caption'))
                      .fontColor(PhoneStyle.settingsSecondary)
                      .width('100%').textAlign(TextAlign.Start)
                  }.layoutWeight(1).alignItems(HorizontalAlign.Start)
                }.width('100%').constraintSize({minHeight:PhoneStyle.groupedRowHeight(this.environment.fontScale)})
                  .padding({left:20,right:20,top:10,bottom:10}).alignItems(VerticalAlign.Top)
                if (ix < WORKSPACE_TIERS.length - 1) {
                  Divider().strokeWidth(Tokens.divider).color(PhoneStyle.settingsSeparator).margin({left:20,right:20})
                }
              }, (tier:WorkspaceTier) => 'policy.workspace:' + tier + ':' + this.policyDraft.policy.workspace.tier + ':' + String(this.policyDraft.unknownFields.length) + ':' + String(this.policyEpoch))
            }.width('100%')

            if (!draftFieldUnknown(this.policyDraft, 'workspace.tier') && this.policyDraft.policy.workspace.tier === 'full_access') {
              Row({space:Tokens.spaceS}) {
                Column({space:Tokens.spaceXxs}) {
                  Text(tr('permission_policy_confirm_high_risk_label'))
                    .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('bodyUi'))
                    .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                    .fontColor(PhoneStyle.settingsLabel)
                    .width('100%').textAlign(TextAlign.Start)
                  Text(tr('permission_policy_confirm_high_risk_hint'))
                    .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('caption'))
                    .maxFontScale(Tokens.typeMaxScale('caption'))
                    .fontColor(PhoneStyle.settingsSecondary)
                    .width('100%').textAlign(TextAlign.Start)
                }.layoutWeight(1).alignItems(HorizontalAlign.Start)
                Toggle({ type: ToggleType.Switch, isOn: this.policyDraft.policy.workspace.confirmHighRiskChanges })
                  .selectedColor(Colors.action)
                  .enabled(this.policyCanEdit && !this.policySaving)
                  .accessibilityText(tr('permission_policy_confirm_high_risk_label'))
                  .onChange((v:boolean) => this.chooseConfirmHighRisk(v))
                  .id('settings.permission_policy.confirm_high_risk')
              }.width('100%').constraintSize({minHeight:PhoneStyle.groupedRowHeight(this.environment.fontScale)})
                .padding({left:20,right:20,top:10,bottom:10})
            }

            Divider().strokeWidth(Tokens.divider).color(PhoneStyle.settingsSeparator).margin({left:20,right:20})

            Column({space:Tokens.spaceXs}) {
              Text(tr('permission_policy_block_personal'))
                .fontSize(Tokens.typeSize('cardTitle', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('cardTitle'))
                .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                .fontWeight(FontWeight.Medium)
                .fontColor(PhoneStyle.settingsLabel)
                .width('100%').textAlign(TextAlign.Start)
              Text(tr('permission_policy_block_personal_desc'))
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(PhoneStyle.settingsSecondary)
                .width('100%')
            }.width('100%').padding({left:20,right:20,top:4}).alignItems(HorizontalAlign.Start)

            ForEach(OUTWARD_SUB_DOMAINS.slice(), (domain:OutwardSubDomain) => {
              Column({space:Tokens.spaceS}) {
                Text(tr(permissionPersonalDomainLabelKey(domain)))
                  .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('bodyUi'))
                  .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                  .fontWeight(FontWeight.Medium)
                  .fontColor(PhoneStyle.settingsLabel)
                  .width('100%').textAlign(TextAlign.Start)
                Flex({ wrap: FlexWrap.Wrap, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center, space: { main: LengthMetrics.vp(Tokens.spaceXs), cross: LengthMetrics.vp(Tokens.spaceXs) } }) {
                  ForEach(PERSONAL_TIERS.slice(), (tier:PersonalTier) => {
                    Button(this.policyValueLabel('personal.' + domain + '.tier', permissionPersonalTierLabelKey(tier)), { type: ButtonType.Capsule })
                      .constraintSize({ minHeight: Tokens.controlBar })
                      .backgroundColor(this.personalSelected(domain, tier) ? Colors.selectedFilterFill : Colors.control)
                      .fontColor(this.personalSelected(domain, tier) ? Colors.selectedFilterInk : Colors.ink)
                      .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                      .minFontScale(Tokens.typeMinScale('caption'))
                      .maxFontScale(Tokens.typeMaxScale('caption'))
                      .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
                      .enabled(this.policyCanEdit && !this.policySaving)
                      .accessibilityText(tr(permissionPersonalDomainLabelKey(domain)) + ' · ' + this.policyValueLabel('personal.' + domain + '.tier', permissionPersonalTierLabelKey(tier)))
                      .onClick(() => this.choosePersonalTier(domain, tier))
                      .id('settings.permission_policy.personal.' + domain + '.' + tier)
                  }, (tier:PersonalTier) => 'policy.personal:' + domain + ':' + tier + ':' + this.personalTierOf(domain) + ':' + String(this.policyDraft.unknownFields.length) + ':' + String(this.policyEpoch))
                }.width('100%')
                Text(this.policyValueDesc('personal.' + domain + '.tier', permissionPersonalTierDescKey(this.personalTierOf(domain))))
                  .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(PhoneStyle.settingsSecondary)
                  .width('100%')
              }.width('100%').padding({left:20,right:20,bottom:10}).alignItems(HorizontalAlign.Start)
            }, (domain:OutwardSubDomain) => 'policy.personal.domain:' + domain + ':' + this.personalTierOf(domain) + ':' + String(this.policyDraft.unknownFields.length))

            Divider().strokeWidth(Tokens.divider).color(PhoneStyle.settingsSeparator).margin({left:20,right:20})

            Column({space:Tokens.spaceXs}) {
              Text(tr('permission_policy_block_credentials'))
                .fontSize(Tokens.typeSize('cardTitle', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('cardTitle'))
                .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                .fontWeight(FontWeight.Medium)
                .fontColor(PhoneStyle.settingsLabel)
                .width('100%').textAlign(TextAlign.Start)
              Text(tr('permission_policy_block_credentials_desc'))
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(PhoneStyle.settingsSecondary)
                .width('100%')
            }.width('100%').padding({left:20,right:20,top:4}).alignItems(HorizontalAlign.Start)

            ForEach(CREDENTIAL_SUB_DOMAINS.slice(), (domain:CredentialSubDomain) => {
              Column({space:Tokens.spaceS}) {
                Text(tr(permissionCredentialDomainLabelKey(domain)))
                  .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('bodyUi'))
                  .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                  .fontWeight(FontWeight.Medium)
                  .fontColor(PhoneStyle.settingsLabel)
                  .width('100%').textAlign(TextAlign.Start)
                Flex({ wrap: FlexWrap.Wrap, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center, space: { main: LengthMetrics.vp(Tokens.spaceXs), cross: LengthMetrics.vp(Tokens.spaceXs) } }) {
                  ForEach(CREDENTIAL_TIERS.slice(), (tier:CredentialTier) => {
                    Button(this.policyValueLabel('credentials.' + domain + '.tier', permissionCredentialTierLabelKey(tier)), { type: ButtonType.Capsule })
                      .constraintSize({ minHeight: Tokens.controlBar })
                      .backgroundColor(this.credentialSelected(domain, tier) ? Colors.selectedFilterFill : Colors.control)
                      .fontColor(this.credentialSelected(domain, tier) ? Colors.selectedFilterInk : Colors.ink)
                      .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                      .minFontScale(Tokens.typeMinScale('caption'))
                      .maxFontScale(Tokens.typeMaxScale('caption'))
                      .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
                      .enabled(this.policyCanEdit && !this.policySaving)
                      .accessibilityText(tr(permissionCredentialDomainLabelKey(domain)) + ' · ' + this.policyValueLabel('credentials.' + domain + '.tier', permissionCredentialTierLabelKey(tier)))
                      .onClick(() => this.chooseCredentialTier(domain, tier))
                      .id('settings.permission_policy.credential.' + domain + '.' + tier)
                  }, (tier:CredentialTier) => 'policy.credential:' + domain + ':' + tier + ':' + this.credentialTierOf(domain) + ':' + String(this.policyDraft.unknownFields.length) + ':' + String(this.policyEpoch))
                }.width('100%')
                Text(this.policyValueDesc('credentials.' + domain + '.tier', permissionCredentialTierDescKey(this.credentialTierOf(domain))))
                  .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(PhoneStyle.settingsSecondary)
                  .width('100%')
              }.width('100%').padding({left:20,right:20,bottom:10}).alignItems(HorizontalAlign.Start)
            }, (domain:CredentialSubDomain) => 'policy.credential.domain:' + domain + ':' + this.credentialTierOf(domain) + ':' + String(this.policyDraft.unknownFields.length))

            Divider().strokeWidth(Tokens.divider).color(PhoneStyle.settingsSeparator).margin({left:20,right:20})

            Column({space:Tokens.spaceXs}) {
              Text(tr('permission_policy_block_trigger'))
                .fontSize(Tokens.typeSize('cardTitle', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('cardTitle'))
                .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                .fontWeight(FontWeight.Medium)
                .fontColor(PhoneStyle.settingsLabel)
                .width('100%').textAlign(TextAlign.Start)
              Text(tr('permission_policy_block_trigger_desc'))
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(PhoneStyle.settingsSecondary)
                .width('100%')
            }.width('100%').padding({left:20,right:20,top:4}).alignItems(HorizontalAlign.Start)

            Column({space:Tokens.spaceS}) {
              Text(tr('permission_policy_external_title'))
                .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('bodyUi'))
                .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                .fontWeight(FontWeight.Medium)
                .fontColor(PhoneStyle.settingsLabel)
                .width('100%').textAlign(TextAlign.Start)
              Flex({ wrap: FlexWrap.Wrap, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center, space: { main: LengthMetrics.vp(Tokens.spaceXs), cross: LengthMetrics.vp(Tokens.spaceXs) } }) {
                ForEach(EXTERNAL_TRIGGER_TIERS.slice(), (tier:ExternalTriggerTier) => {
                  Button(this.policyValueLabel('trigger.external_tier', permissionExternalTierLabelKey(tier)), { type: ButtonType.Capsule })
                    .constraintSize({ minHeight: Tokens.controlBar })
                    .backgroundColor(this.policyDraft.policy.trigger.externalTier === tier && !draftFieldUnknown(this.policyDraft, 'trigger.external_tier') ? Colors.selectedFilterFill : Colors.control)
                    .fontColor(this.policyDraft.policy.trigger.externalTier === tier && !draftFieldUnknown(this.policyDraft, 'trigger.external_tier') ? Colors.selectedFilterInk : Colors.ink)
                    .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('caption'))
                    .maxFontScale(Tokens.typeMaxScale('caption'))
                    .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
                    .enabled(this.policyCanEdit && !this.policySaving)
                    .accessibilityText(tr('permission_policy_external_title') + ' · ' + this.policyValueLabel('trigger.external_tier', permissionExternalTierLabelKey(tier)))
                    .onClick(() => this.chooseExternalTier(tier))
                    .id('settings.permission_policy.external.' + tier)
                }, (tier:ExternalTriggerTier) => 'policy.external:' + tier + ':' + this.policyDraft.policy.trigger.externalTier + ':' + String(this.policyDraft.unknownFields.length) + ':' + String(this.policyEpoch))
              }.width('100%')
              Text(this.policyValueDesc('trigger.external_tier', permissionExternalTierDescKey(this.policyDraft.policy.trigger.externalTier)))
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(PhoneStyle.settingsSecondary)
                .width('100%')
            }.width('100%').padding({left:20,right:20,bottom:10}).alignItems(HorizontalAlign.Start)

            Column({space:Tokens.spaceS}) {
              Text(tr('permission_policy_automation_title'))
                .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('bodyUi'))
                .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                .fontWeight(FontWeight.Medium)
                .fontColor(PhoneStyle.settingsLabel)
                .width('100%').textAlign(TextAlign.Start)
              Flex({ wrap: FlexWrap.Wrap, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center, space: { main: LengthMetrics.vp(Tokens.spaceXs), cross: LengthMetrics.vp(Tokens.spaceXs) } }) {
                ForEach(AUTOMATION_TIERS.slice(), (tier:AutomationTier) => {
                  Button(this.policyValueLabel('trigger.automation_tier', permissionAutomationTierLabelKey(tier)), { type: ButtonType.Capsule })
                    .constraintSize({ minHeight: Tokens.controlBar })
                    .backgroundColor(this.policyDraft.policy.trigger.automationTier === tier && !draftFieldUnknown(this.policyDraft, 'trigger.automation_tier') ? Colors.selectedFilterFill : Colors.control)
                    .fontColor(this.policyDraft.policy.trigger.automationTier === tier && !draftFieldUnknown(this.policyDraft, 'trigger.automation_tier') ? Colors.selectedFilterInk : Colors.ink)
                    .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('caption'))
                    .maxFontScale(Tokens.typeMaxScale('caption'))
                    .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
                    .enabled(this.policyCanEdit && !this.policySaving)
                    .accessibilityText(tr('permission_policy_automation_title') + ' · ' + this.policyValueLabel('trigger.automation_tier', permissionAutomationTierLabelKey(tier)))
                    .onClick(() => this.chooseAutomationTier(tier))
                    .id('settings.permission_policy.automation.' + tier)
                }, (tier:AutomationTier) => 'policy.automation:' + tier + ':' + this.policyDraft.policy.trigger.automationTier + ':' + String(this.policyDraft.unknownFields.length) + ':' + String(this.policyEpoch))
              }.width('100%')
              Text(this.policyValueDesc('trigger.automation_tier', permissionAutomationTierDescKey(this.policyDraft.policy.trigger.automationTier)))
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(PhoneStyle.settingsSecondary)
                .width('100%')
            }.width('100%').padding({left:20,right:20,bottom:10}).alignItems(HorizontalAlign.Start)

            Divider().strokeWidth(Tokens.divider).color(PhoneStyle.settingsSeparator).margin({left:20,right:20})

            Column({space:Tokens.spaceXs}) {
              Text(tr('permission_policy_boundaries_title'))
                .fontSize(Tokens.typeSize('cardTitle', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('cardTitle'))
                .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                .fontWeight(FontWeight.Medium)
                .fontColor(PhoneStyle.settingsLabel)
                .width('100%').textAlign(TextAlign.Start)
              Text('• ' + tr('permission_policy_boundary_read_only'))
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(PhoneStyle.settingsSecondary).width('100%')
              Text('• ' + tr('permission_policy_boundary_irreversible'))
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(PhoneStyle.settingsSecondary).width('100%')
              Text('• ' + tr('permission_policy_boundary_credentials'))
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(PhoneStyle.settingsSecondary).width('100%')
              Text('• ' + tr('permission_policy_boundary_physical_lock'))
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(PhoneStyle.settingsSecondary).width('100%')
              Text('• ' + tr('permission_policy_boundary_privacy_outbound'))
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(PhoneStyle.settingsSecondary).width('100%')
            }.width('100%').padding({left:20,right:20,top:4,bottom:10}).alignItems(HorizontalAlign.Start)
              .id('settings.permission_policy.boundaries')

            Divider().strokeWidth(Tokens.divider).color(PhoneStyle.settingsSeparator).margin({left:20,right:20})

            Column({space:Tokens.spaceXs}) {
              Text(tr('permission_policy_scope_notes_title'))
                .fontSize(Tokens.typeSize('cardTitle', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('cardTitle'))
                .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                .fontWeight(FontWeight.Medium)
                .fontColor(PhoneStyle.settingsLabel)
                .width('100%').textAlign(TextAlign.Start)
              Text('• ' + tr('permission_policy_scope_global'))
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(PhoneStyle.settingsSecondary).width('100%')
              Text('• ' + tr('permission_policy_scope_session'))
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(PhoneStyle.settingsSecondary).width('100%')
              Text('• ' + tr('permission_policy_scope_launcher'))
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(PhoneStyle.settingsSecondary).width('100%')
              Text('• ' + tr('permission_policy_scope_legacy'))
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(PhoneStyle.settingsSecondary).width('100%')
            }.width('100%').padding({left:20,right:20,top:4,bottom:14}).alignItems(HorizontalAlign.Start)
              .id('settings.permission_policy.scope_notes')

            if (this.supervisionScope) {
              Divider().strokeWidth(Tokens.divider).color(PhoneStyle.settingsSeparator).margin({left:20,right:20})
              Column({space:Tokens.spaceXs}) {
                Text(tr('perm_settings_supervision_header'))
                  .fontSize(Tokens.typeSize('cardTitle', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('cardTitle'))
                  .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                  .fontWeight(FontWeight.Medium)
                  .fontColor(PhoneStyle.settingsLabel)
                  .width('100%').textAlign(TextAlign.Start)
                Button({type:ButtonType.Normal}) {
                  Row({space:Tokens.spaceS}) {
                    Column({space:Tokens.spaceXxs}) {
                      Text(tr('perm_settings_supervision_row'))
                        .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
                        .minFontScale(Tokens.typeMinScale('bodyUi'))
                        .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                        .fontColor(PhoneStyle.settingsLabel).width('100%').textAlign(TextAlign.Start)
                      Text(tr(supervisionScopeKey(this.supervisionScope)))
                        .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                        .minFontScale(Tokens.typeMinScale('caption'))
                        .maxFontScale(Tokens.typeMaxScale('caption'))
                        .fontColor(PhoneStyle.settingsSecondary).width('100%').textAlign(TextAlign.Start)
                    }.layoutWeight(1)
                    SymbolGlyph($r('sys.symbol.chevron_right')).fontSize('14vp').fontColor([Colors.secondary])
                  }.width('100%').constraintSize({minHeight:PhoneStyle.groupedRowHeight(this.environment.fontScale)})
                    .padding({left:20,right:20,top:8,bottom:8})
                }.width('100%').padding(0).backgroundColor(Color.Transparent)
                  .enabled(!this.form.savingAgentPermissions && this.model.connected && !Wire.bool(this.form.data,'read_only'))
                  .accessibilityText(tr('perm_settings_supervision_row') + ' · ' + tr(supervisionScopeKey(this.supervisionScope)))
                  .bindMenu(this.supervisionMenu).id('settings.permission_policy.supervision_scope')
                if (this.form.agentPermissionsNotice) {
                  Text(tr(this.form.agentPermissionsNotice))
                    .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('caption'))
                    .maxFontScale(Tokens.typeMaxScale('caption'))
                    .fontColor(Colors.danger).width('100%')
                    .id('settings.permission_policy.supervision_notice')
                }
              }.width('100%').padding({left:20,right:20,top:10,bottom:14}).alignItems(HorizontalAlign.Start)
                .id('settings.permission_policy.supervision')
            }
          }.width('100%').clip(true).alignItems(HorizontalAlign.Start).backgroundColor(Colors.card(this.elevated))
            .borderRadius(PhoneStyle.settingsGroupRadius)
            .border({width:PhoneStyle.surfaceEdgeWidth(0.5),color:PhoneStyle.cardBorder(this.environment.dark),radius:PhoneStyle.settingsGroupRadius})
            .shadow(PhoneStyle.cardElevation(this.environment.dark))
            .id('settings.permission_policy_home')
          Column().width(0).height(0).bindSheet($$this.policyConfirmOpen, this.policyConfirmSheetBuilder(), {
            height: SheetSize.MEDIUM,
            showClose: false,
            dragBar: true,
            backgroundColor: Colors.sheetBackground,
            onDisappear: () => {
              this.policyConfirmOpen = false;
              this.form.cancelPermissionPolicyConfirmation();
              this.policyEpoch++;
            }
          })
        }.width('100%').alignItems(HorizontalAlign.Start).margin({bottom:Tokens.spaceM})
      }
  }

}
