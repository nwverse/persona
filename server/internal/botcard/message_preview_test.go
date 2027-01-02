package botcard

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestPermissionNeedsFullReview(t *testing.T) {
	body := func(n int) *proto.ApprovalMessagePreview {
		return &proto.ApprovalMessagePreview{Body: strings.Repeat("x", n)}
	}
	for name, tc := range map[string]struct {
		ix   proto.Interaction
		want bool
	}{
		"ordinary permission":         {proto.Interaction{ToolName: "Bash"}, false},
		"review floor":                {proto.Interaction{ToolName: "Bash", RequiresReview: true}, true},
		"whole body":                  {proto.Interaction{OutwardWrite: true, MessagePreview: body(MaxMessagePreviewRunes)}, false},
		"whole body and review floor": {proto.Interaction{OutwardWrite: true, MessagePreview: body(5), RequiresReview: true}, true},
		"body too long":               {proto.Interaction{OutwardWrite: true, MessagePreview: body(MaxMessagePreviewRunes + 1)}, true},
		"body cut upstream":           {proto.Interaction{OutwardWrite: true, MessagePreview: &proto.ApprovalMessagePreview{Body: "hi", Truncated: true}}, true},
		"no body":                     {proto.Interaction{OutwardWrite: true}, true},
		"editable text":               {proto.Interaction{OutwardWrite: true, EditableText: strings.Repeat("x", MaxEditInputRunes)}, false},
		"editable text too long":      {proto.Interaction{OutwardWrite: true, EditableText: strings.Repeat("x", MaxEditInputRunes+1)}, true},
		"summary too long":            {proto.Interaction{OutwardWrite: true, MessagePreview: body(5), Summary: strings.Repeat("x", MaxPermissionSummaryRunes+1)}, true},
		"exact owner proposal":        {proto.Interaction{OutwardWrite: true, OwnerProposal: true, ApprovalBatchID: "batch"}, false},
		"owner proposal to review":    {proto.Interaction{OutwardWrite: true, OwnerProposal: true, ApprovalBatchID: "batch", RequiresReview: true}, true},
	} {
		tc.ix.Kind = proto.IxPermission
		if got := PermissionNeedsFullReview(tc.ix); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
		for _, kind := range []string{proto.IxQuestion, proto.IxPlan, proto.IxScreen} {
			if tc.ix.Kind = kind; PermissionNeedsFullReview(tc.ix) {
				t.Errorf("%s: a %s is held for review as a permission is", name, kind)
			}
		}
	}
}
