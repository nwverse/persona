package assistant

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/inbox/assist/post"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/proto"
)

// inboxPosts is the assistant's own-row writer; callers outside the inbox files use this owner accessor.
func (s *Service) inboxPosts() *post.Posts { return s.inbox.posts }

// postHost is what the assistant's own Inbox rows ask of the conversation, schedule and privacy facilities.
type postHost struct{ s *Service }

var _ post.Host = postHost{}

func (h postHost) InboxPostSetting(ctx context.Context) *bool { return h.s.settings(ctx).InboxPost }
func (h postHost) ScheduledInboxTask(ctx context.Context, machine, session string) (schedule.Task, bool) {
	return h.s.schedule().ScheduledInboxTask(ctx, machine, session)
}
func (h postHost) LockedSchedule(ctx context.Context) (*schedule.Schedule, error) {
	return h.s.schedule().LockedSchedule(ctx)
}
func (h postHost) Ready(ctx context.Context) error { return h.s.inboxReady(ctx) }
func (h postHost) ConversationAvailable(ctx context.Context, machine, session string) error {
	return h.s.conversationAvailable(ctx, machine, session)
}
func (h postHost) HoldConversationRead() func() { return h.s.conversationGuard.HoldRead() }
func (h postHost) JustMeNow(machine, session string) bool {
	return h.s.meetingHooks().JustMeNow(machine, session)
}
func (h postHost) SelfPolicy(ctx context.Context, self string) (redacts, hidesFromExtensions bool) {
	policy := h.s.selfPolicy(ctx, self)
	return policy.Redacts(), policy.HidesFromExtensions()
}
func (h postHost) WebBase(ctx context.Context) string { return h.s.webBase(ctx) }
func (h postHost) ConversationLink(web, machine, session string) string {
	return sessionLink(web, machine, session, true)
}
func (h postHost) Session(ctx context.Context, machine, session string) (proto.Session, bool) {
	return h.s.session(ctx, machine, session)
}
func (h postHost) LastTurn(ctx context.Context, machine, session string) string {
	_, answer := h.s.lastTurn(ctx, machine, session)
	return answer
}
func (h postHost) Logf(format string, args ...any) { h.s.logf(format, args...) }
