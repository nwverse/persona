package prompts

// The knowledge map's weekly tidy (docs/assistant/knowledge.md "Weekly tidying of topics (Labs)"): the first message of
// the Claude Code session the organize lane starts on the user's computer once a week (kb/organize_weekly). The
// session reads the files the lane put in its working directory, runs a dynamic workflow (drafters on the cheap tier,
// one reviewer with one vote on material picked by a fixed rule) and writes one list of entries back; the lane checks
// every entry against the knowledge base before anything is written, and takes the count on the answer's last line
// only to check it against the file. It is English single-source (docs/assistant/prompts.md, "Language migration"): the
// owner's language is the language of what the session writes for people, the one lines, the reasons and its summary,
// and of a new name when the names around it mix languages.

// KBOrganizeWeekly is the weekly round's first message. Topics are the round's topics in order; SerialTopics is how
// many of them a session without a workflow looks into (Serial: this one has none, the start refused ultracode).
// Model is the drafters' model as the workflow script names it; List is the file the session writes, Marker the word
// its answer's last line starts with.
type KBOrganizeWeekly struct {
	// Language is the owner's language as the knowledge base's prompts take it ("" is Chinese): what the session writes
	// for people is in it. The instructions are English whatever it is.
	Language     string
	Owner        string
	Run          string
	First        bool
	Serial       bool
	Topics       []string
	SerialTopics int
	MaxAgents    int
	MaxOps       int
	MaxMerges    int
	Minutes      int
	Model        string
	List         string
	Marker       string
}

func RenderKBOrganizeWeekly(p KBOrganizeWeekly) string { return render("kb/organize_weekly", p) }
