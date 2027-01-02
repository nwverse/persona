package source

import (
	"encoding/json"

	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
)

// ExternalTriageRequest renders the model request that chooses where external work belongs. The root performs the
// model call with the returned budget; keeping the request here keeps the routing wording and input shape with the
// routing rules.
func ExternalTriageRequest(answerLanguage string, input w.ExternalTriageInput) (system, payload string, maxTokens int, err error) {
	raw, err := json.Marshal(input)
	if err != nil {
		return "", "", 0, err
	}
	return prompts.RenderExternalInboxTriage(answerLanguage), string(raw), 400 + len(input.Summaries)*250, nil
}
