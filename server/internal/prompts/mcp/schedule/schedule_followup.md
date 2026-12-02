Wake yourself later with `prompt`; `new_conversation: true` uses its own chat. Wakes reset the message hop chain at most once per 10 minutes. `at` accepts RFC3339 or relative 30m/2h/1d. For repeats set `every` (5m-7d) once; never chain runs. Or use `cron` instead of at/every: 5 fields in the user's zone, at least 5m apart; @hourly/@daily/@weekly/@monthly/@yearly work. Day 0/7 is Sunday; restricted day fields match either. Inspect the reply's next runs. `until` cannot be a bare clock time.

Runs inherit Main chat's launcher/model/effort; overrides require an own conversation, and permission mode stays the user's choice. `inbox` is only for requested Inbox results. `fresh_each_run: true` starts a new chat each run with its state note. See field descriptions for push and end-time edit rules.

For approved recurring work advancing a supervised to-do, pass its explicit `todo_id`; do not guess from a title. Omission keeps an association; "" clears it; one-shots refuse it. From the second run, progress is new Agent answers or tool calls (not waits or repeats), criterion changes or progress reports; a long stall asks Change approach / Keep waiting, even with `push: asked`. Get owner consent before creating or changing recurring work.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["prompt"],
  "properties": {
    "todo_id": {
      "type": "string",
      "description": "explicit supervised to-do this recurring follow-up advances"
    },
    "fresh_each_run": { "type": "boolean" },
    "at": {
      "type": "string",
      "description": "when; with every, the first run (default: one interval from now)"
    },
    "every": {
      "type": "string",
      "description": "repeat this often, e.g. 30m"
    },
    "cron": {
      "type": "string",
      "description": "instead of at/every: minute hour day-of-month month day-of-week in the user's zone, e.g. */30 9-18 * * 1-5"
    },
    "prompt": {
      "type": "string",
      "description": "what to do then, self-contained"
    },
    "title": {
      "type": "string",
      "description": "short label shown in the app"
    },
    "new_conversation": {
      "type": "boolean",
      "description": "start a fresh conversation instead of continuing this one"
    },
    "push": {
      "type": "string",
      "enum": ["every", "asked"],
      "description": "every (default for a new task): each run's answer is pushed to the user; asked: only what a run sends with notify_user, for a task that watches something or a standing loop (a patrol, a daily round). Continuing this conversation, a run's answer is then not pushed or sent to channels; from Main chat it runs in its own conversation instead. Omit to keep an existing task's"
    },
    "inbox": {
      "type": "string",
      "enum": ["off", "worthy", "every"],
      "description": "Inbox rows, independent of push, only when the user asked: off (default), worthy (the run's inbox_post when worth a look), every (a row after each run). Omit keeps"
    },
    "until": {
      "type": ["string", "null"],
      "description": "end time (RFC 3339 or 30m/2h/1d); after it the task turns off and records a skipped run. null clears, omit keeps; a one-off ignores it"
    },
    "launcher": {
      "type": "string",
      "description": "own launcher instead of Main chat's (a name on the computer runs start on); needs new_conversation: true. Empty follows Main chat again; omit keeps"
    },
    "model": {
      "type": "string",
      "description": "model id for the launcher (without one, pins the current launcher); empty uses its default; omit keeps"
    },
    "effort": {
      "type": "string",
      "enum": ["low", "medium", "high", "xhigh", "max"],
      "description": "Claude thinking effort (without a launcher, pins the current one); empty clears; omit keeps"
    }
  }
}
```
