# Upgrade policy

Start with [the package guide](doc.go) and `TestUpgradeInventory`. Change the declaration named in the
inventory, then review the exact snapshot printed by `TestReleasePolicySnapshot` on a mismatch.
The snapshot is release evidence. Never edit it to override compiled policy.

## Guardrails

- Preserve N-1 compatibility. Keep format 1, generation 1 readable and writable on both tracks, and both
  cutovers off during bridge preparation. Never activate a cutover in an ordinary PR.
- Never raise either client minimum (`MinClientProtocol` or `MinAppBuild`) together with a database read or
  write minimum, a new cutover or an advancing cutover target in one PR or stable release.
- Call `db.ApplyControlledMigration` only from `internal/upgrade` after preflight and explicit permission.
- Keep policy decisions and the bilingual opening in [release_policy.go](release_policy.go).
  Release tooling supplies evidence and carries the generated text unchanged.

## Maintenance procedures

1. **Add an incompatible database step.** Append a step and immutable SQL in `db`. Register it in
   `db.MigrationSteps` with its track, ID, predecessor, cutoff, milestones, transform and assertion.
   Check the registry, catalog freeze, multi-hop planning and fresh versus upgraded schemas. Leave
   activation and minimum generations for separate review.
2. **Deprecate an interface or field.** Record its exact provider, identifier, replacement, consumer list
   and removal conditions in the [rolling-upgrade checklist](../../../docs/protocol/rolling-upgrade-compatibility.md).
   Mark the adapter with `Deprecated:`. Check apps, CLI, extensions, SDKs, configuration and scripts.
   Migrate consumers before removal and retain a regression test.
3. **Prepare a higher client minimum.** Verify stable bridge adoption, coverage of all five clients and
   remaining consumers. Exercise refusal, signed links, old-client upgrades and recovery. Change the
   protocol floor in `proto` separately, check the prior stable snapshot and record the accepted release.
4. **Publish a bridge or activate a cutover.** Follow the [release checklist](../../../docs/operations/hub-update.md#bridge-stable-release-readiness-checklist).
   Use `bridge=self` and the same plan for manifest and verify across editions and signed rebuilds.
   Verify N-1 installation, updates, restart, reads, writes and restore before pinning the anchor separately.
   A later activation uses `bridge=required` and needs a dedicated review, the
   [cutover drill](../../../docs/operations/testing.md#controlled-upgrade-cutover-drill), stopped writers,
   a full backup, per-step permission and standalone Manager recovery evidence.

## Verify

Run from the repository root. Set `PERSONA_TEST_DATABASE_URL` to a disposable cluster with database
creation privileges and put matching PostgreSQL tools on PATH for the database and recovery tests.

```sh
(
  set -e
  cd server
  go test -count=1 -v ./internal/upgrade -run '^TestUpgradeInventory$'
  go test -count=1 -race ./internal/upgrade/...
  go test -count=1 ./cmd/personad -run '^TestRelease'
  go test -count=1 ./internal/archguard -run 'TestUpgradeImports|TestControlledMigration|TestContractsArePure'
)
```
