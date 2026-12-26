# Decide how much channel history to import

Set `history_days` before the Discord bot first sees a channel. That setting controls the
initial lookback, which defaults to 30 days and covers at most 500 messages per channel.
Later syncs resume from the last message, or from the start of the lookback window after a longer gap.
Increasing the window does not restart the initial import.

If a channel is missing altogether, check whether the bot can read it. Your own Discord
account may see channels the bot cannot.

[History setting](../../extensions/discord/persona-extension.json) · [Archive behavior](../../extensions/discord/archive.go)
