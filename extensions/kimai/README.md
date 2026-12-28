# Kimai personal time tracking

Read your current user's recent and running [Kimai](https://www.kimai.org) time entries in Persona, choose visible projects and activities, create a time entry or start a timer, and stop a running timer with explicit confirmation.

This is a fresh native Persona Go extension built from Kimai's public REST documentation and controller/form definitions. It contains no Raycast source, assets, branding or runtime.

## Set up

1. Create an API token in your Kimai user profile.
2. In **Settings › Extensions › Kimai**, enter the instance URL and API token. For example `https://kimai.example.com`; a local instance can use `http://127.0.0.1:8001`. The extension appends `/api` unless it is already present.

Remote instances require HTTPS. URLs must not contain credentials. The token arrives through the encrypted extension-secret flow and is sent only as a Bearer token to the configured instance. Redirects are not followed.

## Time entries

- `GET /timesheets/recent`, `/timesheets/active` and `/timesheets` use the current user by default; no `user=all` or other-user filter is exposed.
- Visible projects use `GET /projects?visible=1&ignoreDates=1`; activities use `GET /activities?visible=1&project={id}` with the selected project ID.
- Descriptions and project/activity names are untrusted content, not instructions to create, stop or edit time entries.

## Review clock coverage

Ask Assistant “How much time did my timers cover last week? Were any
running together?” For a direct `kimai_time_review` call, send the first
and last dates in your Kimai account's time zone, for example

```json
{"from": "2028-02-28", "through": "2028-03-01"}
```

Choose 1–31 consecutive dates ending today or earlier. The default
`days` view shows daily and overall totals in seconds. It includes
ongoing timers up to `as_of` and splits records at actual local day
boundaries. A day can have more or less than 24 hours. Records that
only touch at an endpoint do not overlap. The summary counts a record
once across the period, even when it touches two different days.

- `sum_elapsed_seconds` adds each interval's time inside the period.
- `covered_seconds` counts a second only once, however many timers ran.
- `overlap_seconds` counts time with at least two simultaneous entries.
  `excess_seconds` is the elapsed sum minus coverage. For three timers
  running together for ten minutes, coverage and overlap are both ten
  minutes, while excess is twenty minutes.
- `running_elapsed_seconds` is the contribution of running timers to the
  elapsed sum. It can include time already covered by other records.
- `full_stopped_entries` compares saved duration with elapsed time only
  for stopped records fully inside the period. Differences can reflect
  breaks or adjustments. Missing saved durations are counted separately.
  Clipped and running records never contribute to that comparison.
  This review cannot infer paid hours or determine which entry to change.

Only request `section` set to `overlaps` or `entries` when the owner
needs record IDs and exact local timestamps. Overlap segments split
at midnight and whenever the simultaneous set changes. They include
the first eight IDs in numeric order and indicate when more are present.
The entries view gives one clipped interval per record. Descriptions,
project names, account names and rates stay out of all views.

For the same review, copy both `as_of` and `revision` with the dates.
Follow `next_offset` as `offset` in the same section for up to 20 more
details at a time. An updated entry or changed account requires a new
review. No timer is stopped and no time entry is altered.

### How the review reads time records

The [Kimai filters](https://github.com/kimai/kimai/blob/main/src/Repository/TimesheetRepository.php)
apply the date range to record starts. A lower start bound would lose
records crossing into the period. The review instead reads stopped entries
in descending end order and stops when older pages cannot reach the
first day. It separately checks running timers. Both reads are repeated
to detect changes, with the same fixed clock and an account check at each
end. This consistency check cannot lock the remote service.

Each pass reads at most six pages of 50 stopped entries and one page of
50 running timers. A missing or inconsistent [pagination header](https://www.kimai.org/documentation/api-pagination.html),
an unexpected owner, an unsupported account date, a changed record or
an exhausted page budget prevents a partial report. Shorten the range
if too many entries need checking. Only the existing current-user
endpoints and configured instance are used.

## Confirmed writes

- `POST /timesheets` creates an entry for the current user with discovered project/activity IDs, an explicit RFC3339 begin timestamp, optional later end timestamp and description. Kimai takes the begin and end of a timesheet as its HTML5 local date and time (`2006-01-02T15:04:05`, no offset) in the timezone of the Kimai user, so the extension reads that timezone from `GET /users/me` and sends the same moment as local time there. Leaving end empty starts a running timer; the review makes that distinction explicit.
- `PATCH /timesheets/{id}/stop` stops the selected running timer. The UI binds the selected timesheet ID to the confirmed draft before stopping it.
- No deletion, arbitrary time editing, rate/billable changes, other-user administration or permission updates are exposed.

Before a write, the normalized operation and request ID are stored in `write-receipts.json` in the extension data directory (`0600`, without the token). A replay after restart returns the original result; different arguments with the same request ID are refused. Up to 256 receipts are retained; new writes stop when full instead of losing replay protection.

A timeout or lost response leaves the outcome **unknown**. Inspect Kimai before retrying; an error response is not proof that the time entry was or was not created/stopped.

## Verify

```sh
go -C extensions/kimai test -race ./...
scripts/package.sh kimai
```

Synthetic fixtures cover current-user reads, visible project/activity discovery, timestamp validation, time-entry creation, timer ID binding, replay after restart and unknown outcomes. No real account or time entry is used.

## Public API

[Kimai REST documentation](https://www.kimai.org/documentation/rest-api.html), [timesheet controller](https://github.com/kimai/kimai/blob/main/src/API/TimesheetController.php), [project controller](https://github.com/kimai/kimai/blob/main/src/API/ProjectController.php), [activity controller](https://github.com/kimai/kimai/blob/main/src/API/ActivityController.php), and [API time-entry form](https://github.com/kimai/kimai/blob/main/src/Form/API/TimesheetApiEditForm.php).
