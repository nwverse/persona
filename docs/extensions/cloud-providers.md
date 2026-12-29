# Cloud host providers

How a vendor of rented machines becomes a provider of the `cloud_hosts` extension point
([machine-cloud-ops.md](../design/machine-cloud-ops.md)), and what the providers in this repository do.

**Who it serves.** People who work with Agents on machines they rent, and extension authors who add a vendor. Nothing
here changes what a person without such an extension sees.

## One extension per vendor, one shared kit

A provider is an ordinary extension that contributes `cloud_hosts`. The extension manager already finds every such
contribution of every installed extension, asks each program on its own, and lists a provider that fails beside the
ones that work. So a vendor is installed, switched off, upgraded and uninstalled by itself, from the market or a
package, through the same preview and consent as any extension; it holds only its own secrets and reaches only the
hosts its own manifest names. There is no second plug-in mechanism inside an extension, and no directory to scan
besides the manager's installed extensions.

What providers share is a library, `pluginkit/cloudkit`, compiled into each program:

| Part | What it does |
| --- | --- |
| `Adapter` | The vendor's side: list, read one, act, snapshots. The only required interface. |
| `Offerer`, `Creator`, `Deleter` | Optional: what can be created now, creating, what a delete would lose, deleting. An adapter without them answers `unknown_method` and the hub offers nothing. |
| `Provider` | Stands between an adapter and the hub: the idempotency record, the marker and count rules of a create, the rollback rule, the limits of `cloud.schema.json`, redaction of every credential. |
| `Host` | One `Provider` per contribution of the manifest, built from the hub's `initialize`. |
| `Profile` | `cloud-provider.json`, below. |
| `cloudkittest` | Holds answers to the schema, looks for leaked credentials, holds the profile to the manifest and the adapter. |

`extensions/cloud-hosts` keeps its eighteen providers and their ids, settings, secrets and bindings. Its
`extensions/cloud-hosts/internal/core` package is now a set of aliases of `cloudkit`, so its adapters did not change.

### Rules cloudkit holds for every provider

- **A request id creates once.** The same `request_id` again is answered from the record. A refusal is not kept:
  it changed nothing, and its reason may pass.
- **The agreed cost travels with the request.** `cloud.create` carries the cost the person agreed to. The provider
  reads its offer once more and creates nothing when it reads another cost.
- **What a request already made is found first**, before its offer is read: by then the offer may read as used up by
  that very instance. `find_only` does only this and creates nothing.
- **What exists is read from the vendor, not remembered.** An instance made for Persona carries a marker derived from
  the request id (`cloudkit.Marker`) where the vendor keeps it: a name, a label, metadata. Before a create the
  account's marked instances are read. One with this request's marker is the answer (the first answer was lost, or the
  program restarted). An account that already holds its share (`DefaultMaxManaged`, one) is refused, naming what is
  there. When the read fails nothing is created.
- **One create per account at a time.** From reading what exists to the end of the create an account's creates wait
  for each other, so two requests cannot both find nothing and both create. A request that ends while it waits asked
  the vendor nothing.
- **An unknown outcome is never created twice.** A create that got no answer, or one that says nothing, stays
  unsettled: it is written to the extension's data directory before the vendor is asked, so a restart keeps it. Asked
  again, the same request only looks for its marker and answers that the outcome is still unknown while the vendor
  does not list the instance (a list may lag behind a create). Another request for that account waits
  `UnsettledHold` (ten minutes), after which the vendor's list is taken as the truth. A vendor that takes the request
  id as its own idempotency key (`Resender`) is sent the same create again instead. A program without a data directory
  remembers this only while it runs. A record that cannot be read, is damaged or holds no record stops every create
  until it is put right: only a file that is not there is an empty record.
- **A list is read whole or not trusted.** `Managed` answers an error when it stopped at a page limit, since a marked
  instance may be on a page it did not read.
- **One credential, one account.** A setup that gives the same credential under two account names is refused: the
  count and the one-at-a-time rule are per account.
- **Only what a create's own answer named is removed again.** An adapter's `Create` returns the instance the vendor's
  answer named, also when a later step failed; the provider then deletes that one instance. An instance found by its
  marker or a search is never deleted on the provider's own initiative.
