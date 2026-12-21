package prompts

func RenderTaskConversationContext(language, id, title, notes, state string) string {
	return render("assistant/task_conversation_context", struct {
		Language, ID, Title, Notes, State string
	}{language, ContextBody(id), ContextBody(title), ContextBody(notes), state})
}
