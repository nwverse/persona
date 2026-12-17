package spacedocadapt

import (
	"crypto/sha256"
	"encoding/hex"

	"github.com/nwverse/persona/server/internal/domainkit/fail"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
	"github.com/nwverse/persona/server/internal/spacedoc"
)

func Digest(s string) string { sum := sha256.Sum256([]byte(s)); return hex.EncodeToString(sum[:]) }
func State(s string) string  { return spacedoc.ParseStateBlock(s).Wire() }
func Valid(s string) bool    { return spacedoc.ParseText(s).Valid() }
func SameManaged(a, b string) bool {
	return spacedoc.ExtractManagedParts(spacedoc.ParseText(a)) == spacedoc.ExtractManagedParts(spacedoc.ParseText(b))
}

type reason struct {
	fail.FailVisitor
	code string
}

func (r *reason) VisitRefused(c fail.Code) { r.code = c.Wire() }
func result(o outcome.Of[spacedoc.Text, spacedoc.Fail]) (string, string) {
	v, f := outcome.Unpack(o)
	if f == nil {
		return v.Wire(), ""
	}
	var r reason
	f.Accept(&r)
	return "", r.code
}
func ApplyHumanEdit(a, b string) (string, string) {
	return result(spacedoc.ApplyHumanEdit(spacedoc.ParseText(a), spacedoc.ParseText(b)))
}
func ApplyStateUpdate(a, b string) (string, string) {
	return result(spacedoc.ApplyStateUpdate(spacedoc.ParseText(a), spacedoc.ParseText(b)))
}
func MergeHumanAndState(a, b string) (string, string) {
	return result(spacedoc.MergeHumanAndState(spacedoc.ParseText(a), spacedoc.ParseText(b)))
}
