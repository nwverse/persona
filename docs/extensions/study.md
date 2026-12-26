# Choose a note source and daily review load

Select the computer that holds the notes, then check how it identifies a card.

- **Obsidian.** Set the vault path and enter the flashcard tag without its leading `#` in the [import settings](../../extensions/study/persona-extension.json).
- **Logseq.** Set the graph path. Mark a question block with `#card` and put the answer in its child blocks. The [Logseq importer](../../extensions/study/parse.go) uses its own card markers.

To catch up on existing cards, set `new_per_day` to zero. Reviews already due still
appear. Increasing the limit adds new cards after the due cards, taking into account
how many new ones you started today.

[How Study orders the review queue](../../extensions/study/sched.go)
