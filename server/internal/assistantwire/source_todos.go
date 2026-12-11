package assistantwire

const RouteSourceTodo = "POST /api/v1/todos/from-source"

func init() { Routes = append(Routes, RouteSourceTodo) }

// SourceTodoRequest creates an ordinary personal to-do; the authenticated caller owns the source namespace.
type SourceTodoRequest struct {
	Source    string `json:"source"`
	SourceKey string `json:"source_key"`
	Title     string `json:"title"`
	Notes     string `json:"notes,omitempty"`
}

type SourceTodoReply struct {
	TodoID  string `json:"todo_id"`
	Created bool   `json:"created"`
}
