# Cloud Hosts

[Documentation](../../docs/extensions/cloud-hosts.md) · [All extensions](../../docs/README.md)

Cloud Hosts is a provider for Persona's `cloud_hosts` extension point: it lists the servers and serverless containers you run, says whether each is running, and starts, shuts down, restarts or redeploys them, reads their addresses back, takes snapshots and opens their console, from the computers' page, the offline sheet's **Start and reconnect** and the assistant. It covers Amazon EC2, Lightsail and App Runner, Google Compute Engine and Cloud Run (Services and Jobs), Oracle Cloud Infrastructure (with a keep-alive check for Always Free instances), Fly.io Machines, Render, Lightning AI Studios, LiveTerminal, Pterodactyl / Pelican, SolusVM 1 and 2, Virtualizor, Proxmox VE, Hetzner Cloud, DigitalOcean, Vultr, and servers without an API through your own webhooks and reachability probes.

Request signing (AWS Signature Version 4, Google service-account JWT, OCI HTTP signatures) is plain Go standard library; no vendor SDK is bundled. Credentials live in the hub's sealed secrets and never appear in an answer, an error, a log or a console link.

See the [full guide](../../docs/extensions/cloud-hosts.md) for the provider matrix, every setting and secret, the custom host syntax and the network the program reaches.

## Lightning AI Studios

The provider lists the Studios of every teamspace the key can reach and starts and stops them. The requests are the ones Lightning's own [Python SDK](https://pypi.org/project/lightning-sdk/2026.12.23/) sends; Lightning does not document the REST API itself. It has been tested against a fake API only, never against a real account.

### Setting it up

1. In the Lightning AI organization's settings, an administrator creates a **service account**, gives it the **Member** role in the teamspaces to manage and copies its key, which starts with `lit_sa_` ([Manage service accounts](https://lightning.ai/docs/platform/team-management/organizations/manage-service-accounts)).
2. Paste the key into this extension's **Lightning AI service-account key** setting. It is a sealed secret; the access token it is exchanged for stays in memory.

- **Not confirmed: free and personal accounts.** Service accounts belong to an organization. [Creating an organization is free](https://lightning.ai/docs/platform/overview/setups/startups), but the free plan is probably not enough. Lightning does not say so for service accounts in general, yet its [`lightning code` page](https://lightning.ai/docs/platform/developers/reference/cli/code) asks for a service-account key from an organization with a Pro, Teams or Enterprise plan. Look for **Service accounts** in your organization's settings before relying on this; without a key this provider cannot be used. Older personal API keys are not accepted here.
- A key lasts 30 days to 1 year, 90 days by default. When it expires, the provider says that Lightning refused the key.
- **Member** is enough: it [can start Studios and jobs](https://lightning.ai/docs/platform/team-management/organizations/manage-service-accounts). A role that is too small shows as Lightning's own refusal.

### After a restart

Files in the home folder, the conda environment and packages installed with apt are kept. [Running programs are not](https://lightning.ai/docs/platform/build/ai-studio), so **Persona Link does not come back by itself**: start it from `~/.lightning_studio/on_start.sh`, which [runs each time the Studio starts](https://lightning.ai/docs/overview/ai-studio/on-start-actions). Without that, starting may use credits while the computer stays offline in Persona; the provider says so before you start it.

### Machine, price and credits

- Persona asks for no machine, so Lightning decides. Its SDK says that is the machine saved on the Studio, which can be a paid GPU; its [auto-sleep page](https://lightning.ai/docs/platform/build/ai-studio/auto-sleep) says a Studio that slept comes back on the teamspace's default machine. The provider names the saved one and says that it may differ.
- A stopped Studio has no price in Lightning's answer, so it reads "price not reported"; see [Pricing](https://lightning.ai/pricing). Lightning bills in credits, and [1 credit is 1 US dollar](https://lightning.ai/docs/platform/overview/faq/billing). The API does not say whether its `balance` and `price` numbers are credits, so they are shown as reported, without a unit.
- Lightning can accept a start and only then find no free machine or no credits. The provider watches for that for a few seconds and answers with Lightning's reason; a later one shows in the Studio's notes.
- The provider's own words come in English and Chinese, as for every provider of this extension; Lightning's are passed on as written.

### Lightning's own rules

Read on 2026-12-25; Lightning can change them.

| Rule | Source |
| --- | --- |
| The free plan runs one CPU Studio for free, and it has to be restarted every 4 hours | [Pricing](https://lightning.ai/pricing) |
| An idle Studio sleeps after 10 minutes by default; the free plan can choose 2 or 10 minutes | [Auto-sleep](https://lightning.ai/docs/platform/build/ai-studio/auto-sleep) |
| A program that only waits for requests does not count as activity, so Persona Link alone may not keep a Studio awake | [AI Studio](https://lightning.ai/docs/platform/build/ai-studio) |
| A sleeping Studio costs no compute; its storage is still billed | [Auto-sleep](https://lightning.ai/docs/platform/build/ai-studio/auto-sleep) |
| The first 10 GB of storage are free | [Billing](https://lightning.ai/docs/platform/overview/faq/billing) |
| When the credits run out, Lightning warns and then shuts down all workloads and Studios | [Billing](https://lightning.ai/docs/platform/overview/faq/billing) |

Unclear in Lightning's pages: the free plan's storage limit ([Pricing](https://lightning.ai/pricing) says 50 GB, [Billing](https://lightning.ai/docs/platform/overview/faq/billing) 200 GB), the size of its credit grant, and whether the 4-hour limit stops a Studio or starts charging for it.

## LiveTerminal

The provider lists your VPSs and, with a write token, starts and stops them. It uses the [MCP server LiveTerminal documents](https://docs.liveterminal.ai/mcp/), because no REST reference for VPSs is published. The documentation names the tools but not the fields of their answers, so the adapter accepts the usual spellings and leaves out what it does not find. It has been tested against a fake server only, never against a real account.

1. In the LiveTerminal dashboard, open **API tokens** and make a token with the **read** role (or run `lt auth token create --name persona --role read`).
2. Paste it into this extension's **LiveTerminal API token** setting.

The tools a token sees follow its scopes: with a read token Persona offers no Start or Shut down. Creating, resizing, sleeping, restoring and deleting are never offered, and neither is taking a snapshot. The console link opens the dashboard's start page.

## Layout

```text
main.go, app.go          The program: providers built from the configuration and the secrets
internal/core            The adapter contract and the provider: idempotency, schema limits, redaction
internal/aws             EC2, Lightsail and App Runner, Signature Version 4
internal/gcp             Compute Engine and Cloud Run (Services + Jobs), service-account OAuth2
internal/oci             OCI Compute, HTTP signatures, the keep-alive check
internal/fly             Fly.io Machines
internal/render          Render services
internal/lightning       Lightning AI Studios
internal/liveterminal    LiveTerminal, over its MCP server
internal/pterodactyl     Pterodactyl and Pelican client API
internal/solusvm         SolusVM 1 client API and SolusVM 2
internal/virtualizor     Virtualizor end-user API
internal/proxmox         Proxmox VE
internal/hetzner, internal/digitalocean, internal/vultr
internal/generic         Custom hosts: webhooks, probes, renewal dates
```

## Verify

```sh
go -C extensions/cloud-hosts vet ./...
go -C extensions/cloud-hosts test -race -count=1 ./...
scripts/extensions/package.sh cloud-hosts
```
