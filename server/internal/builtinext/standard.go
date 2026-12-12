package builtinext

import (
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/moduleswitch"
)

type StandardExtension interface {
	Subcommand() string
	Package() (manifest []byte, locales map[string][]byte)
	Defaults() (enabled, allowBuiltinHandoff bool)
	entry() program
}

type standardExtension struct {
	command          string
	program          program
	manifest         []byte
	locales          map[string][]byte
	enabled, handoff bool
}

type StandardOption func(*standardExtension)

func NewStandardExtension(command, summary string, manifest []byte, run Program, options ...StandardOption) StandardExtension {
	desc := &standardExtension{command: command, program: program{run: run, summary: summary}, manifest: manifest, handoff: true}
	for _, apply := range options {
		apply(desc)
	}
	return desc
}

func WithModule(id string) StandardOption {
	return func(desc *standardExtension) { desc.program.module = id }
}

func WithLocales(locales map[string][]byte) StandardOption {
	return func(desc *standardExtension) { desc.locales = locales }
}

func EnabledByDefault() StandardOption {
	return func(desc *standardExtension) { desc.enabled = true }
}

func AllowBuiltinHandoff(allow bool) StandardOption {
	return func(desc *standardExtension) { desc.handoff = allow }
}

func (desc *standardExtension) Subcommand() string { return desc.command }
func (desc *standardExtension) entry() program     { return desc.program }
func (desc *standardExtension) Package() ([]byte, map[string][]byte) {
	return desc.manifest, desc.locales
}
func (desc *standardExtension) Defaults() (bool, bool) { return desc.enabled, desc.handoff }

var standards []StandardExtension

func RegisterStandard(desc StandardExtension) {
	name, entry := desc.Subcommand(), desc.entry()
	if strings.TrimSpace(name) == "" || entry.run == nil {
		panic("builtinext: a standard extension needs a subcommand and runner")
	}
	AddProgram(entry.module, name, entry.summary, entry.run)
	standards = append(standards, desc)
	if entry.module != "" {
		moduleswitch.Provided("builtinext.RegisterStandard", entry.module, func(switches moduleswitch.Set) bool {
			return slices.ContainsFunc(StandardExtensions(switches), func(active StandardExtension) bool {
				return active.Subcommand() == name
			})
		})
	}
}

func StandardExtensions(switches moduleswitch.Set) []StandardExtension {
	var active []StandardExtension
	for _, desc := range standards {
		if !ProgramOff(switches, desc.Subcommand()) {
			active = append(active, desc)
		}
	}
	return active
}