- **A delete of what is gone is done.** A delete whose answer was lost finds nothing left after a restart.
- **Unknown stays unknown.** A cost the adapter cannot read is `unknown`; unsaved work the vendor does not report is
  `unknown`. Neither is ever turned into `free` or `no`.
- **No credential leaves.** Every word of every answer goes through the redactor; an id that carries a credential is
  dropped.
- **Words are shown as they read.** Format characters that are not seen but change what is (zero-width ones, those
  that turn the text around) are removed from every word of a provider.
- **What running costs** (`CloudInstance.billing`) is sent only to a hub with the `cloud_lifecycle` capability; an
  older hub would refuse the whole instance for a field it does not know.

### What the extension manager already holds for every provider

A provider gets these from being an extension, with nothing of its own to write:

- **Switched off, it does not run and is not a provider.** The manager stops a disabled extension's program
  (`TestExtensionRuntimeContextFallbackAndExplicitDisable`), lists none of its providers and refuses an action on its
  instances with `provider_off`, keeping the binding (`TestCloudRoutes`).
- **It is handed its own secrets only.** The registry reads the secrets stored under the extension's own id and hands
  over only the names its manifest declares; a secret it does not declare cannot be set for it
  (`TestCloudProvidersAreIsolated`, with the manifests of `cloud-codespaces` and `cloud-instabox`).
- **One that fails does not take the others down.** Each program is asked on its own; a failure is a line in
  `problems` beside the others' instances and offers (`TestCloudRoutes`, cloudhost's `TestRoutes`).

### The profile: `cloud-provider.json`

The manifest has the name, version, `engines`, settings, secrets and `permissions.network`. The profile, embedded
beside it, holds the rest:

```json
{
  "contract": 1,
  "tier": "free_allowance",
  "free": {"summary": "…", "card": "no", "verified_on": "2026-12-27", "sources": ["https://…"]},
  "capabilities": ["list", "start", "stop", "console", "offers", "create", "delete"],
  "limits": ["max_runtime", "idle_stop", "auto_delete"],
  "hosts": ["api.example.com"]
}
```

- `tier`: `free_allowance` (a recurring allowance with no end date), `trial` (a one-time credit or a limited time),
  `paid`, or `not_a_computer` (it cannot keep a program running).
- `free.card`: whether the vendor wants a payment card before the free use (`yes`, `no`, `unknown`), with the date the
  vendor's own pages were read and their addresses.
- `limits`: `stop_destroys_disk`, `create_on_web_only`, `no_datacenter_start`, `max_runtime`, `idle_stop`,
  `auto_delete`, `idle_delete`, `manual_renewal`, `no_public_api`.
- `cloudkittest.CheckProfile` fails a provider whose `hosts` are not its `permissions.network`, or that claims
  `offers`, `create` or `delete` without implementing them.

How a limit shows to people:

