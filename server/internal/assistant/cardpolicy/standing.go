package cardpolicy

import (
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/proto"
)

// AppendRevokedStandingScope adds (machine, dir) to scopes if non-empty and not already present.
// Entries use "\n" between machine and cleaned directory because neither field allows newlines.
func AppendRevokedStandingScope(scopes []string, machine, dir string) ([]string, bool) {
	machine = strings.TrimSpace(machine)
	dir = strings.TrimSpace(dir)
	if machine == "" || dir == "" || strings.ContainsRune(machine, '\n') || strings.ContainsRune(dir, '\n') {
		return scopes, false
	}
	entry := machine + "\n" + path.Clean(dir)
	if slices.Contains(scopes, entry) {
		return scopes, false
	}
	return append(scopes, entry), true
}

// MatchesRevokedStanding reports whether dir on machine matches any revoked standing scope (failing closed on match errors).
func MatchesRevokedStanding(scopes []string, machine, dir string, scopeMatch func(machine, grantDir, targetDir string) (bool, error)) bool {
	if !path.IsAbs(dir) || strings.Contains(dir, "\\") {
		return false
	}
	clean := path.Clean(dir)
	for _, sc := range scopes {
		m, revDir, ok := strings.Cut(sc, "\n")
		if !ok || m != machine {
			continue
		}
		if match, err := scopeMatch(machine, revDir, clean); err != nil || match {
			return true
		}
	}
	return false
}

// ValidStandingDirectory reports whether dir is a specific absolute directory without wildcards.
func ValidStandingDirectory(dir string) bool {
	return path.IsAbs(dir) && dir == path.Clean(dir) && dir != "/" &&
		strings.Count(dir, "/") >= 2 && !strings.ContainsAny(dir, "*?[]{}\\\n\r\x00")
}

// CheckStandingGrantFields validates the machine/directory scope (when not a message grant) and the shared
// actions, conditions, quote and source fields of a standing authorization.
func CheckStandingGrantFields(isMessage bool, machineID, directory string, actions, conditions []string, quote, source string) error {
	if !isMessage {
		if machineID == "" || strings.TrimSpace(machineID) != machineID ||
			len(machineID) > 200 || strings.ContainsAny(machineID, "*?/\\\n\r\x00") {
			return errors.New("machine_id must name one computer")
		}
		if !ValidStandingDirectory(directory) || len(directory) > 2000 {
			return errors.New("directory must be a specific absolute directory without wildcards")
		}
	}
	if len(actions) == 0 || len(actions) > 7 {
		return errors.New("actions must contain one or more supported actions")
	}
	seen := map[string]bool{}
	for _, action := range actions {
		if !slices.Contains([]string{"merge", "push", "deploy-test", "deploy-production", "send", "delete", "spend"}, action) || seen[action] {
			return fmt.Errorf("unsupported or duplicate action %q", action)
		}
		seen[action] = true
	}
	if len(conditions) > 20 {
		return errors.New("at most 20 conditions are allowed")
	}
	for _, condition := range conditions {
		if strings.TrimSpace(condition) == "" || utf8.RuneCountInString(condition) > 1000 {
			return errors.New("conditions must contain 1–1000 characters")
		}
	}
	if strings.TrimSpace(quote) == "" || utf8.RuneCountInString(quote) > 4000 ||
		strings.TrimSpace(source) == "" || utf8.RuneCountInString(source) > 1000 {
		return errors.New("quote (1–4000 characters) and source (1–1000 characters) are required")
	}
	return nil
}

// StandingGrantDecisionClass folds one newly added or modified standing authorization into class.
func StandingGrantDecisionClass(class proto.DecisionClass, isMessage, reversible bool, actions []string) proto.DecisionClass {
	if isMessage {
		class = proto.HigherDecisionClass(class, proto.DecisionOutward)
	}
	if !reversible {
		class = proto.HigherDecisionClass(class, proto.DecisionIrreversible)
	}
	for _, act := range actions {
		if c := proto.ConnectorVerbDecisionClass(connector.WriteVerb(act)); c.Valid() {
			class = proto.HigherDecisionClass(class, c)
		} else if c := proto.ConnectorVerbDecisionClass(act); c.Valid() {
			class = proto.HigherDecisionClass(class, c)
		}
	}
	return class
}
