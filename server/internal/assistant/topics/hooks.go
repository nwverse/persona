package topics

// The root package's topic integration tests set and read the component's state through these; they go as those tests
// move here.

// WorkersState is the organization's book of jobs, follow-ups and backoffs, whose clock and timer a test sets and
// whose entries it reads under its lock.
func (c *Component) WorkersState() *ConversationTopicWorkerBook { return &c.conversationTopicWorkers }

// SetJSONModel makes m the topics' model instead of the configured knowledge model.
func (c *Component) SetJSONModel(m JSONModel) { c.conversationTopicJSON = m }
