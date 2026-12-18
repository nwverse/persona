Add or remove knowledge relations in a known writable space. to=kind/id. owns/decides: people->projects/topics; reports_to: people->people; depends_on: projects->projects/topics; consumes_from: projects->projects; overlaps_with: same kind. Agent writes do not replace human edges.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["kind", "id"],
  "properties": {
    "kind": { "type": "string", "enum": ["projects", "people", "topics"] },
    "id": { "type": "string" },
    "relations_add": {
      "type": "array",
      "items": {
        "type": "object",
        "required": ["kind", "to"],
        "properties": {
          "kind": { "type": "string", "enum": ["owns", "reports_to", "depends_on", "consumes_from", "overlaps_with", "decides_for"] },
          "to": { "type": "string", "description": "target kind/id" },
          "weight": { "type": "integer" },
          "basis": { "type": "string", "description": "one line, <=160 bytes" },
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
          "kind": { "type": "string", "enum": ["owns", "reports_to", "depends_on", "consumes_from", "overlaps_with", "decides_for"] },
          "to": { "type": "string", "description": "target kind/id" }
        }
      }
    }
  }
}
```
