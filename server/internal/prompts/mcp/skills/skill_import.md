Import a user-requested skill through Persona's existing Settings importer. Preview a base64 ZIP (up to 4 MiB compressed) or a current pending project memory proposal; returns validated metadata, a short-lived reference and environment. Install with the same input, reference and environment. Installation and undo wait for the user's permission card showing the validated skill and target computer; never approve for the user. The target is the assistant's configured personal computer. Skills are shared by assistants using that account and load in new conversations. Same-name skills are never overwritten. Preview runs no scripts and grants no permissions. Use status with the original reference and environment after an uncertain response, before retrying: it records previewed, installed or undone and recovers the undo receipt. Receipts expire after ten minutes or a computer restart. If unavailable, inspect Settings > Skills. Cancel discards an unused preview. Undo takes an installed receipt, refuses edited/replaced files and retains recovery data. An older computer may require a Persona update.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "additionalProperties": false,
  "required": ["op"],
  "properties": {
    "op": {"type": "string", "enum": ["preview", "install", "status", "cancel", "undo"]},
    "archive": {"type": "string", "maxLength": 5592408, "description": "Identical base64 ZIP for preview and install, unless importing a pending proposal. No secrets."},
    "reflect_project": {"type": "string", "maxLength": 256, "description": "The proposal's project slug, supplied with reflect_proposal instead of archive."},
    "reflect_proposal": {"type": "string", "maxLength": 256, "description": "Pending memory proposal ID. Use the same project and ID for preview and install."},
    "reference": {"type": "string", "maxLength": 256, "description": "Opaque receipt from preview/install, required except for preview. Never invent one."},
    "environment": {"type": "string", "maxLength": 128, "description": "Environment returned by preview, required except for preview. A changed assistant computer requires a fresh preview."}
  }
}
```
