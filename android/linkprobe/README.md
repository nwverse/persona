# Link Probe

A prototype that answers one question: **how long does an Android phone stay on a Persona Link in the background?**
It is a separate app with its own pairing, so it changes nothing in the Persona app on the same phone, and it is not
part of any release.

It speaks the active side of [Persona Link](../../docs/operations/link.md#link-active-mode) in Kotlin and stands in for a
node that has no sessions. It answers `ping`, `node.info` and `sessions.list` and refuses every other call, so the hub
cannot run anything on the phone. It uses no accessibility service, ADB or wake lock.

## Build

```sh
cd android && ANDROID_HOME=<sdk> ./gradlew :linkprobe:testDebugUnitTest :linkprobe:lintDebug :linkprobe:assembleDebug
```

The APK is `linkprobe/build/outputs/apk/debug/linkprobe-debug.apk`.

## Measure

1. In Persona, choose **Add Computer**, pick Linux (the hub knows no Android computers yet) and copy the pairing link. It
   works once, for 10 minutes.
2. Paste it into Link Probe, tap **Pair**, then **Start the test**. Leave the computer **unconfirmed** in Persona: an
   unconfirmed one connects but gets no keys and no work. The hub removes it after 24 hours.
3. Wait for "Connected", press Home, lock the phone and leave it unplugged.
4. Later, open Link Probe, read or share the result, and tap **Stop**. Repeat with battery set to unrestricted.
5. Remove the computer in Persona. While the probe runs, it says so and deletes its credential.

"Known connected" leaves out the time the system suspended the process: the link may or may not have held then. The
shared text holds the phone model, system build, battery level and events, never an address, a name or a credential.

## Limits

- Pings are fixed at 10 seconds; the hub's own interval (`ping_ms`) is not adopted.
- Only direct addresses: no proxy, SSH tunnel or entry hub.
- A dropped node connection starts over instead of resuming (`node_resume_v1`).

## Interoperability

`LinkInteropTest` runs against a real hub and manager when `-PlinkProbePairFile=<file>` names the file the hub's side
writes its pairing link to; it is skipped otherwise. The hub's side is `TestLinkProbeInterop`
(`server/internal/carrier/linkprobe_interop_test.go`): a real hub and carrier on loopback, each run on its own database
that is dropped afterwards. It is skipped without `LINKPROBE_PAIR_FILE`, and without `PERSONA_TEST_DATABASE_URL`, which
names a disposable Postgres that lets it create databases. Build the Android test first, then run both sides at once
with a file that does not exist yet:

```sh
PAIR=$(mktemp -d)/pair
(cd server && LINKPROBE_PAIR_FILE=$PAIR go test ./internal/carrier -run '^TestLinkProbeInterop$' -count=1 -v) &
(cd android && ./gradlew :linkprobe:testDebugUnitTest --tests '*LinkInteropTest' -PlinkProbePairFile=$PAIR)
wait
```
