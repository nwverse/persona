package httpauth

import (
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/compat"
)

// SocketAccess holds the negotiated role, never a cached revocation verdict.
type SocketAccess struct{ role string }

func Socket(role string) SocketAccess                           { return SocketAccess{role} }
func (a SocketAccess) Full() bool                               { return a.role == RoleFull }
func (a SocketAccess) ReadOnly() bool                           { return a.role == RoleReadOnly }
func (a SocketAccess) Delta() bool                              { return a.List() && !a.ReadOnly() }
func (a SocketAccess) List() bool                               { return a.role != RoleScoped && a.role != RoleExtension }
func (a SocketAccess) HideSpaces(hidden func() bool) bool       { return a.role == RoleExtension && hidden() }
func (a SocketAccess) Notify() bool                             { return !a.ReadOnly() && a.role != RoleScoped }
func (a SocketAccess) RefreshLocale() bool                      { return a.Full() || a.ReadOnly() }
func (a SocketAccess) Wearing(cli bool) bool                    { return (a.Full() || a.role == "") && !cli }
func (a SocketAccess) UserSeen(cli bool, id string) bool        { return a.Full() && !cli && id != "" }
func (a SocketAccess) ExtensionTerminal(connection string) bool { return a.Full() && connection != "" }
func (a SocketAccess) Disabled(kind string, enabled func() bool) bool {
	return a.ReadOnly() && !ReadOnlyEnabled(kind, enabled)
}

func (a SocketAccess) Expired(kind string, until time.Time, enabled func() bool) bool {
	return a.ReadOnly() && (!ReadOnlyEnabled(kind, enabled) || until.IsZero() || !time.Now().Before(until))
}

func (a SocketAccess) CheckHello(connected bool) bool {
	return connected && !compat.ProtocolExemptRole(a.role)
}

// Accept is evaluated before recording activity. Some otherwise valid frames
// update presence even when the requested operation itself is refused.
func (a SocketAccess) Accept(command string, extension func(string) bool, rejectDisabled func() bool) bool {
	switch a.role {
	case RoleScoped:
		return ScopedSocketCommand(command)
	case RoleExtension:
		return extension(command)
	case RoleReadOnly:
		return !rejectDisabled() && ReadOnlySocketCommand(command)
	}
	return true
}

func (a SocketAccess) Dispatch(command string) bool {
	switch command {
	case "fs_watch", "register_phone", "tool_result":
		return a.Full()
	}
	return true
}

func (a SocketAccess) Subscribe(machine, sid string, public, visible func(string, string) bool) bool {
	switch a.role {
	case RoleScoped, RoleReadOnly:
		return public(machine, sid)
	case RoleExtension:
		return visible(machine, sid)
	}
	return true
}

func PersistPhone(device string) bool { return !strings.HasPrefix(device, "pair_") }

func (a SocketAccess) Apart(apart func() bool) bool { return a.role == RoleExtension && apart() }
func (a SocketAccess) Broadcast(typ string) bool    { return a.role != RoleScoped || typ == "sessions" }
