{{.Head}}
Each one below keeps its own heading and its own "Event data"; weigh each on its own, and the severity line under an event applies to that event only. If several of them concern the same thing, answer them together in one reply.

{{range .Events}}--- Event {{.N}} of {{$.Count}} ---
{{.Text}}

{{end}}
