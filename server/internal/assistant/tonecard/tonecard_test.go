package tonecard_test

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/tonecard"
	"github.com/nwverse/persona/server/internal/domainkit/defect"
	"github.com/nwverse/persona/server/internal/domainkit/domaintest"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
)

// raises fails the test unless do raises the defect want ("<op>: <cause>").
func raises(t *testing.T, want string, do func()) {
	t.Helper()
	defer func() {
		t.Helper()
		r := recover()
		if d, ok := r.(defect.Defect); !ok || d.Error() != want {
			t.Errorf("raised %v, want the defect %q", r, want)
		}
	}()
	do()
}

func card(t *testing.T, id string) tonecard.CardID {
	t.Helper()
	return domaintest.Ok(t, tonecard.ParseCardID(id))
}

func channel(t *testing.T, raw string) tonecard.Channel {
	t.Helper()
	return domaintest.Ok(t, tonecard.ParseChannel(raw))
}

func conversation(t *testing.T, raw string) tonecard.Conversation {
	t.Helper()
	return domaintest.Ok(t, tonecard.ParseConversation(raw))
}

func contact(t *testing.T, raw string) tonecard.Contact {
	t.Helper()
	return domaintest.Ok(t, tonecard.ParseContact(raw))
}

// spec is a binding as a test writes it: the parts it names, and its card ("" is an explicit no card).
type spec struct {
	surface      opt.Option[tonecard.Surface]
	audience     opt.Option[tonecard.Audience]
	channel      string
	setting      opt.Option[tonecard.Setting]
	conversation string
	contact      string
	card         string
}

// bind is the binding s describes.
func bind(t *testing.T, s spec) tonecard.Binding {
	t.Helper()
	return domaintest.Ok(t, newBinding(t, s))
}

func newBinding(t *testing.T, s spec) outcome.Of[tonecard.Binding, tonecard.Fail] {
	t.Helper()
	ch := opt.None[tonecard.Channel]()
	if s.channel != "" {
		ch = opt.Some(channel(t, s.channel))
	}
	conv := opt.None[tonecard.Conversation]()
	if s.conversation != "" {
		conv = opt.Some(conversation(t, s.conversation))
	}
	who := opt.None[tonecard.Contact]()
	if s.contact != "" {
		who = opt.Some(contact(t, s.contact))
	}
	id := opt.None[tonecard.CardID]()
	if s.card != "" {
		id = opt.Some(card(t, s.card))
	}
	scope := domaintest.Ok(t, tonecard.NewScope(s.surface, s.audience, ch, s.setting))
	return tonecard.NewBinding(scope, conv, who, id)
}

// set is the bindings in order; a clash fails the test.
func set(t *testing.T, specs ...spec) tonecard.Bindings {
	t.Helper()
	bs := tonecard.NewBindings()
	for _, s := range specs {
		bs = domaintest.Ok(t, bs.With(bind(t, s)))
	}
	return bs
}

// resolved is the test's own visitor: what a resolution told it.
type resolved struct {
	level   tonecard.Level
	setting opt.Option[tonecard.Setting]
	card    opt.Option[tonecard.CardID]
}

func (r *resolved) VisitLevel(l tonecard.Level)     { r.level = l }
func (r *resolved) VisitSetting(s tonecard.Setting) { r.setting = opt.Some(s) }
func (r *resolved) VisitCard(c tonecard.CardID)     { r.card = opt.Some(c) }
func resolve(bs tonecard.Bindings, p tonecard.Place) (r resolved) {
	tonecard.Resolve(bs, p).Accept(&r)
	return r
}

var (
	mainChat     = opt.Some(tonecard.SurfaceMainChat())
	voice        = opt.Some(tonecard.SurfaceVoice())
	channelReply = opt.Some(tonecard.SurfaceChannelReply())
	owner        = opt.Some(tonecard.AudienceOwner())
	group        = opt.Some(tonecard.AudienceGroup())
	agent        = opt.Some(tonecard.AudienceAgent())
	familiar     = opt.Some(tonecard.SettingFamiliar())
	large        = opt.Some(tonecard.SettingLargeGroup())
	public       = opt.Some(tonecard.SettingPublicProfessional())
)

// groupPlace is a channel reply to a familiar group chat on lark, in one conversation, to one contact.
func groupPlace(t *testing.T) tonecard.Place {
	t.Helper()
	return tonecard.NewPlace(tonecard.SurfaceChannelReply(), group, opt.Some(channel(t, "lark"))).
		InSetting(tonecard.SettingFamiliar()).
		InConversation(conversation(t, "lark:chat-1")).
		WithContact(contact(t, "lark:person-1"))
}

