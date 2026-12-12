Close personal to-dos at the user's request. Direction leaders may close their own agentless to-dos directly when the work or all children are done. Record the outcome or reason in the notes. Phone confirmation is required for another conversation's to-dos or tasks with active Agents. If declined, nothing changes. Use concern_report for concerns.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["id"],
  "properties": {
    "id": {
      "type": "string",
      "description": "the to-do's id (todo_…), as todo_list gives it"
    }
  }
}
```
