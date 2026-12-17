KB write; dirs=machine:path; merge/unmerge alone; remove_* unlinks; retire_memory tombstones.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["kind", "id"],
  "properties": {
    "kind": {
      "type": "string",
      "enum": ["projects", "chats", "people", "docs", "meetings", "events", "recordings", "topics"]
    },
    "id": {
      "type": "string"
    },
    "create": {
      "type": "boolean"
    },
    "stable_identity": {
      "type": "array",
      "items": {
        "type": "object",
        "required": ["kind", "value"],
        "properties": {
          "kind": { "type": "string", "enum": ["email", "phone", "github", "telegram", "lark"] },
          "value": { "type": "string" }
        }
      }
    },
    "op_id": {
      "type": "string"
    },
    "ack_timeline_through": {
      "type": "integer",
      "description": "timeline end"
    },
    "ack_timeline_hash": {
      "type": "string"
    },
    "merge_into": {
      "type": "string"
    },
    "unmerge": {
      "type": "boolean"
    },
    "parent": {
      "type": "string"
    },
    "milestone": {
      "type": "object",
      "properties": {
        "id": { "type": "string" },
        "title": { "type": "string" },
        "target": { "type": "string", "description": "YYYY-MM-DD" },
        "state": { "type": "string", "enum": ["open", "accepted", "not_accepted"] },
        "remove": { "type": "boolean" }
      }
    },
    "name": { "type": "string" },
    "project_kind": {
      "type": "string",
      "enum": ["short", "long"]
    },
    "project_mode": {
      "type": "string",
      "enum": ["full", "reference-only"]
    },
    "source_urls": {
      "type": "array",
      "items": { "type": "string" },
      "description": "replace; [] clears"
    },
    "status": {
      "type": "string",
      "enum": ["active", "paused", "done"]
    },
    "goal": { "type": "string" },
    "my_role": { "type": "string" },
    "note": { "type": "string" },
    "communication_style": {
      "type": "string",
      "description": "chats/people"
    },
    "importance": {
      "type": "string",
      "enum": ["P0", "P1", "P2", "P3"]
    },
    "relevance": { "type": "integer" },
    "tags": {
      "type": "array",
      "items": { "type": "string" }
    },
    "summary": {
      "type": "string"
    },
    "log": {
      "type": "string"
    },
    "aliases": {
      "type": "array",
      "items": { "type": "string" }
    },
    "remove_aliases": {
      "type": "array",
      "items": { "type": "string" }
    },
    "chats": {
      "type": "array",
      "items": { "type": "string" }
    },
    "remove_chats": {
      "type": "array",
      "items": { "type": "string" }
    },
    "people": {
      "type": "array",
      "items": { "type": "string" }
    },
    "remove_people": {
      "type": "array",
      "items": { "type": "string" }
    },
    "dirs": {
      "type": "array",
      "items": { "type": "string" }
    },
    "projects": {
      "type": "array",
      "items": { "type": "string" }
    },
    "remove_projects": {
      "type": "array",
      "items": { "type": "string" }
    },
    "retire_memory": {
      "type": "array",
      "maxItems": 10,
      "items": {
        "type": "object",
        "required": ["id"],
        "properties": {
          "id": { "type": "string" },
          "reason": { "type": "string" }
        }
      }
    },
    "relations_add": {
      "type": "array",
      "description": "relation kind",
      "items": {
        "type": "object",
        "required": ["kind", "to"],
        "properties": {
          "kind": { "type": "string" },
          "to": { "type": "string" },
          "weight": { "type": "integer" },
          "basis": { "type": "string" },
          "source": { "type": "string" }
        }
      }
    },
    "relations_remove": {
      "type": "array",
      "items": {
        "type": "object",
        "required": ["kind", "to"],
        "properties": {
          "kind": { "type": "string" },
          "to": { "type": "string" }
        }
      }
    }
  }
}
```
