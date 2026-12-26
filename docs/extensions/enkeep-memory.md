# Pause background memory updates

Use `pause_background` when you want Enkeep Memory to stop scheduling automatic work.
A pass already running can continue until its next safe checkpoint. Seeing it finish a
step after you pause is expected.

Clear the setting to resume automatic scheduling. Check the configured time zone and
daily or weekly schedule if the next update is later than you expected.

[Scheduling settings](../../extensions/enkeep-memory/persona-extension.json) · [Pause and resume behavior](../../extensions/enkeep-memory/app.go)
