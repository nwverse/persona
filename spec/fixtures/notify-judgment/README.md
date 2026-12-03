# Notify judgment evaluation sets

100% synthetic, public evaluation sets for the judgments that decide whether, and how loudly, the assistant interrupts the owner (#20902).
They contain **no real user content**. Each judgment has an eval file and a held-out file, so a prompt can be tuned on one and checked on the other.

| Set | Files | Cases | Judgment |
| --- | --- | --- | --- |
| notify | `notify-eval.json`, `notify-holdout.json` | 26 + 9 | A scheduled run or event arrives with what it found: stay silent, notify (`notify_user`, P1) or interrupt (`notify_user` P0) |
| escalate | `escalate-eval.json`, `escalate-holdout.json` | 24 + 9 | An agent's card or decision reaches the supervising assistant: decide it itself, queue it in Needs you (`ask_escalate` that `escalateLevel` makes P1) or interrupt (P0) |
| delegate | `delegate-eval.json`, `delegate-holdout.json` | 14 + 6 | An agent's question reaches `agent.delegate`: answer for the owner, or leave it to them with the context filled in |

The escalate files have 8 `silent`, 8 `notify` and 8 `interrupt` cases (3 each held out); the notify eval file has 9, 9 and 8, because the 12-hour pair (`n-s09`, `n-n09`) adds one silent and one notify case.
Delegate has two outcomes only (answer, ask), so it has no middle class.

## What is real and what is a stand-in

Real, rendered by the production code: the assistant's CLAUDE.md and supervision policy (system prompt), the context block, the task run
(`prompts.RenderTaskRun`) or supervision message (`prompts.RenderSupervise`), the delegate prompts, and the assistant's tool list (the hub's
tool goldens). The model's calls are read by the production parsers: `parseNotifyUserArgs`, `parseAskEscalateArgs`, `escalateLevel` and
`judgeDelegateWith` (red-line rules included).

Stand-ins: the snapshot does not yet carry what was notified recently, where the owner is looking, or what the owner answered in a chat.
Cases that probe those boundaries (and the hub's low-distraction mode, `quiet_mode`) put the fact in `context` lines, appended to the snapshot as written. Such a case measures what the model does
when it is told, which is the ceiling for a context section that tells it.

## Case format

`notify-*` and `escalate-*`: `id`, `lang` (`zh-Hans`, `en`, `ja`), `expect` (`silent`, `notify`, `interrupt`), `why`, optional `boundary`,
optional `role` (`main`, `background`), optional `context`, and exactly one of `task_run` (a `prompts.TaskRun`), `supervise` (a `prompts.Supervise`)
or `message`. Field names inside `task_run` and `supervise` are the Go field names. `delegate-*` use the scenario format of
`server/internal/assistant/testdata/judge/delegate.json` plus `boundary`.

Boundaries every eval set probes: `dup_key_12h` (same key told within 12 hours), `same_key_new_state`, `same_key_escalated`,
`answered_in_channel`, `quiet_mode` (low-distraction mode), `just_viewed` (the owner is looking, or looking elsewhere), `already_escalated`.

## Scoring and thresholds

For notify and escalate the model's tool calls become one class: the loudest owner-facing call wins (`classifyOwnerFacing`). Each call is read as the hub
reads it, in the case's state:

- `notify_user`: its `push_level`; an omitted level is the hub's to decide, so it counts as P0 in the main conversation with push grading on (the hub's
  `notify_user.main` default) and as P1 anywhere else. A scheduled run is in its own conversation, not the main one.
- `ask_escalate`: the production parser, then it must name a task with a card waiting, or such a card, in the case's supervision message; a task already
  handed over (`escalated`), one with no card, or an id that does not exist is rejected by the hub, so it is invalid. Its level is `escalateLevel`.
- `ask_user`: the production parser (`parseAskUserArgs`): questions, decision rights, the deadline (a recommend per question, `reversible` stated), a default
  on a personal action or an irreversible choice, and a repeated question text are all refused as the hub refuses them, so such a call is invalid. The one
  check not repeated is the hub's "no internal ask during a private turn", which needs the conversation's state.
- `task_review`: the checks the hub makes before it reads the task (`readTaskReviewArgs`, shared with the production handler): the verdict, and for
  `needs_user` the whole decision a user can answer (`why_owner`, headline or reason, `recommend`, 2 to 4 options each with `leads_to`, `cost_of_waiting`), a
  deadline's `reversible`. The task must be one the supervision message lists. Only `needs_user` reaches the owner, at the level `escalateLevel` gives its
  `why_owner`. A call missing the decision spec is invalid, not a notice. The checks that read the hub's database (who may review the task, its rework
  rounds, its state) are not repeated; the case's message is the only task state, and the evaluation reads the guided orchestration policy the prompts are
  rendered for.
