# Wake a sleeping computer on your network

Wake on LAN sends a wake-up packet to a computer that is asleep, from another of your computers that is on the same
network and online in Persona.

## Set it up

1. On the computer to wake, turn on Wake-on-LAN in its firmware and in its system's network or energy settings. A wired
   connection is the safest choice; many Wi-Fi adapters do not listen while asleep.
2. In the extension's settings, under **Computers that send the packet**, pick a Mac or Linux computer that stays on,
   on the same network.
3. Under **Computers that may be woken**, add the sleeping computer's name, the MAC address of the adapter that stays
   powered, and its usual IPv4 address. A reserved address in the router keeps the last one right.
4. On that computer's page in Persona, choose **Link a cloud server…** and pick it. The page uses its words for rented
   servers here too.

## Wake it

1. Choose **Start**, or **Start and reconnect** while the computer is offline, and confirm. The assistant can ask for
   the same through `cloud_host_action`.
2. Approve **Send a wake-up packet to …?** in **Needs you** within 10 minutes. The packet is sent only then.

You confirm twice when you start it yourself. An extension is not told who started an action, so it asks
you instead of trusting that a person did. Starting the computer again while a request waits does not add another.

## What Persona can and cannot tell

Nothing answers a wake-up packet. Persona says that the packet was sent, and the computer's power reads **Unknown** at
all times. For an hour, the computer's page also says how the last wake went: waiting for you, sent, or why not. The
computer shows as online once its own Persona connection is back.

**Start and reconnect** is made for rented servers and waits for the power to read as running, which never happens
here. After 5 minutes it says that the server didn't start in time. The packet may have been sent all the same, and the
computer may still come online.

If nothing happens:

- "No picked computer … is on this computer's network": the registered IPv4 address is not in the network of a computer
  you picked. Packets do not cross from one network to another, so a routed VPN does not help.
- "… don't have your latest settings yet": you changed the settings a moment ago. Start it again.
- "The packet couldn't be sent" from a Mac: allow Persona under **Privacy & Security › Local Network**.
- The packet was sent but the computer stays off: check its firmware setting and the MAC address.

## Limits that keep it safe

- Only registered computers can be woken. The program on the sending computer checks this in its own copy of the
  settings; a request names an entry and carries no address. A removed computer can be woken until the changed
  settings reach the extension, normally within moments, and only with your approval.
- The packet goes only to the broadcast address of a private IPv4 network the sending computer is on, out of
  that network's own interface, and no router passes it on.
- **Only you can approve a wake.** The assistant cannot answer the request in Needs you, and neither can the
  `autonomous` orchestration policy, which does answer the ordinary card of cloud actions. The request never answers
  itself, and there is no setting to turn it off. Without your approval, or after a restart of the extension, nothing
  is sent.
- Every start also passes the confirmation of
  [cloud host operations](../design/machine-cloud-ops.md#actions-and-safety-levels) and is written to its audit, with
  how the start itself was answered. Your later answer is not in that audit but in the to-do's decision history. The audit holds an id made
  from the MAC address, not the address.

[Extension source and tests](../../extensions/wake-on-lan/README.md)
