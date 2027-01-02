package memoryapp_test

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
)

func TestTurnEntityQueryUsesSharedSystemEnvelopeCleaning(t *testing.T) {
	const question = "Inspect alpha-gateway"
	tests := []struct {
		name string
		raw  string
		want string
	}{
		{
			name: "trailing structured attachment suffix",
			raw:  question + "\n<persona-context kind=\"attachments\">/tmp/example-node/alpha-gateway.pdf</persona-context>",
			want: question,
		},
		{
			name: "legacy plain unsupported suffix",
			raw:  question + "\n（微信里还发来了这些，机器人还不能转交：一段视频）",
			want: question,
		},
		{
			name: "plain A2A return marker",
			raw:  "A2A task-42 answer\na2a_report notify_user",
			want: "",
		},
		{
			name: "long leading context before user body",
			raw:  "<persona-context kind=\"context\">" + strings.Repeat("notify_user ask_user example-node ", 200) + "</persona-context>\n" + question,
			want: question,
		},
		{
			name: "workspace shell forwarded by the node is removed for entity recall",
			raw:  `<persona-context kind="workspace" machine="box" cwd="/work/project"></persona-context>` + "\n" + question,
			want: question,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := memoryapp.TurnEntityQuery(tc.raw); got != tc.want {
				t.Fatalf("TurnEntityQuery() = %q, want %q", got, tc.want)
			}
		})
	}
}