func TestEachLevelBeatsTheNext(t *testing.T) {
	ladder := []spec{
		{conversation: "lark:chat-1", card: "c-conversation"},
		{contact: "lark:person-1", card: "c-contact"},
		{setting: familiar, card: "c-setting"},
		{channel: "lark", card: "c-channel"},
		{surface: channelReply, audience: group, card: "c-surface"},
		{audience: group, card: "c-audience"},
	}
	levels := []tonecard.Level{tonecard.LevelConversation(), tonecard.LevelContact(), tonecard.LevelSetting(),
		tonecard.LevelChannel(), tonecard.LevelSurface(), tonecard.LevelAudience()}
	for i := range ladder {
		// Least specific first, so the order of the set never decides.
		var specs []spec
		for j := len(ladder) - 1; j >= i; j-- {
			specs = append(specs, ladder[j])
		}
		got := resolve(set(t, specs...), groupPlace(t))
		want := resolved{level: levels[i], setting: familiar, card: opt.Some(card(t, ladder[i].card))}
		if got != want {
			t.Errorf("from level %d: got %+v, want %+v", i, got, want)
		}
	}
}

func TestAnExplicitNoCardStopsLowerLevels(t *testing.T) {
	bs := set(t, spec{audience: group, card: "c-audience"}, spec{channel: "lark", card: "c-channel"},
		spec{conversation: "lark:chat-1"})
	got := resolve(bs, groupPlace(t))
	if want := (resolved{level: tonecard.LevelConversation(), setting: familiar}); got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestNoBindingIsNoCard(t *testing.T) {
	got := resolve(tonecard.NewBindings(), groupPlace(t))
	if want := (resolved{level: tonecard.LevelNone(), setting: familiar}); got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
	bs := set(t, spec{surface: voice, card: "c-voice"}, spec{channel: "mail", card: "c-mail"},
		spec{conversation: "lark:chat-2", card: "c-other"})
	if got := resolve(bs, groupPlace(t)); got.level != tonecard.LevelNone() || !got.card.IsNone() {
		t.Errorf("bindings for other places resolved %+v", got)
	}
}

func TestEveryNamedPartMustMatch(t *testing.T) {
	bs := set(t, spec{surface: mainChat, audience: owner, card: "c-owner"})
	ownerPlace := tonecard.NewPlace(tonecard.SurfaceMainChat(), owner, opt.None[tonecard.Channel]())
	if got := resolve(bs, ownerPlace); got.card != opt.Some(card(t, "c-owner")) || !got.setting.IsNone() {
		t.Errorf("owner place resolved %+v", got)
	}
	noAudience := tonecard.NewPlace(tonecard.SurfaceMainChat(), opt.None[tonecard.Audience](), opt.None[tonecard.Channel]())
	if got := resolve(bs, noAudience); got.level != tonecard.LevelNone() {
		t.Errorf("a place with no audience matched an audience binding: %+v", got)
	}
}

func TestOwnerAndAgentPlacesHaveNoSetting(t *testing.T) {
	bs := set(t, spec{setting: familiar, card: "c-casual"})
	for _, a := range []opt.Option[tonecard.Audience]{owner, agent} {
		p := tonecard.NewPlace(tonecard.SurfaceMainChat(), a, opt.None[tonecard.Channel]()).
			InSetting(tonecard.SettingFamiliar()).
			WithSignals(tonecard.NewSignals(opt.Some(tonecard.ChatShapeDirect()), opt.None[tonecard.Members](),
				opt.None[tonecard.OwnerDays](), opt.Some(tonecard.ReachInternal())))
		if got := resolve(bs, p); got != (resolved{level: tonecard.LevelNone()}) {
			t.Errorf("audience %v: got %+v, want no setting and no card", a, got)
		}
	}
}

func TestAGivenSettingBeatsSignals(t *testing.T) {
	signals := tonecard.NewSignals(opt.Some(tonecard.ChatShapeAnnouncement()), opt.None[tonecard.Members](),
		opt.None[tonecard.OwnerDays](), opt.None[tonecard.Reach]())
	p := tonecard.NewPlace(tonecard.SurfaceInboxDraft(), opt.Some(tonecard.AudienceContact()), opt.None[tonecard.Channel]())
	if got := resolve(tonecard.NewBindings(), p.WithSignals(signals)); got.setting != public {
		t.Errorf("derived %+v, want public_professional", got.setting)
	}
	if got := resolve(tonecard.NewBindings(), p.InSetting(tonecard.SettingFamiliar()).WithSignals(signals)); got.setting != familiar {
		t.Errorf("given familiar resolved %+v", got.setting)
	}
}

func TestSameLevelOverlapsConflict(t *testing.T) {
	pairs := []struct {
		name string
		p    [2]spec
	}{
		{"conversation", [2]spec{{conversation: "app:s1", card: "a"}, {conversation: "app:s1", surface: mainChat, card: "b"}}},
		{"contact", [2]spec{{contact: "lark:p1", card: "a"}, {contact: "lark:p1", channel: "lark", card: "b"}}},
		{"setting", [2]spec{{setting: large, card: "a"}, {setting: large, audience: group}}},
		{"channel", [2]spec{{channel: "lark", card: "a"}, {channel: "lark", surface: channelReply, card: "b"}}},
		{"surface", [2]spec{{surface: mainChat, card: "a"}, {surface: mainChat, audience: owner, card: "b"}}},
		{"audience", [2]spec{{audience: owner, card: "a"}, {audience: owner, card: "b"}}},
		{"open parts", [2]spec{{surface: mainChat, channel: "app", card: "a"}, {audience: owner, channel: "app", card: "b"}}},
	}
	for _, c := range pairs {
		name, p := c.name, c.p
		first := set(t, p[0])
		got := domaintest.Fails(t, first.With(bind(t, p[1])))
		if want := "conflict tonecard.bindings.clash"; got != want {
			t.Errorf("%s: got %q, want %q", name, got, want)
		}
		if !bind(t, p[0]).Clashes(bind(t, p[1])) {
			t.Errorf("%s: Clashes is false", name)
		}
	}
}

func TestDistinctValuesAndLevelsNeverConflict(t *testing.T) {
	set(t,
		spec{conversation: "app:s1", card: "a"}, spec{conversation: "app:s2", card: "a"},
		spec{contact: "lark:p1", card: "a"}, spec{contact: "lark:p2", card: "a"},
		spec{setting: familiar, card: "a"}, spec{setting: large, card: "a"}, spec{setting: public, card: "a"},
		spec{channel: "lark", card: "a"}, spec{channel: "mail", card: "a"},
		spec{surface: mainChat, card: "a"}, spec{surface: voice, card: "a"},
		spec{audience: owner, card: "a"}, spec{audience: agent},
	)
	// The same parts at another level never clash: an audience binding and a surface binding for that audience.
	set(t, spec{audience: owner, card: "a"}, spec{surface: mainChat, audience: owner, card: "b"})
}

func TestNewBindingRefusesWhatCannotBind(t *testing.T) {
	cases := []struct {
		name string
		s    spec
		want string
	}{
		{"names nothing", spec{card: "a"}, "invalid tonecard.binding.empty binding"},
		{"two targets", spec{conversation: "app:s1", contact: "lark:p1", card: "a"}, "invalid tonecard.binding.two_targets target"},
		{"setting for the owner", spec{setting: familiar, audience: owner, card: "a"}, "invalid tonecard.binding.setting_without_people setting"},
		{"setting for an Agent", spec{setting: familiar, audience: agent}, "invalid tonecard.binding.setting_without_people setting"},
	}
	for _, c := range cases {
		if got := domaintest.Fails(t, newBinding(t, c.s)); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
	var unknown tonecard.Surface
	got := domaintest.Fails(t, tonecard.NewScope(opt.Some(unknown), opt.None[tonecard.Audience](),
		opt.None[tonecard.Channel](), opt.None[tonecard.Setting]()))
	if want := "invalid tonecard.scope.unknown_surface surface"; got != want {
		t.Errorf("unknown surface: got %q, want %q", got, want)
	}
}

func TestParseRefusesBadReferences(t *testing.T) {
	for _, raw := range []string{"", "Lark", "a b", "lark/chat", strings.Repeat("x", 65)} {
		if got, want := domaintest.Fails(t, tonecard.ParseChannel(raw)), "invalid tonecard.channel.bad channel"; got != want {
			t.Errorf("ParseChannel(%q) = %q, want %q", raw, got, want)
		}
	}
	if got := domaintest.Fails(t, tonecard.ParseConversation("a\nb")); got != "invalid tonecard.conversation.control conversation" {
		t.Errorf("control character: %q", got)
	}
	if got := domaintest.Fails(t, tonecard.ParseContact(strings.Repeat("x", 257))); got != "invalid tonecard.contact.long contact" {
		t.Errorf("long contact: %q", got)
	}
	if got := domaintest.Fails(t, tonecard.ParseCardID(" ")); got != "invalid tonecard.card.empty card" {
		t.Errorf("blank card: %q", got)
	}
}

// signals is a test's shorthand for a chat's signals; a negative count is unknown.
func signals(t *testing.T, chat opt.Option[tonecard.ChatShape], members, days int, reach opt.Option[tonecard.Reach]) tonecard.Signals {
	t.Helper()
	m := opt.None[tonecard.Members]()
	if members >= 0 {
		m = opt.Some(domaintest.Ok(t, tonecard.ParseMembers(members)))
	}
	d := opt.None[tonecard.OwnerDays]()
	if days >= 0 {
		d = opt.Some(domaintest.Ok(t, tonecard.ParseOwnerDays(days)))
	}
	return tonecard.NewSignals(chat, m, d, reach)
}

func TestDeriveSettingEdges(t *testing.T) {
	const unknown = -1
	var (
		direct   = opt.Some(tonecard.ChatShapeDirect())
		grp      = opt.Some(tonecard.ChatShapeGroup())
		topic    = opt.Some(tonecard.ChatShapeTopic())
		announce = opt.Some(tonecard.ChatShapeAnnouncement())
		bcast    = opt.Some(tonecard.ChatShapeBroadcast())
		mail     = opt.Some(tonecard.ChatShapeMail())
		noChat   = opt.None[tonecard.ChatShape]()
		internal = opt.Some(tonecard.ReachInternal())
		external = opt.Some(tonecard.ReachExternal())
		noReach  = opt.None[tonecard.Reach]()
	)
	cases := []struct {
		name    string
		chat    opt.Option[tonecard.ChatShape]
		members int
		days    int
		reach   opt.Option[tonecard.Reach]
		want    opt.Option[tonecard.Setting]
	}{
		{"announcement", announce, 3, 30, internal, public},
		{"broadcast", bcast, 3, 30, internal, public},
		{"external direct chat", direct, 2, 30, external, public},
		{"external small group", grp, 3, 30, external, public},
		{"internal mail, often", mail, unknown, 3, internal, familiar},
		{"internal mail, rarely", mail, unknown, 2, internal, large},
		{"mail of unknown reach", mail, unknown, 30, noReach, public},
		{"external mail", mail, unknown, 30, external, public},
		{"unknown chat", noChat, 2, 30, internal, public},
		{"group of 10", grp, 10, 30, internal, familiar},
		{"group of 11", grp, 11, 30, internal, large},
		{"topic of 11", topic, 11, 30, internal, large},
		{"group of unknown size", grp, unknown, 30, internal, large},
		{"direct, 3 days", direct, 2, 3, internal, familiar},
		{"direct, 2 days", direct, 2, 2, internal, large},
		{"direct, unknown days", direct, 2, unknown, internal, large},
		{"direct, unknown reach, 5 days", direct, 2, 5, noReach, familiar},
		{"direct, unknown reach, 4 days", direct, 2, 4, noReach, large},
		{"small group, unknown reach, 5 days", grp, 4, 5, noReach, familiar},
		{"small group, unknown reach, 4 days", grp, 4, 4, noReach, large},
		{"nothing known", noChat, unknown, unknown, noReach, public},
	}
	for _, c := range cases {
		got := opt.Some(tonecard.DeriveSetting(signals(t, c.chat, c.members, c.days, c.reach)))
		if got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
	var zero tonecard.Signals
	if got := tonecard.DeriveSetting(zero); got != tonecard.SettingPublicProfessional() {
		t.Errorf("the zero Signals derived %v", got)
	}
}

func TestAMissingSignalNeverMakesASettingMoreCasual(t *testing.T) {
	rank := func(s tonecard.Setting) int {
		switch s {
		case tonecard.SettingFamiliar():
			return 0
		case tonecard.SettingLargeGroup():
			return 1
		}
		return 2
	}
	// A missing signal is compared with the same signal at its most casual value: a direct chat, an internal reach,
	// two members and a line from the owner on every day. External reach is more formal than an unknown one.
	direct, internal := opt.Some(tonecard.ChatShapeDirect()), opt.Some(tonecard.ReachInternal())
	chats := []opt.Option[tonecard.ChatShape]{direct, opt.Some(tonecard.ChatShapeGroup()),
		opt.Some(tonecard.ChatShapeTopic()), opt.Some(tonecard.ChatShapeMail()), opt.Some(tonecard.ChatShapeAnnouncement())}
	reaches := []opt.Option[tonecard.Reach]{internal, opt.Some(tonecard.ReachExternal()), opt.None[tonecard.Reach]()}
	for _, chat := range chats {
		for _, reach := range reaches {
			for _, members := range []int{2, 10, 11} {
				for _, days := range []int{0, 2, 3, 4, 5, 30} {
					pairs := [][2]tonecard.Signals{
						{signals(t, direct, members, days, reach), signals(t, opt.None[tonecard.ChatShape](), members, days, reach)},
						{signals(t, chat, 2, days, reach), signals(t, chat, -1, days, reach)},
						{signals(t, chat, members, 30, reach), signals(t, chat, members, -1, reach)},
						{signals(t, chat, members, days, internal), signals(t, chat, members, days, opt.None[tonecard.Reach]())},
					}
					for i, p := range pairs {
						known, missing := rank(tonecard.DeriveSetting(p[0])), rank(tonecard.DeriveSetting(p[1]))
						if missing < known {
							t.Errorf("chat %v reach %v members %d days %d: dropping signal %d went from %d to %d",
								chat, reach, members, days, i, known, missing)
						}
					}
				}
			}
		}
	}
}

// listed is the test's own visitor over a set: each binding's card and setting or audience.
type listed struct{ rows []row }

type row struct {
	audience opt.Option[tonecard.Audience]
	setting  opt.Option[tonecard.Setting]
	card     opt.Option[tonecard.CardID]
}

func (l *listed) VisitBinding(b tonecard.Binding) {
	var r rowParts
	b.Accept(&r)
	l.rows = append(l.rows, r.row)
}

type rowParts struct{ row row }

func (r *rowParts) VisitSurface(tonecard.Surface)           {}
func (r *rowParts) VisitAudience(a tonecard.Audience)       { r.row.audience = opt.Some(a) }
func (r *rowParts) VisitChannel(tonecard.Channel)           {}
func (r *rowParts) VisitSetting(s tonecard.Setting)         { r.row.setting = opt.Some(s) }
func (r *rowParts) VisitConversation(tonecard.Conversation) {}
func (r *rowParts) VisitContact(tonecard.Contact)           {}
func (r *rowParts) VisitCard(c tonecard.CardID)             { r.row.card = opt.Some(c) }

func TestDefaultsForEachUse(t *testing.T) {
	agents := row{audience: agent}
	a := card(t, "c-a")
	cases := []struct {
		name string
		use  tonecard.DefaultUse
		want []row
	}{
		{"owner", tonecard.DefaultUseOwner(), []row{agents, {audience: owner, card: opt.Some(a)}}},
		{"outward", tonecard.DefaultUseOutward(), []row{agents, {setting: familiar, card: opt.Some(a)}, {setting: large, card: opt.Some(a)}, {setting: public, card: opt.Some(a)}}},
		{"casual", tonecard.DefaultUseOutwardCasual(), []row{agents, {setting: familiar, card: opt.Some(a)}}},
		{"formal", tonecard.DefaultUseOutwardFormal(), []row{agents, {setting: large, card: opt.Some(a)}, {setting: public, card: opt.Some(a)}}},
	}
	for _, c := range cases {
		name := c.name
		var got listed
		domaintest.Ok(t, tonecard.NewDefaults().WithDefault(c.use, a)).Accept(&got)
		if len(got.rows) != len(c.want) {
			t.Fatalf("%s: got %+v, want %+v", name, got.rows, c.want)
		}
		for i := range c.want {
			if got.rows[i] != c.want[i] {
				t.Errorf("%s row %d: got %+v, want %+v", name, i, got.rows[i], c.want[i])
			}
		}
	}
}

func TestDefaultsOfCasualAndFormalCardsSplitTheSettings(t *testing.T) {
	bs := domaintest.Ok(t, tonecard.NewDefaults().WithDefault(tonecard.DefaultUseOutwardCasual(), card(t, "casual")))
	bs = domaintest.Ok(t, bs.WithDefault(tonecard.DefaultUseOutwardFormal(), card(t, "formal")))
	bs = domaintest.Ok(t, bs.WithDefault(tonecard.DefaultUseOwner(), card(t, "mine")))
	draft := func(s tonecard.Signals) resolved {
		p := tonecard.NewPlace(tonecard.SurfaceInboxDraft(), opt.Some(tonecard.AudienceContact()), opt.None[tonecard.Channel]())
		return resolve(bs, p.WithSignals(s))
	}
	often := signals(t, opt.Some(tonecard.ChatShapeDirect()), 2, 10, opt.Some(tonecard.ReachInternal()))
	if got := draft(often); got.card != opt.Some(card(t, "casual")) || got.level != tonecard.LevelSetting() {
		t.Errorf("familiar chat resolved %+v", got)
	}
	if got := draft(signals(t, opt.Some(tonecard.ChatShapeGroup()), 40, 10, opt.Some(tonecard.ReachInternal()))); got.card != opt.Some(card(t, "formal")) {
		t.Errorf("large group resolved %+v", got)
	}
	if got := draft(tonecard.NewSignals(opt.None[tonecard.ChatShape](), opt.None[tonecard.Members](), opt.None[tonecard.OwnerDays](), opt.None[tonecard.Reach]())); got.card != opt.Some(card(t, "formal")) {
		t.Errorf("unknown chat resolved %+v", got)
	}
	toAgent := tonecard.NewPlace(tonecard.SurfaceMainChat(), agent, opt.None[tonecard.Channel]())
	if got := resolve(bs, toAgent); got != (resolved{level: tonecard.LevelAudience()}) {
		t.Errorf("an Agent place resolved %+v, want the explicit no card", got)
	}
	toOwner := tonecard.NewPlace(tonecard.SurfaceMainChat(), owner, opt.None[tonecard.Channel]())
	if got := resolve(bs, toOwner); got.card != opt.Some(card(t, "mine")) {
		t.Errorf("the owner's place resolved %+v", got)
	}
}

func TestTwoCardsClaimingOneDefaultConflict(t *testing.T) {
	bs := domaintest.Ok(t, tonecard.NewDefaults().WithDefault(tonecard.DefaultUseOutward(), card(t, "a")))
	if got := domaintest.Fails(t, bs.WithDefault(tonecard.DefaultUseOutwardFormal(), card(t, "b"))); got != "conflict tonecard.bindings.clash" {
		t.Errorf("got %q", got)
	}
	bs = domaintest.Ok(t, tonecard.NewDefaults().WithDefault(tonecard.DefaultUseOwner(), card(t, "a")))
	if got := domaintest.Fails(t, bs.WithDefault(tonecard.DefaultUseOwner(), card(t, "b"))); got != "conflict tonecard.bindings.clash" {
		t.Errorf("got %q", got)
	}
}

func TestSpeakerIsFixedBySurface(t *testing.T) {
	toOwner := []tonecard.Surface{tonecard.SurfaceMainChat(), tonecard.SurfaceBriefing(), tonecard.SurfaceVoice(),
		tonecard.SurfacePush()}
	asOwner := []tonecard.Surface{tonecard.SurfaceInboxDraft(), tonecard.SurfaceToneAdapt(), tonecard.SurfaceChannelReply()}
	for i, s := range toOwner {
		if s.SpeaksAsOwner() {
			t.Errorf("owner-facing surface %d speaks as the owner", i)
		}
	}
	for i, s := range asOwner {
		if !s.SpeaksAsOwner() {
			t.Errorf("as-owner surface %d does not speak as the owner", i)
		}
	}
}

func TestZeroValuesAreDefects(t *testing.T) {
	var place tonecard.Place
	raises(t, "tonecard.Resolve: the zero Place", func() { tonecard.Resolve(tonecard.NewBindings(), place) })
	var b tonecard.Binding
	raises(t, "tonecard.Bindings.With: the zero Binding", func() { _ = tonecard.NewBindings().With(b) })
	var s tonecard.Surface
	raises(t, "tonecard.NewPlace: the zero Surface", func() {
		tonecard.NewPlace(s, opt.None[tonecard.Audience](), opt.None[tonecard.Channel]())
	})
	var r tonecard.Resolution
	raises(t, "tonecard.Resolution.Accept: the zero Resolution", func() { r.Accept(nil) })
	var l tonecard.Level
	raises(t, "tonecard.Level.Accept: the zero Level", func() { l.Accept(nil) })
	var u tonecard.DefaultUse
	raises(t, "tonecard.Bindings.WithDefault: the zero DefaultUse", func() {
		_ = tonecard.NewBindings().WithDefault(u, card(t, "a"))
	})
}
