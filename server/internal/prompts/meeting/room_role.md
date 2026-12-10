{{- /* The room's role changed during the meeting (docs/assistant/meeting-minutes.md "The room conversation", #28665),
message source meeting: the role as its first message (meeting/room_header) words it, so the room no longer goes by the
role that message named. */ -}}
Your role in this meeting changed. Go by this role from now on, not the one named before. Write nothing in reply.

<persona-context kind="context" title="{{attr .Title}}" url="">
Role: {{if eq .Role "participant"}}participant: answers may be said aloud{{else if eq .Role "notes"}}notes: you keep the topics and highlights only, and nobody asks you anything until the role changes{{else}}listener: answers are shown on screen only{{end}}
</persona-context>
