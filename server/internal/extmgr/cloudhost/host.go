package cloudhost

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// messages is the prefix of the cloud routes' messages (hub-extension_cloud.json).
const messages = "hub-extension_cloud."

// The codes of a lifecycle route's CloudError.
const (
	CodeBadRequest         = "bad_request"
	CodeNotFound           = "not_found"
	CodeConfirmFirst       = "confirmation_required"
	CodeAcknowledge        = "acknowledgement_required"
	CodeUnsupported        = "unsupported"
	CodeRefused            = "refused"
	CodeDeadline           = "deadline"
	CodeCostChanged        = "cost_changed"
	CodeCostNotAccepted    = "cost_not_accepted"
	CodeOfferBlocked       = "offer_blocked"
	CodeUnsavedNotAccepted = "unsaved_not_accepted"
	CodeChanged            = "changed"
)

// Provider is one enabled cloud_hosts contribution: its extension, its id, what the apps call it and its vendor.
type Provider struct {
	extension string
	id        wire.CloudProviderID
	name      string
	vendor    string
}

// ProviderOf is the provider id of extension, called name, of vendor.
func ProviderOf(extension string, id wire.CloudProviderID, name, vendor string) Provider {
	return Provider{extension: extension, id: id, name: name, vendor: vendor}
}

// Extension is the provider's extension id.
func (p Provider) Extension() string { return p.extension }

// ID is the provider's contribution id.
func (p Provider) ID() wire.CloudProviderID { return p.id }

// Failure is why a lifecycle request did not go through: the route's status and CloudError code, the message to
// localize, and what CloudError carries besides.
type Failure struct {
	status  int
	code    string
	err     error
	detail  string
	safety  wire.CloudSafety
	missing bool
}

// Failed is a failure as the manager's own cloud calls report one. missing says the provider's program has no such
// method: for an optional call that is no failure but the absence of the capability.
func Failed(status int, code string, err error, detail string, missing bool) *Failure {
	return &Failure{status: status, code: code, err: err, detail: detail, missing: missing}
}

// fail is a failure of this package: the message key of hub-extension_cloud.json with its arguments.
func fail(status int, code, key string, args ...i18n.Args) *Failure {
	return &Failure{status: status, code: code, err: i18n.Err(messages+key, args...)}
}

// Code is the failure's CloudError code.
func (f *Failure) Code() string { return f.code }

// Text is the failure for the assistant's model: its code, the message in lang, and what else it says.
func (f *Failure) Text(lang i18n.Lang) string {
	text := f.code + ": " + i18n.Localize(f.err, lang)
	if f.detail != "" {
		text += " (" + f.detail + ")"
	}
	if f.safety != "" {
		text += " [safety " + string(f.safety) + "]"
	}
	return text
}

// write answers f as wire.CloudError, the error in lang.
func (f *Failure) write(w http.ResponseWriter, lang i18n.Lang) {
	body := map[string]any{"error": i18n.Localize(f.err, lang), "code": f.code}
	if f.safety != "" {
		body["safety"] = string(f.safety)
	}
	if f.detail != "" {
		body["detail"] = f.detail
	}
	apierr.WriteBody(w, f.status, body)
}

// Host is what the lifecycle asks of the extension manager. The manager keeps what only it can do: finding a
// provider's program and calling it within a bound, the bindings, the audit, the approval card and who is asking.
type Host interface {
	// Providers are the providers that are installed and switched on.
	Providers() []Provider
	// Call asks p's program for method within timeout and reads its answer into out after holding it to def. A
	// failure with Missing set says the program has no such method.
	Call(ctx context.Context, p Provider, timeout time.Duration, method string, params any, def string, out any) *Failure
	// View is inst of p as the apps get it: re-checked, with its actions and the computer bound to it.
	View(ctx context.Context, p Provider, inst wire.CloudInstance) wire.CloudHost
	// Bound is the instance the computer named machine (its id or name) is bound to.
	Bound(ctx context.Context, machine string) (wire.CloudHostRef, *Failure)
	// Audit records a write that passed its gate, whatever its outcome.
	Audit(ctx context.Context, event, actor string, p Provider, machine wire.CloudMachineID, instance wire.CloudInstanceID, action string, safety wire.CloudSafety, outcome string)
	// Forget stops the start-and-reconnect of a computer whose instance was deleted.
	Forget(machine wire.CloudMachineID)
	// Approve puts a card of the cloud action tool on the owner's phone and waits: allowed, or what to answer the
	// model when it was not.
	Approve(ctx context.Context, session string, machine wire.CloudMachineID, summary string, input json.RawMessage, class proto.DecisionClass) (bool, proto.ToolResult)
	// MachineName is what people call a computer.
	MachineName(machine wire.CloudMachineID) string
	// UserLang is the owner's language, for a card.
	UserLang() i18n.Lang
	// Request is who asks r and in which language.
	Request(r *http.Request) (lang i18n.Lang, actor string)
}
