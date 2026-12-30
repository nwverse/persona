# Wake on LAN

[Documentation](../../docs/extensions/wake-on-lan.md) · [All extensions](../../docs/README.md)

Sends a Wake-on-LAN packet to a registered computer from another of the user's computers on the same network.

- **On the hub** (`hub.go`): a provider of the `cloud_hosts` extension point. Each registered computer is an instance in state `unknown` that offers only `start`, so the hub's confirmation gate and audit apply. The hub sandboxes this program, so it sends nothing itself and calls `wol.send` on the picked computers through `nodes.call`.
- **The user's approval** (`approve.go`): `cloud.action` does not say who started it, and under the `autonomous` policy Persona answers the hub's own card. So every start raises an owner decision (scope `decisions.raise`), which only the user can answer and which never defaults. The packet goes out only on the user's own **Send packet**. An error, any other answer, 10 minutes without one, or a restart sends nothing. There is no setting to skip it, because the assistant could change a setting.
- **On a picked computer** (`node.go`, `packet.go`, `bind_*.go`): `wol.send {device, row}` names a registered computer. The program takes the MAC address from its own copy of the settings and the broadcast address from its own network interfaces, and sends on that interface only, with a TTL of 1. No call can give it any of these. `row` is a hash of the row the user approved; a program with other settings sends nothing.

A start is answered `accepted`, never `done`, and the instance never reads `running`: nothing says whether the computer woke. How the last wake ended is the instance's `state_detail` for an hour.

A repeated `request_id` neither asks nor sends again, and a computer has one open card at a time. The ids of the open cards are kept in `open-cards.json` in the data directory, only so that the next start can withdraw them.

## Verify

```sh
go -C extensions/wake-on-lan vet ./...
go -C extensions/wake-on-lan test -race -count=1 ./...
bash scripts/extensions/package.sh wake-on-lan
```

The tests send to loopback only.
