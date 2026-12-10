package tonecard

import (
	"github.com/nwverse/persona/server/internal/domainkit/defect"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
)

// The thresholds DeriveSetting reads.
const (
	// smallGroupMost is the most members, the owner included, a group may have and still be familiar.
	smallGroupMost = 10
	// familiarDays is the fewest days in the last 30 with a line from the owner that make an internal chat familiar.
	familiarDays = 3
	// familiarDaysUnknownReach is the same where nothing says whether the chat stays inside the organisation: an
	// unknown reach asks for more evidence, never less.
	familiarDaysUnknownReach = 5
)

// Signals are the facts a setting is derived from: the chat's shape, its members, the days the owner wrote in it and
// its reach. Every one may be unknown (none), and an unknown signal never makes a setting more casual.
// The zero Signals is a chat nothing is known of, a real value: DeriveSetting reads it as public and professional.
type Signals struct {
	chat      opt.Option[ChatShape]
	members   opt.Option[Members]
	ownerDays opt.Option[OwnerDays]
	reach     opt.Option[Reach]
}

// NewSignals is the signals of a chat; none is an unknown signal, and a zero shape or reach is a defect.
func NewSignals(chat opt.Option[ChatShape], members opt.Option[Members], ownerDays opt.Option[OwnerDays],
	reach opt.Option[Reach]) Signals {
	if chat == opt.Some(ChatShape{}) {
		defect.Raise("tonecard.NewSignals", "the zero ChatShape")
	}
	if reach == opt.Some(Reach{}) {
		defect.Raise("tonecard.NewSignals", "the zero Reach")
	}
	return Signals{chat: chat, members: members, ownerDays: ownerDays, reach: reach}
}

// DeriveSetting is the setting s describes, without a model. In order, the first rule that holds decides:
//
//  1. an announcement or broadcast chat is public and professional;
//  2. so is a chat or address outside the owner's organisation;
//  3. mail inside the organisation reads on as a direct chat, and mail of unknown reach is public and professional;
//  4. so is a chat of unknown shape;
//  5. a group or topic of unknown size, or of more than 10 members, is a large group;
//  6. a direct chat, internal mail or small group is familiar when the owner wrote in it on at least 3 of the last 30
//     days (5 where its reach is unknown), and a large group otherwise, unknown days included.
//
// A missing signal always moves to the more formal setting, never the casual one.
func DeriveSetting(s Signals) Setting {
	switch {
	case s.chat == opt.Some(ChatShapeAnnouncement()) || s.chat == opt.Some(ChatShapeBroadcast()):
		return SettingPublicProfessional()
	case s.reach == opt.Some(ReachExternal()):
		return SettingPublicProfessional()
	case s.chat == opt.Some(ChatShapeMail()) && s.reach.IsNone():
		return SettingPublicProfessional()
	case s.chat.IsNone():
		return SettingPublicProfessional()
	case (s.chat == opt.Some(ChatShapeGroup()) || s.chat == opt.Some(ChatShapeTopic())) && !s.small():
		return SettingLargeGroup()
	}
	if s.wroteOften() {
		return SettingFamiliar()
	}
	return SettingLargeGroup()
}

// small says whether the chat is known to have at most smallGroupMost members.
func (s Signals) small() bool {
	return opt.Fold(s.members, func(m Members) bool { return m.members <= smallGroupMost },
		func() bool { return false })
}

// wroteOften says whether the owner is known to have written in the chat on enough days to make it familiar: the bar
// is higher where the chat's reach is unknown.
func (s Signals) wroteOften() bool {
	need := familiarDays
	if s.reach.IsNone() {
		need = familiarDaysUnknownReach
	}
	return opt.Fold(s.ownerDays, func(d OwnerDays) bool { return d.ownerDays >= need }, func() bool { return false })
}