| Limit | In the provider |
| --- | --- |
| A stop loses the disk | No `stop` action. A custom action with safety `destructive` and a sentence that says so, so the hub asks for the destructive confirmation. |
| The vendor creates only on its site, wants a card first, or refuses this network | The offer carries `blocked` (the reason) and `url` (the vendor's page). A blocked offer is shown and never created. A provider does not work around a vendor's rule. |
| No public API | The smallest provider: `Adapter` only, instances from the settings, the single action `console`. `ExampleProvider` in `pluginkit/cloudkit` is one. |

### Adding a vendor

1. `python3 scripts/gen/new_extension.py cloud-<vendor> --out extensions/cloud-<vendor> …`, then make its program a
   `cloudkit.Host` as `extensions/cloud-codespaces/main.go` does. The `ext.Methods` literal names the calls the program
   answers.
2. Write the adapter against the vendor's documented API only, and `cloud-provider.json` from the vendor's own pages.
3. Test against a mock of the vendor: the allowance used up, no permission, a rate limit, a create that times out, a
   lost answer and a retry, a second create, a delete cut off, a state the adapter does not know, a credential in an
   error.
4. Add its entry to `catalog/l10n.json` and `catalog/icon-sources.json`, with the shared tag `Cloud Hosts`.

Nothing in `cloud-hosts` or in Core changes, and neither is rebuilt.

### Finding the providers

Every provider carries the market tag `Cloud Hosts`, and the market searches tags, so that search lists them all.
What is missing: the computers' page does not point there. A person who installed Cloud Hosts and looks for another
vendor has to know to search the market; a line under the cloud servers' list that opens that search is left to the
work on recommendations.

### Moving a provider out of `cloud-hosts`

Not done, and not possible yet without losing something: a binding names its extension, and secrets are sealed per
extension. Core can rename one extension to another (`replaces`), not split one into several. Until it can, the
eighteen stay where they are; a provider that leaves must carry its settings, secrets and bindings through a Core
hand-off designed for that.

## GitHub Codespaces (`cloud-codespaces`)

Lists the codespaces of each token, starts and stops them, opens them in the browser, and creates and deletes 2-core
ones of one configured repository. Checked on 2026-12-27 against GitHub's documentation:

| Fact | Source |
| --- | --- |
| GitHub Free personal accounts include 120 core-hours and 15 GB-month of storage a month (Pro: 180 and 20); a 2-core machine has an included-usage multiplier of 2, so about 60 hours. Organizations have no free quota. | [GitHub Codespaces billing](https://docs.github.com/en/billing/concepts/product-billing/github-codespaces) |
| Storage is measured "while the codespace … exists", so a stopped codespace still uses the storage allowance. | same |
| Without a valid payment method "usage is blocked once you use up your quota". | same |
| A codespace stops after 30 idle minutes by default; the timeout is 5 to 240 minutes. It has "a maximum lifetime of 12 hours" of running however busy. | [Lifecycle](https://docs.github.com/en/codespaces/about-codespaces/understanding-the-codespace-lifecycle), [Timeout](https://docs.github.com/en/codespaces/setting-your-user-preferences/setting-your-timeout-period-for-github-codespaces) |
| A stopped codespace is deleted after its retention period, 0 to 30 days (30 by default), "irrespective of whether a codespace contains unpushed changes". | [Automatic deletion](https://docs.github.com/en/codespaces/setting-your-user-preferences/configuring-automatic-deletion-of-your-codespaces) |
| Endpoints, the machines of a repository with their `cpus`, the codespace's `billable_owner` and `git_status`. | [REST: codespaces](https://docs.github.com/en/rest/codespaces/codespaces), [REST: machines](https://docs.github.com/en/rest/codespaces/machines) |

- **Two cores, by GitHub's number.** The machine is the one whose `cpus` is 2 in the repository's machines list. Names
  are not read. Without one the offer is blocked; a larger machine is never created instead, and a codespace GitHub
  made larger than asked is removed again.
- **Cost, account by account.** GitHub's API does not tell a token whether its account has a payment method. An
  account's offer is `free` only when the user named that account under "Accounts without a payment method"
  (`default` for a single token); every other account's is `unknown` and the assistant does not create in it. What is
  left of the month's allowance is shown as unknown.
- **Who pays must be the person.** The offer is free only when GitHub names the person as the payer. A payer GitHub
  leaves out or does not type makes the offer `unknown` and blocked. A codespace that was agreed to as free and comes
  out paid for by anyone else, also with organization-paid codespaces on, is removed again.
- **A retention period of 0.** GitHub deletes such a codespace the moment it stops, "irrespective of whether a
  codespace contains unpushed changes". It offers no stop and says why; a stop is refused when the period reads 0 at
  the time it runs. New codespaces are asked for with 1 to 30 days, never 0.
- **Organizations.** A codespace whose `billable_owner` is an organization says so in its line, is not started, and
  none is created, until "Use codespaces an organization pays for" is on.
- **Token.** A fine-grained personal access token limited to the repository, with the repository permissions
  Codespaces (read and write: list, read, create, delete), Codespaces lifecycle admin (read and write: start, stop) and
  Codespaces metadata (read: the machines). A classic token needs the `codespace` scope.
- **A lost answer.** GitHub has no idempotency key for a create. A create whose outcome is unknown is only looked for
  by its marker (the codespace's display name); while GitHub's list does not show it the request answers that the
  outcome is still unknown and no second create is sent, after a restart either. A 503 to a create is such an unknown
  outcome: GitHub's reference says only "Service unavailable".
- **Known limits.** The marker is the first word of the codespace's display name: renamed at GitHub, the codespace
  is no longer counted as the account's sandbox, and another can be created. An account with more than 500 codespaces
  gets no new one from here.
- **Deleting.** `git_status` with uncommitted or unpushed changes is unsaved work; a clean one is none in the
  repository; without one it is unknown.

## InstaBox (`cloud-instabox`)

Lists the sandboxes of each API key, starts and stops them, and creates and deletes one of the default size of the
workspace's own `allowedSpecs`. Checked on 2026-12-27 against [the API overview](https://instabox.sh/docs/api.md), the
[OpenAPI description](https://api.instabox.sh/v1/openapi.json), [the errors](https://instabox.sh/docs/reference/errors.md)
and [the pricing page](https://instabox.sh/pricing):

- **Free plan.** One sandbox that is never billed (`Machine.free`), paused after 30 idle minutes, which cannot be
  changed. A new account must add a card first (`card_required`, "the card is not charged"): the offer is then blocked
  and the person adds it themselves. A paid workspace's offer is `paid`.
- **Operations.** Create, start, stop and delete answer 202 with an operation; the provider answers `accepted` and the
  sandbox's state says the rest. The hub's request id is the `Idempotency-Key`; a delete sends `X-Confirm-Delete` with
  the sandbox's id.
- **Errors by code.** A 402, `card_required`, `template_not_allowed` or `spec_not_allowed` is `refused` with InstaBox's
  words, and nothing is upgraded; `quota_exceeded` and `no_capacity` are `capacity`.
- **Network policy.** With "Allowed domains" set, a new sandbox is created with `networkPolicy.outbound: restricted`
  and may connect only to those names.
- **API key.** Restricted to the scopes `machines:read`, `machines:write` and `machines:delete`.
- **A lost answer.** InstaBox answers a repeated `Idempotency-Key` with the first create's operation for 7 days, so a
  create whose outcome is unknown is sent again with the same key, also when the workspace reads as full by then (its
  one free sandbox may be the one that create made).
- **Known limit.** An account with more than 500 sandboxes gets no new one from here.
- **Not used.** `deleteAfterSeconds` (at most 24 hours from creation): a new sandbox is kept until it is deleted.

## Kibotos (`cloud-kibotos`)

Lists the workspaces of each API key and starts, stops and force-stops them. Checked on 2026-12-27 against
[the pricing page](https://kibo.to/pricing), [the API reference](https://docs.kibo.to/en/docs/api/), the
[lifecycle](https://docs.kibo.to/en/docs/docs/lifecycle/) and [timeouts](https://docs.kibo.to/en/docs/docs/timeouts/)
pages and the [OpenAPI description](https://api.kibo.to/v1/openapi.json):

- **Paid.** No free compute and no credit; only the first 10 GiB of a workspace's root disk is not charged. The one
  offer says `paid` and is blocked with a link to Kibotos's dashboard: nothing is created from here, by the assistant
  or by a person. The API has no call that reports usage or quota, so no amount is shown.
- **Start and stop.** A start names how long the workspace runs (a setting, an hour by default), since Kibotos stops
  a started workspace after an hour when the start says nothing. Only the seconds are sent, not what happens when
  they are up: `WorkspaceTimeoutInput.action` is optional and "defaults to `stop`", and Kibotos does not say whether
  naming an action on a start replaces one the workspace already has (a `delete` that "stays armed while stopped").
  Whether a start's default itself replaces it is not stated either; a workspace with such a timeout shows when
  Kibotos deletes it. Force stop is Kibotos's stop "at once", after which
  recent writes may be lost. The hub's request id is the `Idempotency-Key`.
- **States.** `failed` and a status the adapter does not know are unknown, with Kibotos's own word; Kibotos starts a
  workspace from `stopped` or `failed`.
- **API key.** An organization key with the `workspaces` scope, read and write, for the zones in use.
- **Not found on the vendor's site.** A terms of service page, and whether sign-up needs a payment card.

## Devsky (`cloud-devsky`)

Lists the machines of each API key and opens the Devsky account. Checked on 2026-12-27 against
[the terms](https://devsky.cloud/legal/terms), [the legal notice](https://devsky.cloud/legal/notice),
[the pricing page](https://devsky.cloud/pricing), [llms.txt](https://devsky.cloud/llms.txt) and the
[Agent API description](https://devsky.cloud/agent-openapi.json) (version 1.4.0):

- **A stop loses the disk.** The terms say "A stopped, deleted or suspended machine takes its disk with it" and "We do
  not back up your disk". So the provider offers no stop, start or restart, and declares no action of its own: a
  custom action would be a second way to lose a disk. The one write is the hub's delete, which the owner answers in
  person in every mode of the assistant, and whose card says the contents are unknown and the disk is not kept.
- **A machine is told apart by its name only.** Devsky names machines itself and does not say whether a name is used
  again. A delete is therefore held to the machine that was shown: the hub compares its size and state with the card,
  and the provider reads it once more and deletes nothing when its size, status or free flag is another. A call of
  the delete route without a card has only the provider's check.
- **Nothing is started from here.** The free machine "cannot start from a VPN, proxy or datacenter", and Devsky does
  not say whose address that is: the browser's, the API caller's, the one the account signed up from. A Persona
  server often runs in a datacenter. The offer is therefore always blocked, with Devsky's account page: the person
  starts the machine there and it then shows here. The provider does not try a start to find out, and does not work
  around the rule.
- **Cost.** Unknown: an account's first small machine is free and a second is charged, and Devsky decides which when
  it starts.
- **Idle removal, free and paid apart.** "A free VM that stays idle for 30 minutes (median CPU below 0.2% of its
  vCPUs) is removed automatically, unless the account has an active monthly subscription or Priority pass." A running
  paid machine "can be removed without a snapshot if its 24 h average CPU is below 0.2% of its vCPUs". Each machine
  says which applies to it. The provider keeps nothing alive. A free machine is for a short task, not for a computer
  that stays.
- **Who runs it.** A sole trader in France, on one server on their own premises, without a service level; the free
  machine comes from a shared pool. Use it for work that may be lost.
- **API key.** An Agent API key with the scopes `vm:read` and `vm:write`; keys last 30 days by default and 90 at most.
- **Not in the API description.** A call that starts a saved machine again by its name, and calls for snapshots:
  neither is offered. Whether the free machine needs a payment card is not stated on Devsky's pages.

## A sandbox as a worker

A sandbox is a computer someone else runs. Treat it as untrusted: it gets work, never the keys to anything else.

1. **Create it** from a free offer (the assistant's card, or the route). For a codespace use a repository made for
   this and empty of anything private: GitHub puts a `GITHUB_TOKEN` in every codespace, scoped to the repository it was
   created from (read and write when the account can write to it), and the provider cannot remove it. The create sends
   `multi_repo_permissions_opt_out`, so a devcontainer cannot ask for more repositories. Unset `GITHUB_TOKEN` in the
   worker's environment, and add no Codespaces secrets to that repository.
2. **Install Persona Link and connect out.** On the hub machine: `personad hub pair --machine <id> --add`. In the
   sandbox: `curl -fsSL <site>/install.sh | sh -s -- --node --pair '<the printed link>'`
   ([core-install.md](../operations/core-install.md) for a machine without a service manager, which a codespace's
   container is). The sandbox dials the hub; it opens no port, and no forwarded port is needed. This requires a hub
   address the sandbox can reach over TLS (`public.tls_listen`): a hub that is only on a home network cannot take a
   sandbox as a worker, and nothing here works around that.
3. **Bind it**: link the new computer to its instance on the computers' page, so that stop, start and delete act on it.
4. **Model access.** Give the worker a credential for the one model service it uses, short-lived and revocable there,
   and nothing else: no long-lived account token, no GitHub token, no knowledge base, no mail. Where the vendor has an
   outbound allowlist (InstaBox's "Allowed domains"), allow the hub and that model service only.
5. **When done**: collect the work through the hub, then delete the sandbox. The owner answers the delete card in
   person in every mode of the assistant, autonomous mode included. The card says what GitHub reports
   as uncommitted or unpushed; for InstaBox it says the contents are unknown.
