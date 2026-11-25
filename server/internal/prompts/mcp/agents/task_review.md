accepted closes after delivery_gate (default merged: park verified open PRs, require linked issues closed). user_check leaves task/Agent open for owner Pass and returns feedback. Start opt-in cleans an idle tab after accepted done unless user_check; report closed/skipped/pending, never close tabs yourself. Rework caps low-ROI/stalled at 2 rounds and total at 10. Accept minor gaps with notes. Replace stopped Agents via agent_start. Park external waits with evidence; needs_user if only the owner can act.

Accepted done requires one met=true check with evidence per done_when, even with user_check. cannot, cancelled and criteria-free reviews are exempt. Other verdicts may omit checks. Report each met/not_met/dropped, then also_done. Judge the brief over claims.

Uncovered original scope needs needs_user or deferred_scope with user_check or a linked open follow_up_todo_id, even when checks pass. Chat text alone is insufficient.

Give accepted outcome/reason/link, and direct PR/MR/doc URL for needs_user. Hub sends/verifies cards unless user_check. Recheck at 24h; reversible needs_user may take recommend at 24h/deadline, irreversible or visible_to_others only remind. can_wait needs low cost, nobody blocked today and at least 12h before deadline. Owner replies asking you to decide, correcting scope or asking context return to supervision. Clarify without repeating or irreversible/external action.

