（督办：验收没通过，第 {{.Round}} 轮返工，最多 {{.Max}} 轮）
{{with .Checks}}逐条验收：
{{range .}}- {{if .Met}}✅{{else}}❌{{end}} {{.Criterion}}{{with .Evidence}}：{{.}}{{end}}
{{end}}{{end}}{{with .Note}}
要你做的：
{{.}}
{{end}}
先判断单点遗漏还是设计问题，写一句依据：单点直接修；设计问题查同类再改；超范围报主管。逐条给证据，做不到说明原因和决定人。
