Working on now:
{{with .Doing}}{{.}}{{else}}- not known{{end}}

Leads (id: name):{{range .Leads}}
- {{.ID}}: {{.Title}}{{with .Project}} (project {{.}}){{end}}{{else}}
- none{{end}}

Message:
{{.Message}}
