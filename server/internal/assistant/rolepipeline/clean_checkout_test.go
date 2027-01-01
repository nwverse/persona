package rolepipeline

import (
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// cleanLook is a checkout that holds exactly the commit under review. The rules around a pass are tested on it; what a
// real checkout answers is in checkout_test.go.
func cleanLook(p *assistantwire.RolePipeline) *assistantwire.RolePipelineCheckout {
	return &assistantwire.RolePipelineCheckout{StageIndex: p.Current, Round: p.ReworkRounds + 1, Head: LastProducedHead(p)}
}

// decideClean is Decide with that reading at hand.
func decideClean(p *assistantwire.RolePipeline, in assistantwire.RolePipelineReceipt, now time.Time) (assistantwire.RolePipelineDecision, error) {
	if in.Checkout == nil && judgesCheckout(p) {
		in.Checkout = cleanLook(p)
	}
	return Decide(p, in, now)
}

// cleanCheckout answers git.status for a test's computer, and reports false for any other method.
func cleanCheckout(load func() (*assistantwire.RolePipeline, error), method string, out any) (error, bool) {
	if method != "git.status" {
		return nil, false
	}
	p, err := load()
	if err != nil {
		return err, true
	}
	return answerGitStatus(out, LastProducedHead(p)), true
}

// answerGitStatus is a computer's git.status of a checkout at head with nothing uncommitted.
func answerGitStatus(out any, head string) error {
	return json.Unmarshal([]byte(`{"is_repo":true,"root":"/code","head":{"hash":"`+head+`"},"files":[]}`), out)
}
