import { parseModelFallbackView } from '../core/ModelFallback';
import type { FallbackView } from '../core/ModelFallback';
import { Tokens } from '../design/Tokens';
import type { ClientModel } from '../models/ClientModel';
import { switchBackFromFallbackAction } from '../models/ConversationWave38Support';
import { ModelFallbackCard } from './ModelFallbackCard';

@ComponentV2
export struct ConversationFallbackSlot {
  @Param @Require model: ClientModel;
  @Param sessionData: Record<string, Object> | undefined = undefined;
  @Param viewingHistory: boolean = false;
  @Param active: boolean = false;

  @Local private dismissedRevision: string = '';
  @Local private busy: boolean = false;
  @Local private errorMessage: string = '';

  @Monitor('model.selected')
  private selectedChanged(): void {
    this.dismissedRevision = '';
    this.errorMessage = '';
  }

  private activeFallback(): FallbackView | null {
    if (this.model.selected.kind !== 'session' || this.viewingHistory) return null;
    const data = this.sessionData || this.model.selected.data();
    const view = parseModelFallbackView(data);
    if (!view || view.revisionKey === this.dismissedRevision) return null;
    return view;
  }

  private async handleSwitchBack(): Promise<void> {
    const owner = this.model;
    const row = owner.selected;
    if (!row || row.kind !== 'session' || !row.machine || !(row.session || row.id) || this.busy) return;
    const generation = owner.connectionGeneration();
    const scope = owner.scope();
    const target = owner.target();
    const admit = (): boolean => this.active && this.model === owner &&
      owner.owns(generation, scope) && owner.target() === target;
    this.busy = true;
    this.errorMessage = '';
    try {
      const result = await switchBackFromFallbackAction(owner, row.machine, row.session || row.id, admit);
      if (admit() && result.errorMessage) {
        this.errorMessage = result.errorMessage;
      }
    } finally {
      if (this.model === owner && owner.target() === target) {
        this.busy = false;
      }
    }
  }

  build() {
    if (this.activeFallback() !== null) {
      Column() {
        ModelFallbackCard({
          fallback: this.activeFallback()!,
          busy: this.busy,
          errorMessage: this.errorMessage,
          canSwitchBack: this.model.connected && !this.model.demo,
          onSwitchBack: (): void => { void this.handleSwitchBack(); },
          onDismiss: (): void => {
            const current = this.activeFallback();
            if (current) this.dismissedRevision = current.revisionKey;
            this.errorMessage = '';
          }
        })
      }
      .width('100%')
      .padding({ left: Tokens.page, right: Tokens.page })
      .id('chat.fallback.slot')
    }
  }
}
