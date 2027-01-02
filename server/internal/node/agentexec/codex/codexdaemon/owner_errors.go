package codexdaemon

import "errors"

var ErrNoOwner = errors.New("没有可共享的 app-server 运行入口") // i18n-ignore
// ErrMultipleOwners is returned by codexOwner when more than one ready app-server of the same Codex home
// has a thread loaded and the caller did not specify a manager-leased route (#12604).
var ErrMultipleOwners = errors.New("仅查看：多个 app-server 声称运行这个会话，不能确定发送目标") // i18n-ignore
