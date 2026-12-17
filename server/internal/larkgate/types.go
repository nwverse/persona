package larkgate

// Core call and verdict types moved from the node root.
// LarkCall is one gated command's or lark-cli's invocation read off a Bash command.
type LarkCall struct {
	Gate    int    // the command gate (index in the config's Gates); -1 for lark-cli
	Method  string // HTTP method; "CLI" for a lark-cli command (larkcligate.go)
	Path    string // without /agent/v1 and the query string; a lark-cli command's words joined by "/"
	Query   string
	Body    string // JSON text, a file's content (@file, cut), or "upload file X" (in Chinese)
	Account string // Agent API's actual routed account; "1" is normalized to the primary "".

	CLI  bool     // lark-cli
	Risk string   // lark-cli's own risk level for a "CLI" call: read | write | high-risk-write ("" unknown, LarkCLIMissing)
	Args []string // lark-cli's arguments, for the phone card

	localQuery        bool // a literal status query, never a proxy request
	downloadLocal     bool // the message resource shortcut and its inputs describe a local file save
	fileBody          bool // an @file body input whose content can change between check time and send time (#8413)
	fileBodyTruncated bool // true only when ReadBodyFileMeta actually clipped @file past 4000 runes
	fileBodyAmbiguous bool // true when the full @file bytes failed DecodeGateJSON as an ambiguous/non-canonical JSON payload
	opaqueBody        bool // HTTP request body could not be inspected as an unambiguous bounded JSON object (gateproxy.go)
	bodyLiteral       bool // the shell passes Body on as read: a $ in it is literal, not an expansion (#22201)
	relFile           bool // a relative @file body or query input, read from the conversation's directory (ClassifyLark, #8404)
	queryUnknown      bool // execution-time stdin, expansion, or -G data cannot be bound to a query-confirmed grant
	dataInQuery       bool // -G moved the parsed data argument to the query, leaving the actual request body empty
	unverified        bool // call carried dynamic flags/paths, unsafe argument substitutions, or unverified remote/relative-file context
}

// LarkVerdict: what the gate makes of a whole Bash command.
type LarkVerdict struct {
	analysisCommand          string // normalized shell text used for classification and rule matching
	calls                    []LarkCall
	deny                     string // why the command is refused
	other                    bool   // something besides gated calls and filters: the usual permission flow decides
	unsure                   bool   // a command-word substitution prevents bypass and requires whole-command confirmation
	unparsed                 bool   // the command could not be split into its parts at all
	unknown                  bool   // a CLI call or indirect execution could not be classified
	dynamic                  bool   // an expansion supplies an executable name
	cliWrite                 bool   // a lark-cli call that is not a known read, even in a command the gate cannot follow
	suspectOutbound          bool   // an unparsed/ambiguous route best-effort decodes/cleans to an outbound send shape: fail closed
	unread                   []int  // gates (indexes in the config's Gates) called in a way the gate could not read
	nonCallMentionsGateOrCLI bool   // any non-call segment, assignment, redirect or wrapper mentions lark-cli or a gate
	executableEnv            bool   // an untrusted executable-loading environment assignment (PATH, LD_*, etc.) appeared
}
