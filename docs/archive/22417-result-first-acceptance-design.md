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

- A: a single evidence-led vertical card, centered on Web and adapted to mobile. Lowest learning cost.
- B: an evidence workspace with a task list, larger evidence pane and concise decision area on Web; sequential evidence-first layout on mobile. Better for multiple reviews, with higher desktop density.

Inspire reference search and Google Stitch prototypes are pending. Prototype content is illustrative, not deployment evidence. The original supplied screenshot is unavailable in the current filesystem.

## Attachment investigation

Investigate how task-bound registered artifacts interact with final-turn fallback extraction from a linked Agent session. A later archive in the same session must not silently become evidence for an earlier task. Exact incident attribution and file/line findings remain pending; no repair is included here.

## Stop conditions and later work

Keep this PR Draft. Stop after delivering prototype images, reference sources and trade-offs for explicit owner selection. Only after selection: implement the approved direction, fix attachment scope, run focused tests and demonstrate removal of each fix makes its test fail. The designated deployment Agent owns deployment. Serving before/after screenshots and main-conversation acceptance are required before Ready. No merge or deployment is authorized in this checkpoint.
