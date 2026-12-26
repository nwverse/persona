# Show Magpie allowances in the sidebar

Choose where Persona should read usage.

- **On the same computer as the Persona manager**, leave the remote address blank.
  The default local address needs no quota key.
- **On another computer**, save the remote HTTPS address first, then add a dedicated
  read-only Magpie quota key. A remote address takes precedence over the local one.

If an account is missing, check whether its provider reports periodic allowance windows.
An empty inclusion list allows all providers, but exclusions still win.
To replace account names with aliases, turn on **Hide account names (anonymous mode)**.

[Settings](../../extensions/magpie-usage/persona-extension.json) · [Provider filtering and remote access tests](../../extensions/magpie-usage/main_test.go)
