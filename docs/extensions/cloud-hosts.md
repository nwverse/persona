# Connect your cloud servers

Cloud Hosts puts rented servers on the computers' page. You only set up the provider you use.

1. Open **Settings → Integrations → Cloud Hosts** and fill in that provider's credential. A read-only one is enough to see
   state, size and address; starting, stopping and snapshots need more rights at the provider.
2. Open the computer's page, **Management → Link a cloud server**, and choose the server it runs on.

Credentials are pasted whole. The web app's field holds one line: an Oracle configuration file and its private key still
work there, because the extension restores their line breaks.

## A server without an API

Write one line per server under **Custom hosts**, as `key=value` pairs separated by semicolons:

```text
name=my-vps; title=My VPS; address=203.0.113.10; probe=tcp:22; console=https://panel.example.com/
```

| Key | Meaning |
| --- | --- |
| `name` | Required. Lowercase letters, digits, dot, dash and underscore |
| `title`, `region`, `size`, `cpu`, `memory_mb`, `disk_gb`, `os`, `arch` | What the page shows |
| `address` | The address to show and to probe |
| `probe` | `tcp:<port>`, `http:<port>/path`, `https:<port>/path` or an https address |
| `console` | The provider's page for it |
| `start`, `stop`, `reboot` | Your own webhooks; without them the server is view only |
| `expires`, `renews` | Dates such as `2027-01-31` |

A probe reaches only addresses you allow: in the admin page, open the extension's **Network and isolation** and add
`203.0.113.10:22`. Until then the state is unknown, and the page says why.

With only a probe, Persona can tell whether the server answers. It cannot turn it on or off, and a server that does not
answer reads as **unknown**, not as shut down: the machine may be off, or only its port or network.

## AWS regions

EC2, Lightsail and App Runner share the AWS credentials, but each has its own list of regions. Set **AWS regions (EC2)**
for EC2, and add regions under Lightsail or App Runner only for services you use: an empty list leaves that service
unconfigured, even if EC2 uses the same region.

[Settings and credentials](../../extensions/cloud-hosts/persona-extension.json) ·
[How the hub and the apps use providers](../design/machine-cloud-ops.md)
