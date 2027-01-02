package readmodel

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
)

func TestPageOfRowsEncodeLikeTheRowsDidBeforeTheRawMessageChange(t *testing.T) {
	at := time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC)
	list := []ListedTodo{
		{Todo: todobook.Todo{ID: "todo_one", Title: "One", CreatedAt: at, UpdatedAt: at}},
		{Todo: todobook.Todo{ID: "todo_two", Title: "Two", CreatedAt: at.Add(time.Minute), UpdatedAt: at.Add(time.Minute)}},
	}
	raw := PageOf(list, TodoProjection{}, nil, len(list), nil, FieldsFull).Todos
	got, err := json.Marshal(struct {
		Todos []json.RawMessage `json:"todos"`
	}{Todos: raw})
	if err != nil {
		t.Fatal(err)
	}
	want, err := json.Marshal(struct {
		Todos []ListedTodo `json:"todos"`
	}{Todos: list})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("the raw-message page encodes %s, want the previous row-marshalled bytes %s", got, want)
	}
}
