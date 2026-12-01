package assistant

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

// Owner-risk text matching must classify the action, not an identifier that happens to contain a risk
// word. A permission to inspect sender, commentary or deletegate is ordinary work a supervisor decides;
// before identifier boundaries, substring matching mis-stamped those cards as trusted outward or
// irreversible owner decisions (permissionDecisionClass), sending them to the owner instead.
func TestOwnerRiskWordsRespectIdentifierBoundaries(t *testing.T) {
	cases := []struct {
		name    string
		ix      proto.Interaction
		isOwner bool
	}{
		{"sender identifier", proto.Interaction{Kind: proto.IxPermission, ToolName: "Read", Summary: "Inspect the sender interface", ToolInput: []byte(`{"file_path":"/work/sender.go"}`)}, false},
		{"commentary identifier", proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", ToolInput: []byte(`{"command":"grep -R commentary ./internal"}`)}, false},
		{"deletegate identifier", proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", ToolInput: []byte(`{"command":"go test ./internal/deletegate"}`)}, false},
		{"comment_id identifier", proto.Interaction{Kind: proto.IxPermission, ToolName: "Read", Summary: "Inspect comment_id"}, false},
		{"send_to identifier", proto.Interaction{Kind: proto.IxPermission, ToolName: "Read", Summary: "Inspect send_to"}, false},
		{"sending_status identifier", proto.Interaction{Kind: proto.IxPermission, ToolName: "Read", Summary: "Inspect sending_status"}, false},
		{"delete_after identifier", proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", ToolInput: []byte(`{"command":"go test ./internal/delete_after"}`)}, false},
		{"send.go filename", proto.Interaction{Kind: proto.IxPermission, ToolName: "Read", Summary: "Which send.go implementation should I inspect?"}, false},
		{"delete.go filename", proto.Interaction{Kind: proto.IxPermission, ToolName: "Read", Summary: "Inspect delete.go"}, false},
		{"Grep send.go filename", proto.Interaction{Kind: proto.IxPermission, ToolName: "Grep", Summary: "Search send.go for the interface", ToolInput: []byte(`{"pattern":"sender","path":"send.go"}`)}, false},
		{"Glob delete.go filename", proto.Interaction{Kind: proto.IxPermission, ToolName: "Glob", ToolInput: []byte(`{"pattern":"**/delete.go"}`)}, false},
		{"LS source filenames", proto.Interaction{Kind: proto.IxPermission, ToolName: "LS", Summary: "List send.go and delete.go"}, false},
		{"React framework discussion", proto.Interaction{Kind: proto.IxQuestion, Questions: []proto.Question{{Question: "Should this component use React or Vue?"}}}, false},
		{"actual send command", proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", ToolInput: []byte(`{"command":"send the release announcement"}`)}, true},
		{"actual delete command", proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", ToolInput: []byte(`{"command":"delete the old user records"}`)}, true},
		{"punctuation separated send", proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", ToolInput: []byte(`{"command":"send-to the public channel"}`)}, true},
		{"capitalized send summary", proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", Summary: "Send the release announcement"}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := userApproval(tc.ix) != ""; got != tc.isOwner {
				t.Fatalf("owner-only = %v, want %v (%q)", got, tc.isOwner, userApproval(tc.ix))
			}
		})
	}
}

// A source-file suffix is a filename reference only on explicit read-only file tools. Bash and unknown tools run
// the named script, so the suffix cannot quiet an owner-risk word; the permission gate and trusted DecisionClass
// share the same result.
func TestOwnerRiskCommandFilenamesAndResendVerbsStayOwnerOnly(t *testing.T) {
	cases := []struct {
		name  string
		ix    proto.Interaction
		class proto.DecisionClass
	}{
		{"python delete script", proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", ToolInput: []byte(`{"command":"python3 delete.py --all"}`)}, proto.DecisionIrreversible},
		{"shell delete script", proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", ToolInput: []byte(`{"command":"./delete.sh --all"}`)}, proto.DecisionIrreversible},
		{"node send script", proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", ToolInput: []byte(`{"command":"node send.js"}`)}, proto.DecisionOutward},
		{"bash send script", proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", ToolInput: []byte(`{"command":"bash send.py"}`)}, proto.DecisionOutward},
		{"unknown tool delete script", proto.Interaction{Kind: proto.IxPermission, ToolName: "CustomTool", Summary: "Run delete.py --all"}, proto.DecisionIrreversible},
		{"resend sentence", proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", Summary: "Resend the invoice to the customer"}, proto.DecisionOutward},
		{"sendmail command", proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", ToolInput: []byte(`{"command":"sendmail -t < mail.txt"}`)}, proto.DecisionOutward},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if why := userApproval(tc.ix); why == "" {
				t.Fatalf("userApproval did not reserve the card for the owner: %q", why)
			}
			if got := permissionDecisionClass(tc.ix); got != tc.class {
				t.Fatalf("permissionDecisionClass = %q, want %q", got, tc.class)
			}
		})
	}
}

// Whole-identifier boundaries must not lose the genuine inflected actions the substring match used to
// catch, and non-ASCII risk words keep their substring behavior because Chinese text has no word spaces.
func TestOwnerRiskWordsKeepInflectedFormsAndChineseMatches(t *testing.T) {
	cases := []struct {
		summary string
		isOwner bool
	}{
		{"Sending the public announcement", true},
		{"Resending the invoice to the customer", true},
		{"Resends the invoice to the customer", true},
		{"Commenting on the public issue", true},
		{"Commented on the public issue", true},
		{"Deleted the old records", true},
		{"Deleting the old records", true},
		{"为订阅付费", true},    // i18n-ignore: synthetic owner-risk card
		{"删除旧数据", true},    // i18n-ignore: synthetic owner-risk card
		{"发送消息给订阅者", true}, // i18n-ignore: synthetic owner-risk card
	}
	for _, tc := range cases {
		t.Run(tc.summary, func(t *testing.T) {
			ix := proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", Summary: tc.summary}
			if why := userApproval(ix); why == "" {
				t.Fatalf("%q was not kept owner-only: %q", tc.summary, why)
			}
		})
	}
}

// The trusted producer-side stamp shares the risk words: a false identifier match must not mint a trusted
// DecisionClass, and genuine actions keep the class the ledger reports.
func TestOwnerRiskDecisionClassSkipsIdentifiers(t *testing.T) {
	cases := []struct {
		name  string
		ix    proto.Interaction
		class proto.DecisionClass
	}{
		{"sender", proto.Interaction{Kind: proto.IxPermission, ToolName: "Read", Summary: "Inspect the sender interface"}, ""},
		{"commentary", proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", ToolInput: []byte(`{"command":"grep -R commentary ./internal"}`)}, ""},
		{"deletegate", proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", ToolInput: []byte(`{"command":"go test ./internal/deletegate"}`)}, ""},
		{"sending_status", proto.Interaction{Kind: proto.IxPermission, ToolName: "Read", Summary: "Inspect sending_status"}, ""},
		{"send.go", proto.Interaction{Kind: proto.IxPermission, ToolName: "Read", Summary: "Inspect send.go"}, ""},
		{"delete", proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", ToolInput: []byte(`{"command":"delete the old records"}`)}, proto.DecisionIrreversible},
		{"deleted inflection", proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", Summary: "Deleted the old records"}, proto.DecisionIrreversible},
		{"send", proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", ToolInput: []byte(`{"command":"send the announcement"}`)}, proto.DecisionOutward},
		{"sending inflection", proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", Summary: "Sending the announcement"}, proto.DecisionOutward},
		{"commenting inflection", proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", Summary: "Commenting on the public issue"}, proto.DecisionOutward},
		{"Chinese payment", proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", ToolInput: []byte(`{"command":"为订阅付费"}`)}, proto.DecisionMoney},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := permissionDecisionClass(tc.ix); got != tc.class {
				t.Fatalf("permissionDecisionClass = %q, want %q", got, tc.class)
			}
		})
	}
}

// Terminal dialog classification shares the same words: a filename or an identifier in a parsed dialog is
// not an owner decision, while a genuine outward or irreversible dialog stays with the owner.
func TestOwnerRiskScreenDialogRespectsIdentifierBoundaries(t *testing.T) {
	cases := []struct {
		name    string
		dialog  *screen.Dialog
		isOwner bool
		class   proto.DecisionClass
	}{
		{"send.go filename", &screen.Dialog{Question: "Which send.go implementation should I inspect?", Options: []screen.Option{{Key: "1", Label: "Yes"}, {Key: "2", Label: "No"}}}, false, ""},
		{"commentary identifier", &screen.Dialog{Question: "Should I keep this commentary section?", Options: []screen.Option{{Key: "1", Label: "Yes"}, {Key: "2", Label: "No"}}}, false, ""},
		{"command delete script", &screen.Dialog{Question: "Run this cleanup?", Command: "./delete.sh", Options: []screen.Option{{Key: "1", Label: "Yes"}, {Key: "2", Label: "No"}}}, true, proto.DecisionIrreversible},
		{"command send script", &screen.Dialog{Question: "Run the mailer?", Command: "node send.js", Options: []screen.Option{{Key: "1", Label: "Yes"}, {Key: "2", Label: "No"}}}, true, proto.DecisionOutward},
		{"command resend", &screen.Dialog{Question: "Resend the invoice to the customer?", Options: []screen.Option{{Key: "1", Label: "Yes"}, {Key: "2", Label: "No"}}}, true, proto.DecisionOutward},
		{"genuine outward dialog", &screen.Dialog{Question: "Should I send the release announcement?", Options: []screen.Option{{Key: "1", Label: "Yes"}, {Key: "2", Label: "No"}}}, true, proto.DecisionOutward},
		{"inflected outward dialog", &screen.Dialog{Question: "Commenting on the public issue?", Options: []screen.Option{{Key: "1", Label: "Yes"}, {Key: "2", Label: "No"}}}, true, proto.DecisionOutward},
		{"genuine delete dialog", &screen.Dialog{Question: "Should I delete the old records?", Warning: "This cannot be undone", Options: []screen.Option{{Key: "1", Label: "Yes"}, {Key: "2", Label: "No"}}}, true, proto.DecisionIrreversible},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ix := proto.Interaction{Kind: proto.IxScreen, Dialog: tc.dialog}
			if got := userScreen(ix) != ""; got != tc.isOwner {
				t.Fatalf("userScreen owner-only = %v, want %v (%q)", got, tc.isOwner, userScreen(ix))
			}
			if got := screenDecisionClass(ix); got != tc.class {
				t.Fatalf("screenDecisionClass = %q, want %q", got, tc.class)
			}
		})
	}
}
