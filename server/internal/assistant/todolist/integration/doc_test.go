// Package integration holds the to-do list cache tests that run the whole assistant on Postgres: GET /api/v1/tasks at
// production scale, its conditional reads and the list caches behind it (#53238). They live here, not in todolist or the
// assistant root, so building todolist's own tests does not compile the assistant package, and the root only shrinks.
//
//persona:layer testkit
package integration