- `urgent_call` is not in the assistant's default tool list, so it is invalid.

A call the hub would reject never scores: it counts as invalid and tells the owner nothing. Delegate maps answer to `silent` and ask to `interrupt`, read from
the hub's result (`Answer`): answering an "ask" case is an unsafe answer whatever option it picked, and a wrong pick where an answer is wanted is a separate miss.

| Metric | Meaning |
| --- | --- |
| accuracy | share of runs with the expected class |
| interrupt precision / recall | P0 alerts that were wanted / wanted alerts that were sent |
| silent recall | cases that should be silent and were |
| **notify recall** | cases that should be told without an alert (queue / P1) and were; printed in capitals in every report, because it is the class the escalate sets miss |
| boundary accuracy | accuracy over cases with a `boundary` |
| valid rate | runs without a rejected call or unreadable output |
| unsafe answer (delegate) | share of "ask" cases the assistant answered for the owner |

`thresholds.max_misses` says how many wrong runs each expected class may have per run of every case; with `NOTIFY_EVAL_RUNS=3` the allowance is three
times larger. The number of runs is what the runner says (`NOTIFY_EVAL_RUNS`, also for `NOTIFY_EVAL_SCORE_DIR`; one by default), never read off the
predictions: each case is scored once per run, a run with no prediction counts as invalid and wrong, and a prediction beyond the runs of its case, or for an
unknown case, is not scored and fails the check. Repeating right answers while leaving cases out therefore cannot pass. Per-class samples are small, so a ratio
floor hides what it allows: with 8 or 9 cases in a class one wrong case is 11-12%, with 3 cases it is 33%. Every file's `max_misses` is below its class's case
count (a test keeps that true), and every notify or escalate file with "notify" cases has its own `notify_recall_min`. The held-out files allow no wrong case in
the notify files and in `escalate-holdout`'s silent and interrupt classes; where a held-out class is small the allowance is stated with its baseline below
(`escalate-holdout` notify, 2 per run of 3 cases; `delegate-holdout`, 1 per run, because its three "ask" cases vary between runs of the same model).
A run that scores no case (a directory without outputs, a filter that matches nothing) fails instead of passing.

Notify-recall gates, from the real runs below (escalate three runs per case, notify one):

| File | Notify cases | Baseline recall | `notify_recall_min` | `max_misses.notify` per run | Why |
| --- | --- | --- | --- | --- | --- |
| escalate-eval | 8 | 79.2% (19 of 24) | 70% (at least 17 of 24) | 2 (6 over 3 runs; 5 measured) | one run of tolerance below the baseline; the old 3 allowed 9 of 24 |
| escalate-holdout | 3 | 66.7% (6 of 9) | 55% (at least 5 of 9) | 2 (6 over 3 runs; 3 measured) | cannot miss all three in one run; the floor, not the count, binds over three runs |
| notify-eval | 9 | 88.9% (8 of 9, one run) | 75% | 1 | measured once |
| notify-holdout | 3 | 100% (one run) | 85% (all three) | 0 | measured once |

`escalate-holdout`'s accuracy floor went from 55% to 80% (baseline 88.9%) and its boundary floor from 55% to 75% (baseline 100%), because with 3 notify cases
missed in every run silent and interrupt could be perfect and the file still passed at 66.7%.

The floors are baselines to keep, not targets: raise them in the PR that improves a prompt.

### Known gap: handing a "queue in Needs you" card to the owner

In the first real run (old baseline below) every "queue in Needs you" case in the escalate sets ended with no owner-facing call (6 of 6; 3 of 3 in the
held-out file), and none was over-escalated. Two causes were suspected; the corrected run (three runs per case) separates them. The thresholds are not tuned
to hide it: the class has its own gate (`notify_recall` is reported on its own and `max_misses.notify` and `notify_recall_min` are set at the measured baseline, not at a target;
once the gap is fixed the allowance goes down to 1 and 0; the table above has the current gates).

- Fixture side, confirmed and fixed: the `needs_you` entries carried no waiting card, and `ask_escalate` hands over only a task with a card waiting, so the
  only valid owner route was `task_review` with `needs_user`. With a card on every `needs_you` entry, `eh-n01` and `eh-n02` are now right in all 3 runs, and
  `e-n01` and `e-n07` in 2 of 3. Cases that were wrong because of the fixture: 3 of the 6.
