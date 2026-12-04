package privacy

import "github.com/nwverse/persona/server/internal/domainkit/defect"

// Source describes the space a text is leaving: whether that space is registered and whether its default categories
// already require outbound confirmation. The zero Source is invalid; NewSource never makes one, and Decide raises a
// defect on it.
type Source struct {
	trackKnown  TrackKnown
	confirmRule ConfirmRule
}

// NewSource is the source space described by known and defaultConfirm. A zero argument is a defect.
func NewSource(known TrackKnown, defaultConfirm ConfirmRule) Source {
	known.known("privacy.NewSource")
	defaultConfirm.known("privacy.NewSource")
	return Source{trackKnown: known, confirmRule: defaultConfirm}
}

// SourceVisitor is told the source space's registration state and default confirmation rule.
type SourceVisitor interface {
	VisitSource(TrackKnown, ConfirmRule)
}

// Accept tells v the source space's registration state and default confirmation rule; the zero Source is a defect.
func (s Source) Accept(v SourceVisitor) {
	s.known("privacy.Source.Accept")
	v.VisitSource(s.trackKnown, s.confirmRule)
}

func (s Source) known(where string) {
	var zero Source
	if s == zero {
		defect.Raise(where, "the zero Source")
	}
}

// Text describes the outbound text itself: whether tagging completed or timed out, and whether its own tags require
// outbound confirmation. The zero Text is invalid; NewText never makes one, and Decide raises a defect on it.
type Text struct {
	tagState    TagState
	confirmRule ConfirmRule
}

// NewText is the outbound text described by state and tagConfirm. A zero argument is a defect.
func NewText(state TagState, tagConfirm ConfirmRule) Text {
	state.known("privacy.NewText")
	tagConfirm.known("privacy.NewText")
	return Text{tagState: state, confirmRule: tagConfirm}
}

// TextVisitor is told the text's tagging state and confirmation rule.
type TextVisitor interface {
	VisitText(TagState, ConfirmRule)
}

// Accept tells v the text's tagging state and confirmation rule; the zero Text is a defect.
func (t Text) Accept(v TextVisitor) {
	t.known("privacy.Text.Accept")
	v.VisitText(t.tagState, t.confirmRule)
}

func (t Text) known(where string) {
	var zero Text
	if t == zero {
		defect.Raise(where, "the zero Text")
	}
}

// Decide decides whether text leaving source across boundary needs owner confirmation:
//   - an unknown source space always requires owner confirmation;
//   - a source space whose default categories require confirmation (such as health) confirms every hand-off,
//     including to its own custody descendants;
//   - when text tagging timed out, every registered space relies solely on its default categories (never falling back
//     to accumulated conversation history);
//   - otherwise, confirmation is required only when the text's own tags require confirmation and the destination
//     crosses outside the caller's custody boundary.
func Decide(text Text, source Source, boundary Boundary) Verdict {
	text.known("privacy.Decide")
	source.known("privacy.Decide")
	boundary.known("privacy.Decide")
	if source.trackKnown == TrackUnknown() {
		return VerdictConfirmOwner()
	}
	if source.confirmRule == ConfirmRequired() {
		return VerdictConfirmOwner()
	}
	if text.tagState == TagTimedOut() {
		return VerdictAllow()
	}
	if text.confirmRule == ConfirmRequired() && boundary == BoundaryOutside() {
		return VerdictConfirmOwner()
	}
	return VerdictAllow()
}
