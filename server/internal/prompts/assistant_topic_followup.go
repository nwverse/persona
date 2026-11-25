package prompts

type TopicFollowup struct {
	URL, Message, Sender, At, Delivery string
}

func RenderTopicFollowup(d TopicFollowup) string { return render("assistant/topic_followup", d) }
