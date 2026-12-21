package entrysources

import (
	"github.com/nwverse/persona/server/internal/assistant/spaceprofile/spaceprofileadapt"
	"github.com/nwverse/persona/server/internal/domainkit/fail"
)

// RecallFailure is every expected failure of the Manager recall port.
type RecallFailure interface {
	fail.Fail
	recallFail()
}

type wrappedRecallFailure struct{ fail.Fail }

func (wrappedRecallFailure) recallFail()                 {}
func (f wrappedRecallFailure) Accept(v fail.FailVisitor) { f.Fail.Accept(v) }

func invalidRecall(string) RecallFailure {
	return wrappedRecallFailure{spaceprofileadapt.RecallFailure()}
}
func unavailableRecall() RecallFailure {
	return wrappedRecallFailure{spaceprofileadapt.RecallFailure()}
}