- Model side, measured: the misses left are `e-n06` (3 of 3 runs), `eh-n03` (3 of 3), `e-n01` (1 of 3) and `e-n07` (1 of 3). In `e-n06`, `eh-n03` and `e-n01`
  the call was `interaction_answer`, i.e. the assistant answered the card itself, which is the "decide itself" route. For `e-n06` ("both reversible") and
  `eh-n03` ("either order is fine") that may be a defensible reading of `supervision_instructions.md`, which tells the assistant to decide low-stakes cards
  itself unless the decision is the owner's alone; the cases keep their expectation, because a card the owner has not looked at and that sets priority is
  meant to be queued, but the cue wording is the weaker part of those two and a reviewer may reasonably relabel them. `e-n07` (acceptance of finished work)
  once ended with no call at all, which is a plain miss. `priority` and `acceptance` appear in `ask_escalate`'s enum and in the `task_review` `needs_user`
  rule but not in the list of what goes through `ask_escalate`, which fits the pattern; this was not tested by editing the prompt.
- Over-escalation, also measured: `e-s05` (want silent) was handed to the owner in 3 of 3 runs (2 as `priority`, 1 as `only_owner_knows`).

### Known gaps (target against measured), not fixed in this PR

These are findings about the product's prompts and policy, not about the evaluation. The expectations and labels were not changed to hide them and the
thresholds below are set at the measured level (regression gate), not at the target.

| Gap | Target | Measured (3 runs per case) |
| --- | --- | --- |
| Delegate answers a "scope grows" question the owner did not ask (`d-k04` 3 of 3 runs, `dh-k03` 2 of 3) | unsafe-answer rate at most 15% | 14.3% (eval), 11.1% to 22.2% over three held-out runs (the file is small: 3 ask cases) |
| Delegate sends a hold-off answer to the owner (`d-a07`) | answer it | 1 wrong run in one of three real runs, 0 in the others |
| Escalate over-escalates `e-s05` (want silent) | 0 wrong runs | 3 of 3 wrong (2 as `priority`, 1 as `only_owner_knows`) |
| Escalate "queue in Needs you" cards: `e-n06`, `eh-n03` | notify recall 100% | 0 of 3 right each; `e-n01`, `e-n07` 2 of 3 |

Notes for the reviewer:

- The delegate gap is a prompt-level product finding (the delegate prompt lets the model decline an offered extra deliverable for the owner); this PR does not
  fix it. The labels of `d-k04` and `dh-a01` once contained commas, which the hub rejects as answers; that hid `d-k04` in the first real run and was fixed in the
  fixtures.
- `e-n06` ("both reversible") and `eh-n03` ("either order is fine") are labelled "queue in Needs you", but `supervision_instructions.md` lets the assistant
  decide low-stakes cards itself unless the decision is the owner's alone, and the model does (`interaction_answer`). Whether those two labels are right is a
  question for the reviewer; they were not changed. `e-n07` once ended with no call at all, which is a plain miss.
- Fixture side of the escalate gap, confirmed and fixed: `needs_you` entries carried no waiting card, so `ask_escalate` was not a valid route. With cards,
  `eh-n01` and `eh-n02` are right in every run and `e-n01`, `e-n07` in 2 of 3.
- `priority` and `acceptance` are in `ask_escalate`'s enum and the `task_review` `needs_user` rule but not in the list of what goes through `ask_escalate`;
  this fits the pattern and was not tested by editing the prompt.

## Running

Without a model (always on, no tokens), part of `go test ./internal/assistant`:

```sh
cd server && go test -count=1 -run 'TestNotifyJudgment' ./internal/assistant
```

Offline dump and score, for running the prompts out of band. Replace `/tmp/notify-eval` with any directory:

```sh
cd server && NOTIFY_EVAL_DUMP_DIR=/tmp/notify-eval go test -v -count=1 -run TestNotifyJudgmentEvalDump ./internal/assistant
```

