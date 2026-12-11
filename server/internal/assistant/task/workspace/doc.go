// Package workspace is the Task Workspace's board projection (docs/assistant/todos.md "Board read contract"; the
// task-workspace module of #19908): the To-dos board's status groups with goal folding, its direction groups, sidebar
// tree and counts, its project groups, a to-do's effective direction, and the projected-view predicates they share.
// It reads the listed to-dos through Row and DirectionRow, which the root package's listed rows answer
// (todo_board_rows.go), and holds no state. It moved out of the root package (docs/server/architecture.md "The
// assistant root package"; step 2 of the plan on #19908).
//
//persona:layer application
package workspace
