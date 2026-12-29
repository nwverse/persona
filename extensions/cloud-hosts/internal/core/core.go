// Package core is the cloud-hosts extension's name for cloudkit, the code every cloud_hosts provider shares
// (pluginkit/cloudkit). It moved there so that a provider can be an extension of its own; the adapters of this
// extension keep their imports, and every name here is the cloudkit one.
package core

import "github.com/nwverse/persona-extensions/pluginkit/cloudkit"

type (
	Error        = cloudkit.Error
	Action       = cloudkit.Action
	Adapter      = cloudkit.Adapter
	Consoler     = cloudkit.Consoler
	SecretHolder = cloudkit.SecretHolder
	Provider     = cloudkit.Provider
	Options      = cloudkit.Options
	Redactor     = cloudkit.Redactor
	NamedToken   = cloudkit.NamedToken
	HTTPOptions  = cloudkit.HTTPOptions
	Response     = cloudkit.Response
)

const (
	MaxInstances   = cloudkit.MaxInstances
	MaxSnapshots   = cloudkit.MaxSnapshots
	MaxResponse    = cloudkit.MaxResponse
	DefaultAccount = cloudkit.DefaultAccount
)

var (
	Errf             = cloudkit.Errf
	NotFound         = cloudkit.NotFound
	Unsupported      = cloudkit.Unsupported
	InvalidState     = cloudkit.InvalidState
	NotSignedIn      = cloudkit.NotSignedIn
	RateLimited      = cloudkit.RateLimited
	Capacity         = cloudkit.Capacity
	Refused          = cloudkit.Refused
	Failed           = cloudkit.Failed
	AsError          = cloudkit.AsError
	StatusError      = cloudkit.StatusError
	WithLocale       = cloudkit.WithLocale
	Locale           = cloudkit.Locale
	T                = cloudkit.T
	Offers           = cloudkit.Offers
	NewProvider      = cloudkit.NewProvider
	NewHTTPClient    = cloudkit.NewHTTPClient
	Do               = cloudkit.Do
	JoinURL          = cloudkit.JoinURL
	ConsoleBase      = cloudkit.ConsoleBase
	ValidPin         = cloudkit.ValidPin
	ParseNamedTokens = cloudkit.ParseNamedTokens
	ValidAccountName = cloudkit.ValidAccountName
	ParseINI         = cloudkit.ParseINI
	CleanList        = cloudkit.CleanList
	OneLine          = cloudkit.OneLine
	PlainIP          = cloudkit.PlainIP
	PlainIPs         = cloudkit.PlainIPs
	HTTPSURL         = cloudkit.HTTPSURL
)
