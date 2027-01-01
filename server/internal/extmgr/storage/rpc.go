package storage

import (
	"context"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/rpc"
)

// CallError converts a storage failure to the public extension RPC error.
func CallError(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	code, key, _ := Classify(err)
	return &rpc.Error{Code: code, Message: i18n.T(i18n.From(ctx), "extension-storage."+key)}
}
