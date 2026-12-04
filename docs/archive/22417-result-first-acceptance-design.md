# Result-first task acceptance: design review gate

Refs #22417.

Audience: everyday users deciding whether completed work meets their request.
This is a design and investigation checkpoint, with no functional changes.

## Proposed hierarchy

1. Task title and review status.
2. One plain-language result sentence.
3. Large screenshot, an instruction describing what to inspect, and fullscreen access.
4. Collapsed criteria summary with satisfied/total semantics preserved.
5. Collapsed technical details and task-scoped attachments.
6. One fixed action group: Approve, Return, Ask.

Bulk approval must first list the exact affected tasks for confirmation. Waiting copy must describe a verified impact or explicitly say that the impact is unknown.

## Directions to compare

- A: a single evidence-led vertical card, centered on Web and adapted to mobile. Lowest learning cost and the smaller change to the existing review card. The Web evidence area is less expansive than direction B.
- B: an evidence workspace with a task list, larger evidence pane and concise decision area on Web; sequential evidence-first layout on mobile. Better for multiple reviews, with higher desktop density and a larger layout change. Navigation in the generated images is contextual placeholder content, not approval to replace existing application navigation.

Inspire reference search returned eight matches. Two Google Stitch directions now have mobile and Web review images, with a separate bulk-confirmation state. Images and source references are delivered privately for owner selection, not committed to this public repository. Prototype content is illustrative, not deployment evidence. The original supplied screenshot is unavailable in the current filesystem.

The separate confirmation image lists three illustrative tasks by name and requires an explicit confirmation. Fullscreen, collapsible criteria and the decision dock are design affordances only: their functional behavior has not been implemented or tested. Dark mode and live before/after comparison remain deferred.

## Attachment investigation

Investigate how task-bound registered artifacts interact with final-turn fallback extraction from a linked Agent session. A later archive in the same session must not silently become evidence for an earlier task. Exact incident attribution and file/line findings remain pending; no repair is included here.

## Stop conditions and later work

Keep this PR Draft. Stop after delivering prototype images, reference sources and trade-offs for explicit owner selection. Only after selection: implement the approved direction, fix attachment scope, run focused tests and demonstrate removal of each fix makes its test fail. The designated deployment Agent owns deployment. Serving before/after screenshots and main-conversation acceptance are required before Ready. No merge or deployment is authorized in this checkpoint.

## Delivery-change refusal and supervisor re-review

Refs the additional owner request recorded on #22417. A refused Pass must not leave an unchanged card and a transient error toast. Submit a re-review request to the task's owning supervisor conversation; keep the card as returned for supervisor review, explain the changed delivery inputs, and disable Pass. Restore it only after a fresh supervisor review covers the current delivery revision. Never mark the task approved on the owner's behalf.

Source trace at `b72b125ab7f1c680f2c6fd94a06067c6dba5b189`:

- `server/internal/assistant/acceptance_reply.go:475`: owner Pass uses the latest review's verified delivery guard. Lines 482–499 restore the pending owner response after failure; only investigation finding errors explicitly trigger their own supervisor notice there.
- `server/internal/db/todo_supervision.go:277`: changed stage PR/PRs returns `ErrTodoDeliveryChanged`; line 341 compares repository-link revision. `server/internal/assistant/supervise_review_delivery.go:76` also rejects a changed completion mode.
- `server/internal/assistant/todo_accept_route.go:95`: these delivery errors become HTTP 422, code `todo_accept_delivery_changed`; the branch returns without requesting a delivery re-review.
- `server/internal/i18n/locales/zh-Hans/assistant-reports.json:235`: the existing human-facing message asks the owner to tell the supervisor.
- `web/src/lib/accept-brief.ts:50`: the 422 is rethrown rather than projected into a persistent review state. `web/src/views/assistant/Brief.tsx:150` resets to idle and shows the generic failure toast.

The response currently does not carry an old/new delivery diff. Prototypes must label example changes as illustrative; implementation must derive specific changes from authoritative old/current records, never infer them from the translated error string. Existing supervisor routing (`server/internal/assistant/supervise_leader.go:265` and `server/internal/assistant/supervise_queue.go:202`) distinguishes task supervisors and legacy routes; do not hard-code Main chat as the destination.

Prototype additions: returned-for-review and review-restored states in both A/B directions, mobile and Web. Request submission, confirmed delivery, and failed delivery must remain distinct. Durable pending state, deduplication for repeated Pass/reload, route failures, and current-revision review before unlocking are implementation acceptance criteria, not implemented behavior in this documentation-only PR.
