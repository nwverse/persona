# GitHub Codespaces

A provider of Persona's `cloud_hosts` extension point for GitHub Codespaces. It lists your codespaces on the computers'
page, shows whether each is running and who pays for it, starts and stops them, opens them in the browser, and creates
and deletes 2-core ones of one repository after you confirm.

## Set up

1. Create a repository for new codespaces that holds nothing private: GitHub puts a token for it inside every
   codespace created from it.
2. Create a fine-grained personal access token limited to that repository, with the repository permissions
   **Codespaces** (read and write), **Codespaces lifecycle admin** (read and write) and **Codespaces metadata** (read).
3. In the extension's settings, paste the token and name the repository as `owner/name`.
4. If your GitHub account has no payment method, name it under **Accounts without a payment method**: `default` for
   a single token, or the name before the `=` of a `name=token` line. For that account GitHub blocks codespaces when
   the month's included usage is used up instead of charging, and a new 2-core codespace is shown as free. For every
   account you do not name, its cost is shown as unknown and the assistant does not create one.

## What it does and does not do

- Only a machine GitHub lists with exactly two cores is created. Without one nothing is created.
- A codespace an organization pays for is listed and marked, and is not started or created unless you turn that on.
- A new codespace stops after 30 idle minutes and is deleted 7 days after it stopped; both are settings (5 to 240
  minutes, 1 to 30 days). GitHub stops any codespace after 12 hours of running.
- A codespace whose retention period at GitHub is 0 is deleted the moment it stops. It has no Shut down here, and says
  why.
- Deleting says what GitHub reports as uncommitted or unpushed in the codespace's repository.

The facts above, with GitHub's pages for each, are in
[docs/extensions/cloud-providers.md](../../docs/extensions/cloud-providers.md).

## Develop

```sh
go -C extensions/cloud-codespaces test -race -count=1 ./...
```

The tests run against a mock of GitHub's API; nothing reaches GitHub.
