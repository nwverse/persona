List keys/inputs; get reads one: inbox sorting/task links, 关于我, default launcher, mail accounts, machine Claude Code exclusions and extensions. set/add/remove: before→after; wait for phone approval. Enter secrets there, never in chat. Change only asked settings.

Model groups model_config.{kb,inbox.triage,agent.delegate,translate}: get: effective binding/revision, compatible purpose.provider_ids. set/test use one listed provider ID. Provider changes clear model/effort/permission mode. test checks connection only (no approval/save); offline/unverified providers may still be saved.

assistant.agent_communication defaults false: owner-confirmed per-Agent scopes only. Main-only phone-approved replacement of assistant.standing_authorizations at current revision. Fields: machine_id, absolute directory, actions[merge,push,deploy-test,deploy-production,send,delete,spend], conditions, exact user quote, source, reversible. Keep unchanged IDs; replace via remove+ID-less add. Never invent quotes/expand scope. Auto-answer only independently verifiable conditions, never tool permissions. Revoke in Settings.
Agent messages: messages={channel,identity:user|bot,scenario:assistant_message,target:"",delegation:{machine_id,session_id,todo_id?,recipients:exact IDs[],topic,expires_at:RFC3339 within 24h,allow_groups:false,allow_everyone:false}}; actions[send],reversible=true,conditions[],machine_id/directory:"". Task end expires sooner.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "properties": {
    "action": {
      "type": "string",
      "enum": ["list", "get", "set", "test", "add", "remove"],
      "description": "default list"
    },
    "key": {
      "type": "string",
      "description": "Key from list"
    },
    "value": {
      "type": ["string", "number", "integer", "boolean", "object", "array", "null"],
      "description": "set:value; test:provider ID; add:item from list"
    },
    "id": {
      "type": "string",
      "description": "remove:ID from get"
    },
    "reason": {
      "type": "string"
    },
    "user_quote": {
      "type": "string",
      "description": "Exact owner's words; never invent"
    }
  },
  "additionalProperties": false
}
```