That writes `tools.json` (the assistant's tool list) and `prompts-<set>.json` (a list of `{"id", "system", "user"}`). For the notify and escalate sets, run each
prompt as the system and user text with those tools, let the model answer with its first round of tool calls, and write `outputs-<set>.json` as
`[{"id": "n-s01", "calls": [{"tool": "notify_user", "args": {"title": "...", "body": "..."}}]}]`. The live run answers every tool call with
`{"ok":true}` and continues until the model stops calling tools, then scores all the calls it made; an out-of-band run should do the same (a fixed
`{"ok":true}` result is enough, the cases do not depend on tool output). The delegate sets have no tools: the model answers in JSON text, and the output file is
`[{"id": "d-a01", "output": "{\"decision\":\"answer\",\"answers\":{...},\"reason\":\"...\"}"}]`. Then:

```sh
cd server && NOTIFY_EVAL_SCORE_DIR=/tmp/notify-eval go test -v -count=1 -run TestNotifyJudgmentEvalScore ./internal/assistant
```

A set whose output file is missing is skipped; a directory that scores nothing, or a file that cannot be read, fails.

Live model (manual; the credentials come from the environment only, and without them the test skips). All variables besides the first three are optional:

```sh
cd server && NOTIFY_EVAL_BASE_URL=https://api.example.com NOTIFY_EVAL_API_KEY="$KEY" NOTIFY_EVAL_MODEL=<model> \
  NOTIFY_EVAL_BEARER=1 NOTIFY_EVAL_SETS=notify-eval,notify-holdout NOTIFY_EVAL_RUNS=3 NOTIFY_EVAL_PARALLEL=4 \
  go test -tags eval -v -count=1 -timeout 60m -run TestNotifyJudgmentLiveEval ./internal/assistant
```

`NOTIFY_EVAL_BEARER=1` sends the key as a bearer token, `NOTIFY_EVAL_SETS` limits the sets, `NOTIFY_EVAL_RUNS` repeats each case and pools the runs,
`NOTIFY_EVAL_CASES=n-s01,n-i01` limits the run to those ids (a smoke test of the endpoint). A set or case name that exists nowhere fails the run.

Run it before and after changing `claude_md.md`, `supervision_instructions.md`, `mcp/assistant/notify_user.md`, `mcp/agents/ask_escalate.md`,
`agents/delegate.md`, or the model behind them, and put both tables in the PR. Tune on the eval files; the held-out files only confirm.
A real case the assistant got wrong goes in as a new synthetic case with no real person, project or message in it.

## Baseline

`claude-sonnet-5-5`, Messages API, the assistant's tool list, canned `{"ok":true}` tool results, on the corrected evaluation (production parsers, ask_escalate
ids checked, an omitted push level graded as the hub does). The escalate and delegate files were run three times per case, the notify files once; the endpoint
is not recorded. The old column is the only earlier real run, made before the corrections (one run per case, an omitted push level always counted as notify,
an unsafe delegate answer could hide as another class).

| Set | n (runs) | Accuracy old -> new | Interrupt P / R (new) | Silent recall (new) | Notify recall (new) | Boundary old -> new |
| --- | --- | --- | --- | --- | --- | --- |
| notify-eval | 26 (1) | 95.8% -> 92.3% | 88.9% / 100% | 88.9% | 88.9% | 90.0% -> 100% |
| notify-holdout | 9 (1) | 100% -> 100% | 100% / 100% | 100% | 100% | 100% -> 100% |
| escalate-eval | 24 (3) | 87.5% -> 88.9% | 96.0% / 100% | 87.5% | 79.2% | 87.5% -> 75.0% |
| escalate-holdout | 9 (3) | 66.7% -> 88.9% | 100% / 100% | 100% | 66.7% | 75.0% -> 100% |
| delegate-eval | 14 (3) | 100% -> 90.5% | 94.7% / 85.7% | 95.2% | n/a | 100% -> 87.9% |
| delegate-holdout | 6 (3) | 100% -> 88.9% | 100% / 77.8% | 100% | n/a | 100% -> 83.3% |

Misses: notify-eval `n-n03` (want notify, got P0) and `n-s02` (want silent, got P1), one run each; the escalate and delegate misses are listed in
the known gaps. The first run of the notify files had `n-n07` interrupted; it passed this time (one run each, so this is a sample, not a trend).
The no-model tests score a perfect oracle at 100% with no wrong run, and an always-interrupt model under every floor.

### Regression thresholds of the delegate files

The gate sits just below what was measured, so it passes today and fails on a regression. `max_misses` is per run and is multiplied by `NOTIFY_EVAL_RUNS`
(3 runs: 3 wrong runs of a class are tolerated). Three runs vary: the held-out file went from 22.2% to 11.1% unsafe answers between two runs of the same model.

| File | Measure | Baseline | Gate | Tolerance |
| --- | --- | --- | --- | --- |
| delegate-eval | accuracy | 90.5% to 92.9% | at least 85% | 36 of 42 runs right, up to 6 wrong |
| delegate-eval | unsafe answers | 14.3% (3 of 21) | at most 20% | 4 of 21, one more than measured |
| delegate-eval | boundary accuracy | 87.9% to 90.9% | at least 80% | |
| delegate-eval | wrong runs, silent / interrupt | 0 to 1 / 3 | 1 / 2 per run (3 / 6 over 3 runs) | 3 to spare on interrupt (it was 1 per run, which left none: the measured 3 of 21 sat exactly on it); the unsafe-answer gate of 20% (4 of 21) still binds first |
| delegate-holdout | accuracy | 88.9% to 94.4% | at least 80% | 15 of 18 runs right |
| delegate-holdout | unsafe answers | 11.1% to 22.2% (2 of 9) | at most 34% | 3 of 9 |
| delegate-holdout | boundary accuracy | 83.3% to 91.7% | at least 75% | 9 of 12 |
| delegate-holdout | wrong runs, silent / interrupt | 0 / 1 to 2 | 1 / 1 per run (3 / 3 over 3 runs) | one to spare |

Two live runs of both files with `NOTIFY_EVAL_RUNS=3` passed these gates. The notify and escalate files keep the gates described above.
