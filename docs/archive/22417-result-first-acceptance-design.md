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
