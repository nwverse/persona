# Extension schedules fixtures

These samples pin the owner-facing schedule view shapes in `schema/wire/extension-schedules.schema.json`
(#13402; the scheduled-jobs extension point is documented in `docs/extensions/extensions.md`). The generated Go,
TypeScript, Swift and Kotlin types are produced from that schema by `scripts/gen/extension_schema.py`.

`views.json` is `{"version": 1, "cases": [...]}`; each case holds `expected.view`, one `ExtensionScheduleView` as
`GET /api/v1/extensions/{id}/-` returns it for an extension's job. The six cases pin the state and run vocabulary:

| Case | Pins |
| --- | --- |
| `interval_on_before_first_run` | An `interval` rule with `every_minutes`, state `on`, a `next_run` and no `last_run` before the first occurrence. |
| `cron_on_last_done` | A `cron` rule, state `on`, and a finished `ok` run with localized `status_text`, `start_delay_ms` and `duration_ms`. |
| `durable_retry_running` | A `durable` job whose open run is `running` at `attempt` 2 (the same run id retried). |
| `off_after_failure` | State `off` (no `next_run`) after a `failed` run carrying the kept `error_code`. |
| `held_cron_missed` | State `held` with a `skipped` run and `skip_reason` `missed` for a late cron occurrence. |
| `interval_unavailable_skip` | A `skipped` run with `skip_reason` `unavailable` when the extension program was not running. |

All titles and ids are synthetic placeholders; times are RFC 3339 in UTC, the way Go marshals `time.Time`.
`python3 scripts/test/test_wire_schema.py` checks every sample against the schema and that every definition is
reached; `cd server && go test ./internal/extwire -run TestExtensionScheduleViewsRoundTrip` reads these cases into
the generated Go types and writes them back as the same JSON.
