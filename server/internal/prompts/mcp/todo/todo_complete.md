Close to-dos. Leaders close own agentless done to-dos with outcome. Other conversations'/active-Agent closes need phone confirmation. Concerns: concern_report. todo_ask_…: close once answered/overtaken with reason; outward needs evidence after 24h.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["id"],
  "properties": {
    "id": {
      "type": "string",
      "description": "the to-do's id (todo_…), as todo_list gives it"
    },
    "reason": {
      "type": "string",
      "description": "evidence (required for outward direct close)"
    }
  }
}
```
