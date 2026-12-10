package larkfamily

import "context"

// SessionStore is the assistant_always subset the two-scope decision needs.
type SessionStore interface {
	AlwaysAllowed(ctx context.Context, session string, keys []string) (bool, error)
	AllowAlways(ctx context.Context, session, tool string, keys []string) error
}

// FamilyStore is the global assistant_command_families subset.
type FamilyStore interface {
	CommandFamiliesAllowed(ctx context.Context, families []string) (bool, error)
	AllowCommandFamilies(ctx context.Context, tool string, families []string) error
}

// FamilyStoreOf asserts store implements FamilyStore (db.DB does). A store without the table yields nil, which callers
// treat as "no family scope".
func FamilyStoreOf(store any) FamilyStore {
	if fs, ok := store.(FamilyStore); ok {
		return fs
	}
	return nil
}
