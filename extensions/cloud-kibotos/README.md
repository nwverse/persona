# Kibotos

A provider of Persona's `cloud_hosts` extension point for Kibotos workspaces. It lists your workspaces on the
computers' page, shows whether each is running and when Kibotos stops it, and starts and stops them.

Kibotos is paid: it has no free allowance. So this extension creates nothing. Create a workspace in Kibotos's
dashboard and it shows here.

## Set up

1. In the Kibotos dashboard, create an organization API key with the `workspaces` scope, read and write, for the zones
   you use.
2. Paste it in the extension's settings.
3. Optionally set how long a started workspace runs. Kibotos stops one after an hour when a start says nothing.

The facts above, with Kibotos's pages for each, are in
[docs/extensions/cloud-providers.md](../../docs/extensions/cloud-providers.md).

## Develop

```sh
go -C extensions/cloud-kibotos test -race -count=1 ./...
```

The tests run against a mock of Kibotos's API; nothing reaches Kibotos.
