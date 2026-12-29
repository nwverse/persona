# InstaBox

A provider of Persona's `cloud_hosts` extension point for InstaBox sandboxes. It lists your sandboxes on the computers'
page, shows whether each is running and whether it is billed, starts and stops them, and creates and deletes one of the
size your workspace allows after you confirm.

## Set up

1. In the InstaBox dashboard, create an API key restricted to the scopes `machines:read`, `machines:write` and
   `machines:delete`.
2. Paste it in the extension's settings. Leave **Workspace** empty for your personal workspace.
3. Optionally list **Allowed domains**: a new sandbox may then connect only to those names.

## What it does and does not do

- The size of a new sandbox is the first of the sizes InstaBox lists for the workspace; no other is asked for.
- A free workspace's sandbox is shown as free, a paid workspace's as paid. The assistant creates only free ones.
- When InstaBox wants a payment card on file first, the offer is shown as blocked with the reason. Persona adds no
  card and upgrades nothing.
- A new sandbox is kept until you delete it. Deleting cannot say what is inside, so the confirmation says that it may
  hold unsaved work.

The facts above, with InstaBox's pages for each, are in
[docs/extensions/cloud-providers.md](../../docs/extensions/cloud-providers.md).

## Develop

```sh
go -C extensions/cloud-instabox test -race -count=1 ./...
```

The tests run against a mock of InstaBox's API; nothing reaches InstaBox.