Non-main may only accept/cancel another supervisor's task; send gaps via agent_send. Leader needs_user reaches main. Cancel duplicates and unwanted work. Viewing alone permits cancelling an untouched dispatch.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["todo_id", "verdict"],
  "properties": {
    "todo_id": {
      "type": "string",
      "description": "task ID (todo_…) from the supervision message or context"
    },
    "verdict": {
      "type": "string",
      "enum": ["accepted", "rework", "needs_user", "parked", "cancelled", "findings"]
    },
    "findings_review": {
      "type": "object",
      "description": "findings: omit to read; supply its version to record dispositions without changing task state.",
      "required": ["version"],
      "properties": {
        "version": {"type":"integer","minimum":1},
        "dispositions": {
          "type":"array",
          "items": {
            "type":"object",
            "required":["id"],
            "properties": {
              "id":{"type":"string"},
              "follow_up_todo_id":{"type":"string","description":"Separate supervised to-do with the finding's next action in done_when."},
              "wait_target":{"type":"string","description":"One finding may match the park target."},
              "done_evidence":{"type":"string","description":"Resolution evidence."},
              "owner_drop_decision_id":{"type":"string","description":"Owner decision 'Drop investigation finding <id>?', choice 'Drop', with reason."}
            }
          }
        }
      }
    },
    "rework_kind": {
      "type": "string",
      "enum": ["external_input", "substantive_new", "repeated_error", "low_roi_edge"],
      "description": "rework: external_input (review/conflict/owner, bypasses stalled cap), substantive_new (prior gap fixed, new defect, resets cap), repeated_error/low_roi_edge (default; 2 stalled, 10 total)"
    },
    "checks": {
      "type": "array",
      "items": {
        "type": "object",
        "required": ["criterion", "met"],
        "properties": {
          "criterion": {"type": "string", "description": "one done_when criterion, or the task's purpose if none"},
          "met": {"type": "boolean"},
          "evidence": {"type": "string", "description": "evidence such as a link or command output, or the gap"}
        }
      },
      "description": "records criteria with evidence or gaps; omitted entries keep progress"
    },
    "note": {
      "type": "string",
      "description": "{{if eq .Lang "en"}}rework: what the agent is to do (English, concrete); needs_user: what the user is to decide; parked: anything more than reason, for your own record; cancelled: why; accepted: the result in a line{{else if eq .Lang `ja`}}rework は Agent が行う具体的な作業を日本語で記述します。needs_user はユーザーが決めること、parked は reason 以外に記録する補足、cancelled は理由、accepted は結果を一行で記述します{{else}}rework: what the agent is to do (Chinese, concrete); needs_user: what the user is to decide; parked: anything more than reason, for your own record; cancelled: why; accepted: the result in a line{{end}}"
    },
    "outcome": {
      "type": "string",
      "enum": ["done", "cannot"],
      "description": "accepted: done (work complete or answer yes) or cannot (proved impossible); default done"
    },
    "reason": {
      "type": "string",
      "description": "In owner's language: accepted reason (default first note line), needs_user decision, or parked wait and PR link."
    },
    "waiting_on": {
      "type": "string",
      "enum": ["someone_else", "external_event", "date"],
      "description": "parked: someone_else, external_event or date. Owner decisions use needs_user; legacy owner_priority is readable."
    },
    "until": {
      "type": "string",
      "description": "parked: duration (\"3d\", \"36h\", \"90m\") or RFC 3339 time, 1m–30d ahead; default 24h. waiting_on=date requires explicit RFC 3339"
    },
    "link": {
      "type": "string",
      "description": "accepted/needs_user card URL. Defaults to PR/MR, note/checks URL or chat."
    },
    "recommend": {
      "type": "string",
      "description": "needs_user: first option label; owner OK sends it to Agent."
    },
    "why_owner": {
      "type": "string",
      "enum": ["irreversible", "visible_to_others", "priority", "acceptance", "only_owner_knows"],
      "description": "needs_user: irreversible (delete/prod/spend), visible_to_others (external send/review), priority, acceptance or only_owner_knows. Decide other matters yourself."
    },
    "options": {
      "type": "array",
      "minItems": 2,
      "maxItems": 4,
      "items": {
        "type": "object",
        "required": ["label", "leads_to"],
        "properties": {
          "label": {"type": "string", "description": "short button label"},
          "leads_to": {"type": "string", "description": "one sentence: what choosing it leads to"}
        }
      },
      "description": "needs_user (required): 2–4 options, recommended first"
    },
    "cost_of_waiting": {
      "type": "string",
      "description": "needs_user: one sentence on waiting cost."
    },
    "question_quote": {
      "type": "string",
      "description": "needs_user: verbatim Agent question when reason paraphrases it, for reply lookup."
    },
    "can_wait": {
      "type": "boolean",
      "description": "needs_user: hold push/card for briefing within 24h and >=12h before deadline; remains in Needs you. Low cost, reversible and private only."
    },
    "deadline": {
      "type": "string",
      "description": "needs_user deadline as duration (\"4h\") or RFC 3339 time, 1m–30d ahead; needs reversible. Default 24h reversible; none for why_owner irreversible/visible_to_others"
    },
    "also_done": {
      "type": "array",
      "maxItems": 6,
      "items": {"type": "string"},
      "description": "accepted: one line per item beyond brief, after criteria."
    },
    "withdraw_needs_user": {
      "type": "boolean",
      "description": "accepted: supervisor/main withdraws needs_user and closes silently."
    },
    "user_check": {
      "type": "boolean",
      "description": "accepted: owner inspects result; shows \"Please verify\" card awaiting \"Pass\" instead of auto-passing; default false"
    },
    "deferred_scope": {
      "type": "string",
      "maxLength": 600,
      "description": "accepted: deferred work or approval in owner's language; card shows first 120 characters."
    },
    "follow_up_todo_id": {
      "type": "string",
      "description": "deferred_scope without user_check: open follow-up whose part_of or after names this task."
    },
    "reversible": {
      "type": "boolean",
      "description": "Can recommend be undone? False for deletion, external send, spending, prod change, irreversible or visible_to_others."
    },
    "evidence": {
      "type": "object",
      "required": ["kind", "target", "wake", "next_actor"],
      "properties": {
        "kind": {
          "type": "string",
          "enum": ["person_reply", "merge_review", "external_event", "date"],
          "description": "External wait kind"
        },
        "target": {"type": "string", "maxLength": 200, "description": "The person or external object"},
        "wake": {"type": "string", "maxLength": 600, "description": "Observable change that ends the wait"},
        "next_actor": {"type": "string", "enum": ["external", "owner"], "description": "external: third party, system or time, without a prior owner step. owner: use needs_user"},
        "url": {"type": "string", "maxLength": 2000, "description": "Required for merge_review (ready PR/MR) and external_event"},
        "interaction_id": {"type": "string", "maxLength": 200, "description": "external_event: this worker's pending owner request ID from agents_list; shows that request."},
        "pr_event": {
          "type": "string",
          "enum": ["terminal", "terminal_or_review"],
          "description": "GitHub PR: terminal for merge/close; terminal_or_review adds submitted reviews."
        },
        "contact": {
          "type": "object",
          "required": ["channel", "url", "sender", "sent_at", "request", "status"],
          "properties": {
            "channel": {"type": "string", "maxLength": 100},
            "url": {"type": "string", "maxLength": 2000, "description": "Sent message or receipt link."},
            "sender": {"type": "string", "maxLength": 200},
            "sent_at": {"type": "string", "format": "date-time", "description": "actual sent time; not in the future"},
            "request": {"type": "string", "maxLength": 600},
            "status": {"type": "string", "enum": ["sent"]}
          },
          "description": "Sent request for person_reply and merge_review (required)"
        },
        "ready": {"type": "boolean", "enum": [true], "description": "merge_review only. PR/MR ready for review"},
        "reply": {
          "type": "object",
          "required": ["source", "brand", "app_id", "account_open_id", "person_open_id", "chat_id", "thread_id", "request_message_id"],
          "properties": {
            "source": {"type": "string", "enum": ["larkcli"]},
            "brand": {"type": "string", "enum": ["feishu", "lark"]},
            "app_id": {"type": "string"},
            "account_open_id": {"type": "string"},
            "person_open_id": {"type": "string", "description": "expected human OpenID in this app, not self"},
            "chat_id": {"type": "string"},
            "thread_id": {"type": "string", "description": "provider topic ID, not root-message ID"},
            "request_message_id": {"type": "string"}
          },
          "description": "person_reply: exact configured lark-cli IDs. contact.url must match topic AppLink. Verified replies go to supervisor."
        }
      },
      "description": "parked requires verified evidence. recorded_by is output only. Missing legacy evidence is unverified."
    }
  }
}
```
