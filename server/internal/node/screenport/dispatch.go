package screenport

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/rpc"
)

// ScreenMethod forwards a screen.* node method to the module's media service. With no media service (a build without
// the module, or the hub switched it off) it answers the unavailable error the node has always returned, so an old
// caller sees what it saw before.
func ScreenMethod(m Media, method string, ctx context.Context, params json.RawMessage) (any, error) {
	switch method {
	case "screen.dial":
		if m != nil {
			return m.Dial(ctx, params)
		}
		return nil, &rpc.Error{Code: "video_unavailable", Message: "no live-screen video helper on this node"}
	case "screen.phone":
		if m != nil {
			return m.Phone(ctx, params)
		}
		return nil, &rpc.Error{Code: "unavailable", Message: "phone screen needs a Mac"}
	case "screen.helper_install":
		if inst, ok := m.(HelperInstaller); ok {
			return inst.InstallHelper(ctx, params)
		}
		return nil, &rpc.Error{Code: "video_unavailable", Message: "no live-screen video helper on this node"}
	}
	return nil, &rpc.Error{Code: "unknown_method", Message: "unknown method " + method}
}
