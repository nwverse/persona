package modelswitch

import "testing"

func TestSameCacheWarmExecution(t *testing.T) {
	base := Execution{
		Model:                   "example-model",
		Effort:                  "high",
		Fingerprint:             "fp-1",
		IsMain:                  true,
		Interactive:             true,
		Visitor:                 false,
		SupervisionInstructions: "policy",
		StyleInstructions:       "card",
		StyleResolved:           true,
		SystemPrompt:            "router prompt",
		SystemPromptResolved:    true,
		SessionProfile:          "router",
		Origin:                  "user",
	}

	t.Run("identical effective execution", func(t *testing.T) {
		if !SameCacheWarmExecution(base, base) {
			t.Fatal("identical executions differ")
		}
	})

	for _, tc := range []struct {
		name   string
		mutate func(*Execution)
	}{
		{"model", func(e *Execution) { e.Model = "other-model" }},
		{"effort", func(e *Execution) { e.Effort = "low" }},
		{"model fingerprint", func(e *Execution) { e.Fingerprint = "fp-2" }},
		{"main flag", func(e *Execution) { e.IsMain = false }},
		{"interactive flag", func(e *Execution) { e.Interactive = false }},
		{"visitor flag", func(e *Execution) { e.Visitor = true }},
		{"supervision policy", func(e *Execution) { e.SupervisionInstructions = "policy revised" }},
		{"session profile", func(e *Execution) { e.SessionProfile = "" }},
		{"inbox origin class", func(e *Execution) { e.Origin = originInbox }},
		{"style card", func(e *Execution) { e.StyleInstructions = "new card" }},
		{"system prompt", func(e *Execution) { e.SystemPrompt = "new prompt" }},
	} {
		t.Run(tc.name+" invalidates", func(t *testing.T) {
			current := base
			tc.mutate(&current)
			if SameCacheWarmExecution(current, base) {
				t.Fatalf("changed %s was treated as the same warm identity", tc.name)
			}
		})
	}

	t.Run("ordinary origin aliases share the tool policy class", func(t *testing.T) {
		current := base
		current.Origin = ""
		stored := base
		stored.Origin = "user"
		if !SameCacheWarmExecution(current, stored) {
			t.Fatal("ordinary origin aliases invalidated the prefix")
		}
	})

	t.Run("unattested optional layers are skipped", func(t *testing.T) {
		current := base
		current.StyleResolved = false
		current.StyleInstructions = ""
		current.SystemPromptResolved = false
		current.SystemPrompt = ""
		stored := base
		if !SameCacheWarmExecution(current, stored) {
			t.Fatal("a layer the decision did not attest invalidated the prefix")
		}
	})

	t.Run("dynamic and non-proxy fields are ignored", func(t *testing.T) {
		current := base
		current.CacheKeepalive = nil
		current.FollowsSetting = true
		current.MainCompactWindow = 30
		current.IsLeader = true
		current.Source.Role = "leader"
		stored := base
		if !SameCacheWarmExecution(current, stored) {
			t.Fatal("dynamic or process-state fields invalidated the warm identity")
		}
	})

	t.Run("comparison is symmetric for stable values", func(t *testing.T) {
		current := base
		current.Origin = ""
		if SameCacheWarmExecution(current, base) != SameCacheWarmExecution(base, current) {
			t.Fatal("origin normalization must give the same result in both directions")
		}
	})
}
