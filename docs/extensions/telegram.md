# Bring Telegram messages into the Inbox

Use the Telegram connector with your own account to bring existing conversations into
Persona. To talk to Persona through a private bot, choose [Telegram Bot](telegram-bot.md).

By default, eligible direct messages and mentions are marked as needing attention.
Muted and archived conversations are skipped. Set `triage_rules` to have the model
sort Telegram items instead. If the model does not sort an item, it keeps the default priority.

[Connector settings](../../extensions/telegram/persona-extension.json) · [Inbox examples](../../extensions/telegram/internal/tg/inbox_test.go)
