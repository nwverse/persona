package assistant

import "testing"

func TestAssistantRunnerGateEnvOnlyRewritesLocalBase(t *testing.T) {
	env := []string{"BASE=http://127.0.0.1:123/key", "OTHER=https://example.com", "PATH=/usr/bin"}
	got := RunnerGateEnv(env, "http://127.0.0.1:456", "127.0.0.1:123")
	if got[0] != "BASE=http://127.0.0.1:456/key" || got[1] != env[1] || got[2] != env[2] || env[0] != "BASE=http://127.0.0.1:123/key" {
		t.Fatal(got)
	}
}
