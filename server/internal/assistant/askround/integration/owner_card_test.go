package integration_test

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
)

const ownerCard = `{"why_owner":"priority","prior_decision":"none","new_context":"Tests passed","wait":false,"questions":[{"question":"Ship now?","recommend":"Ship","options":[{"label":"Ship"},{"label":"Wait"}]}]}`

func (e *askerEnv) cardError(name, args string) string {
	res := e.s.Tool(e.t.Context(), assistant.ToolCall{Name: name, MachineID: "server", SessionID: "c1x1x1", Arguments: json.RawMessage(args)})
	if !res.IsError {
		return ""
	}
	if len(res.Content) == 0 {
		return "missing error text"
	}
	return res.Content[0].Text
}

func TestOwnerCardLifecycle(t *testing.T) {
	e := newAskerEnv(t)
	if err := e.cardError("ask_user", strings.Replace(ownerCard, "Tests passed", "Ship NOW!", 1)); !strings.Contains(err, "new_context") {
		t.Fatal(err)
	}
	if err := e.cardError("ask_user", ownerCard); err != "" {
		t.Fatal(err)
	}
	ix := e.hub.nextCard(t)
	restarted := e.again()
	if err := restarted.cardError("ask_user", ownerCard); !strings.Contains(err, "pending") {
		t.Fatalf("restart: %q", err)
	}
	if err := e.cardError("ask_user_withdraw", `{"interaction_id":"`+ix.ID+`","reason":"Retry after correction"}`); err != "" {
		t.Fatal(err)
	}
	if err := e.cardError("ask_user", ownerCard); err != "" {
		t.Fatal(err)
	}
	next := e.hub.nextCard(t)
	if _, err := e.s.Action(t.Context(), assistant.Action{Op: "answer", InteractionID: next.ID, Answer: json.RawMessage(`{"answers":{"Ship now?":"Ship"}}`)}); err != nil {
		t.Fatal(err)
	}
	if err := e.cardError("ask_user", strings.Replace(ownerCard, "Tests passed", "TESTS passed!", 1)); !strings.Contains(err, "new_context") {
		t.Fatalf("cooldown: %q", err)
	}
	if err := e.cardError("ask_user", strings.Replace(ownerCard, "Tests passed", "Tests failed", 1)); err != "" {
		t.Fatal(err)
	}
}

func TestConcurrentOwnerCards(t *testing.T) {
	e := newAskerEnv(t)
	var wg sync.WaitGroup
	results := make(chan string, 4)
	for range cap(results) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results <- e.cardError("ask_user", ownerCard)
		}()
	}
	wg.Wait()
	close(results)
	admitted := 0
	for err := range results {
		if err == "" {
			admitted++
		} else if !strings.Contains(err, "pending") {
			t.Error(err)
		}
	}
	if admitted != 1 {
		t.Fatalf("admitted %d calls", admitted)
	}
}

func TestReviewRejectsRepeatedHeadline(t *testing.T) {
	e := newAskerEnv(t)
	err := e.cardError("task_review", `{"todo_id":"example","verdict":"needs_user","why_owner":"priority","prior_decision":"none","new_context":"Ship now!","reason":"Ship now?","recommend":"Ship","options":[{"label":"Ship","leads_to":"Release now"},{"label":"Wait","leads_to":"Delay release"}],"cost_of_waiting":"Delay release"}`)
	if !strings.Contains(err, "new_context") {
		t.Fatalf("review: %q", err)
	}
}

func TestOwnerCardPersonalResend(t *testing.T) {
	e := newAskerEnv(t)
	const login = `{"owner_action":"login","wait":false,"questions":[{"question":"Sign in to continue?"}]}`
	for range 2 {
		if err := e.cardError("ask_user", login); err != "" {
			t.Fatal(err)
		}
	}
}
