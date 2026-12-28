# Choose whether to open a pull request

By default, Persona asks Cursor Cloud to open a pull request when a task finishes.
To review the work first, turn off automatic pull requests in the extension settings.
An explicit choice for a task takes precedence over that default.

For a repository task, an empty starting reference falls back to the configured base branch.
Only when both are blank does the repository default apply. A direct push requires a branch.
A task based on an existing pull request ignores the base branch setting.

[Launch settings](../../extensions/cursor-cloud/persona-extension.json) · [Launch examples](../../extensions/cursor-cloud/cursor_test.go)
