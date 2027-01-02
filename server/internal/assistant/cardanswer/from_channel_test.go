package cardanswer

import (
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestFromChannel(t *testing.T) {
	yes, no := true, false
	allow, deny := proto.Resolution{Allow: &yes}, proto.Resolution{Allow: &no}
	outward := func(p *proto.ApprovalMessagePreview) proto.Interaction {
		return proto.Interaction{Kind: proto.IxPermission, ToolName: "example_tool", OutwardWrite: true, MessagePreview: p}
	}
	floor := outward(&proto.ApprovalMessagePreview{Body: "hello"})
	floor.RequiresReview = true
	senders := floor
	senders.SenderOptions = []proto.SenderOption{{Key: "bot", Disabled: true}}
	form := proto.Interaction{Kind: proto.IxPermission, Fields: []proto.Field{{Key: "password"}}}
	review, fill := i18n.Err("assistant-feishu_cards.permission_review_in_app"), i18n.Err("assistant-channels_plugin.fill_in_app")
	for name, tc := range map[string]struct {
		ix   proto.Interaction
		r    proto.Resolution
		want error
	}{
		"ordinary":                {proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash"}, allow, nil},
		"whole message":           {outward(&proto.ApprovalMessagePreview{Body: "hello"}), allow, nil},
		"review floor":            {floor, allow, review},
		"review floor, always":    {floor, proto.Resolution{Allow: &yes, Always: true}, review},
		"review floor, no choice": {floor, proto.Resolution{}, review},
		"review floor, declined":  {floor, deny, nil},
		"not outward, floor":      {proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", RequiresReview: true}, allow, review},
		"cut message":             {outward(&proto.ApprovalMessagePreview{Body: "hi", Truncated: true}), allow, review},
		"cut message, declined":   {outward(&proto.ApprovalMessagePreview{Body: "hi", Truncated: true}), deny, nil},
		"long message":            {outward(&proto.ApprovalMessagePreview{Body: strings.Repeat("x", 2501)}), allow, review},
		"no message":              {outward(nil), allow, review},
		"question":                {proto.Interaction{Kind: proto.IxQuestion}, proto.Resolution{Answers: map[string]string{"Which?": "A"}}, nil},
		"plan":                    {proto.Interaction{Kind: proto.IxPlan}, proto.Resolution{Approve: &yes}, nil},
		"question to publish":     {proto.Interaction{Kind: proto.IxQuestion, OutwardWrite: true, RequiresReview: true}, proto.Resolution{Answers: map[string]string{"Publish?": "Publish"}}, nil},
		"outward plan":            {proto.Interaction{Kind: proto.IxPlan, OutwardWrite: true, RequiresReview: true}, proto.Resolution{Approve: &yes}, nil},
		"outward dialog":          {proto.Interaction{Kind: proto.IxScreen, OutwardWrite: true, RequiresReview: true}, proto.Resolution{Option: "k1"}, nil},
		"sender before floor":     {senders, allow, ErrInvalidSenderSelection},
		"edit of no text":         {floor, proto.Resolution{Allow: &yes, EditedText: "other"}, ErrInvalidEditedAnswer},
		"form":                    {form, proto.Resolution{Allow: &yes, Values: map[string]string{"password": "x"}}, fill},
		"form, declined":          {form, proto.Resolution{Allow: &no, Values: map[string]string{"password": "x"}}, nil},
	} {
		for _, ch := range []string{channel.Feishu, "examplechat"} {
			r, err := FromChannel(ch, tc.ix, tc.r, 1000)
			if !errors.Is(err, tc.want) && (err == nil || tc.want == nil || err.Error() != tc.want.Error()) {
				t.Errorf("%s in %s: %v, want %v", name, ch, err, tc.want)
			}
			if err == nil && len(r.Values) != 0 {
				t.Errorf("%s in %s: kept the values %v", name, ch, r.Values)
			}
		}
	}
}
