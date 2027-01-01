Now: {{with .Now}}{{.}}{{else}}not known{{end}}

Persona is working on:
{{with .Doing}}{{.}}{{else}}- not known{{end}}

Direction leads:{{range .Leads}}
- {{.Title}}{{with .Project}} (project {{.}}){{end}}{{else}}
- none{{end}}

Open to-dos:
{{with .Todos}}{{.}}{{else}}- none{{end}}

Scheduled:
{{with .Followups}}{{.}}{{else}}- none{{end}}
{{if .Searched}}
Found in the notes:
{{with .Notes}}{{.}}{{else}}- nothing{{end}}
{{end}}{{if .Earlier}}
Answered just before:{{range .Earlier}}
- Owner: {{.Said}}
  Answer: {{.Answer}}{{end}}
{{end}}
Message:
{{.Message}}
