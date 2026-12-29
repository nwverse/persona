# Devsky

A provider of Persona's `cloud_hosts` extension point for Devsky machines. It lists your machines on the computers'
page, shows whether each is the free one and when Devsky removes an idle one, and opens your Devsky account.

## Read this first

- **Stopping a Devsky machine deletes its disk**, and Devsky keeps no backup. So there is no Shut down button here, and
  no other action that stops a machine. A machine is removed only by deleting it, which you confirm yourself, in
  every mode of the assistant; the confirmation says that its disk is lost.
- **A free machine is removed after 30 idle minutes** (median CPU under 0.2%), unless your account has an active
  subscription or Priority pass. A running paid machine may be removed when its average CPU over 24 hours is under
  0.2%. This extension keeps nothing alive. A free machine is for a short task, not for a computer that stays.
- **Nothing is started from here.** Devsky does not let its free machine start from a VPN, proxy or datacenter and
  does not say whose network it checks. Start the machine yourself on Devsky's site; it then shows here.

## Set up

1. On Devsky, create an Agent API key with the scopes `vm:read` and `vm:write`. Keys last 30 days by default and 90
   at most, so it has to be replaced.
2. Paste it in the extension's settings.

The facts above, with Devsky's pages for each, are in
[docs/extensions/cloud-providers.md](../../docs/extensions/cloud-providers.md).

## Develop

```sh
go -C extensions/cloud-devsky test -race -count=1 ./...
```

The tests run against a mock of Devsky's API; nothing reaches Devsky.
