// Package door holds the key to task/work test-only state mutations. Only packages under task/work can name it, and
// of those only the worktest kit uses it.
//
//persona:layer library
package door

// Key opens the work state's white-box test mutators.
type Key struct{ key struct{} }
