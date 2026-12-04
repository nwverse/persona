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

## Current directions to compare

- C: keep one vertical card, with the result followed by larger evidence and collapsed criteria/details.
- D: use the same incumbent components; on Web only, place collapsed criteria/details beside the evidence inside the same card. Mobile keeps the same vertical hierarchy as C.

The initial generated A/B directions were rejected and withdrawn because they replaced the incumbent visual identity. The current prototypes reuse real serving component output and CSS. Review images and source measurements are delivered privately, not committed to this public repository. Screenshot content comes from the requested real task; simulated re-review states are labeled rather than presented as live facts.

The separate bulk-confirmation preview names the selected task and never submits an approval. Fullscreen and disclosures use local-only preview behavior; business actions are stubs. This checkpoint has no application code change or deployment. Current visual scope is the incumbent dark theme; light-mode and production before/after comparison remain deferred.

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

Prototype additions: returned-for-review and review-restored states in both current directions, mobile and Web. Request submission, confirmed delivery, and failed delivery must remain distinct. Durable pending state, deduplication for repeated Pass/reload, route failures, and current-revision review before unlocking are implementation acceptance criteria, not implemented behavior in this documentation-only PR.

## Current direction: preserve the existing Persona appearance

The owner rejected both initial directions because they replaced the incumbent visual language. Those images are withdrawn and are not approval to implement either layout.

The revised prototype uses a read-only snapshot of the actual serving Needs you list and the requested acceptance card, with its real text and stored screenshot. It reuses the exact serving CSS, font assets and rendered Button markup. Only the card's information order changes: result first, larger screenshot with inspection guidance, collapsed criteria and technical details, grouped footer actions, and the returned/re-reviewed states. No fictional conversation or replacement navigation is introduced.

Measured incumbent tokens: page `#111113`, surface `#161618`, field `#1b1b1e`, primary text `#f5f5f7`, secondary text `#a3a3ab`, link accent `#3d9aff`; card radius 14px and control radius 8px. Existing small Button is 28px high, with 12.5px type and normal weight on this card. Font stack starts with Inter and uses the existing system CJK fallbacks. These are captured values, not a new theme.

The static preview lives outside the repository and has no task API, message delivery, approval persistence or production route. Simulated re-review states are explicitly labeled; an unavailable change diff is shown as unavailable rather than invented. Desktop and mobile current-versus-proposed captures, style measurements and remaining limitations accompany the private review package. Keep this PR Draft and wait for explicit owner selection before functional implementation.

## Maintained design-system alignment

The owner identified the existing maintained design project. Its screens and all three design-system assets were read back before publishing revised review resources. The canonical source-components asset preserves a design document byte-identical to this checkout's root `DESIGN.md`; eight sampled runtime dark-theme tokens match it. The existing source component capture and relevant dark desktop/mobile reference images were inspected.

Differences are recorded in the private discrepancy ledger: project defaults are light while this card is dark; older derived palettes are not literal source tokens; generic Button weight is 500 while this card applies a normal-weight override; task-detail headings are not acceptance-tray headings; and an imported source screen's title does not accurately describe its PNG dimensions. Synthetic reference tasks are not substituted for the real task.

The native HTML source and accurate-width pixel references were added to that same maintained project. No new project, design-system asset or theme was created. Readback confirms the existing design-system contents and project theme are unchanged. Uploaded pixel references were downloaded and compared, with no changed pixels. These resources are source/PNG imports, not model-generated redraws. Private account screenshots remain in the local complete review package, with an explicit placeholder in the external component copy. This does not change the owner-selection or implementation gates.
