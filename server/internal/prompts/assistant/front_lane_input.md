Working on now:
{{with .Doing}}{{.}}{{else}}- not known{{end}}

Leads (id: name):{{range .Leads}}
- {{.ID}}: {{.Title}}{{with .Project}} (project {{.}}){{end}}{{else}}
- none{{end}}
{{if .Earlier}}
Just before:{{range .Earlier}}
- Owner: {{.Said}}
  {{if .Lead}}Went to: {{.Lead}}{{else}}Answered: {{.Answer}}{{end}}{{end}}
{{end}}
Message:
{{.Message}}
