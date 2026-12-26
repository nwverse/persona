package okr

import (
	"fmt"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr/okrwire"
)

const (
	manifestHeaderLine      = "Measurement Definition"
	manifestVersionPrefix   = "Version: "
	manifestCadencePrefix   = "Update cadence: "
	manifestReadScopeHeader = "Declared read scope (script-declared, not sandbox-enforced):"
	manifestPopulationLine  = "Population: "
	manifestRowKeyLine      = "Row key: "
	manifestColumnsHeader   = "Columns:"
	manifestReductionsHdr   = "Reductions:"
	manifestBulletPrefix    = "  - "
)

// ValidateMeasurementDefinition validates one versioned measurement definition
// at an external input boundary: version, cadence, script envelope, declared
// read scope, fact columns, reductions against cycle metrics/series, and
// rendered manifest size.
func ValidateMeasurementDefinition(def okrwire.MeasurementDefinition, metrics []okrwire.MetricSpec, series []okrwire.MetricSeries) error {
	if !validFactToken(def.Version) || len(def.Version) > factVersionMaxLength {
		return fmt.Errorf("okr: measurement version must be a short identifier of at most %d characters", factVersionMaxLength)
	}
	if def.FactSpec.Version != "" && def.FactSpec.Version != def.Version {
		return fmt.Errorf("okr: measurement version %q does not match fact_spec version %q", def.Version, def.FactSpec.Version)
	}
	spec := def.FactSpec
	spec.Version = def.Version
	if err := ValidateFactSpec(spec); err != nil {
		return err
	}
	if len(spec.Reductions) == 0 {
		return fmt.Errorf("okr: measurement definition %q needs at least one metric reduction", def.Version)
	}
	if err := validateMeasurementCadence(def.ExpectedCadence); err != nil {
		return err
	}
	if err := validateDeclaredReadScope(def.DeclaredReadScope); err != nil {
		return err
	}
	if err := validateMeasurementScript(def.Script); err != nil {
		return err
	}
	if metrics != nil {
		metricSet := make(map[okrwire.MetricID]struct{}, len(metrics))
		for _, m := range metrics {
			metricSet[m.ID] = struct{}{}
		}
		seriesByMetric := make(map[okrwire.MetricID]bool, len(series))
		for _, s := range series {
			seriesByMetric[s.MetricID] = true
		}
		for _, reduction := range spec.Reductions {
			if _, ok := metricSet[reduction.ID]; !ok {
				return fmt.Errorf("okr: measurement reduction %q does not match any cycle metric", reduction.ID)
			}
			if !seriesByMetric[reduction.ID] {
				return fmt.Errorf("okr: measurement reduction %q has no metric series in the cycle", reduction.ID)
			}
		}
	}
	manifest, err := renderMeasurementManifest(okrwire.MeasurementManifest{
		Version:           def.Version,
		ExpectedCadence:   def.ExpectedCadence,
		DeclaredReadScope: def.DeclaredReadScope,
		FactSpec:          spec,
	})
	if err != nil {
		return err
	}
	if len(manifest) > okrwire.MeasurementManifestMaxBytes {
		return fmt.Errorf("okr: measurement manifest encodes to %d bytes; limit is %d", len(manifest), okrwire.MeasurementManifestMaxBytes)
	}
	return nil
}

func validateMeasurementCadence(cadence time.Duration) error {
	if cadence < okrwire.MeasurementMinCadence || cadence > okrwire.MeasurementMaxCadence {
		return fmt.Errorf("okr: measurement expected_cadence must be between %s and %s", okrwire.MeasurementMinCadence, okrwire.MeasurementMaxCadence)
	}
	if cadence%time.Minute != 0 {
		return fmt.Errorf("okr: measurement expected_cadence must be a whole number of minutes")
	}
	return nil
}

func validateDeclaredReadScope(scope []string) error {
	if len(scope) == 0 {
		return fmt.Errorf("okr: measurement declared_read_scope must list at least one read target")
	}
	if len(scope) > okrwire.MeasurementReadScopeMaxCount {
		return fmt.Errorf("okr: measurement declared_read_scope allows at most %d entries", okrwire.MeasurementReadScopeMaxCount)
	}
	seen := make(map[string]struct{}, len(scope))
	for i, item := range scope {
		if item == "" || strings.TrimSpace(item) != item || len(item) > okrwire.MeasurementReadScopeMaxBytes || !utf8.ValidString(item) {
			return fmt.Errorf("okr: declared_read_scope[%d] must be a non-empty trimmed UTF-8 string of at most %d bytes", i, okrwire.MeasurementReadScopeMaxBytes)
		}
		for _, r := range item {
			if r < 0x20 || r == 0x7f {
				return fmt.Errorf("okr: declared_read_scope[%d] must not contain control characters", i)
			}
		}
		if _, dup := seen[item]; dup {
			return fmt.Errorf("okr: duplicate declared_read_scope entry %q", item)
		}
		seen[item] = struct{}{}
	}
	return nil
}

func validateMeasurementScript(s okrwire.MeasurementScript) error {
	validText := func(v string) bool { return utf8.ValidString(v) && !strings.ContainsRune(v, 0) }
	if s.MachineID != "" {
		raw := string(s.MachineID)
		if !validText(raw) || len(raw) > okrwire.MeasurementMachineMaxBytes || strings.TrimSpace(raw) != raw {
			return fmt.Errorf("okr: measurement script machine_id is invalid")
		}
	}
	if s.Interpreter != "/bin/sh" {
		return fmt.Errorf("okr: measurement script interpreter must be /bin/sh")
	}
	if !validText(s.Source) || len(s.Source) > okrwire.MeasurementScriptMaxBytes || strings.TrimSpace(s.Source) == "" {
		return fmt.Errorf("okr: measurement script source must be non-empty UTF-8 within %d bytes", okrwire.MeasurementScriptMaxBytes)
	}
	if !validText(s.Directory) || len(s.Directory) > okrwire.MeasurementDirMaxBytes || !path.IsAbs(s.Directory) || path.Clean(s.Directory) != s.Directory {
		return fmt.Errorf("okr: measurement script directory must be a clean absolute path")
	}
	if s.TimeoutSeconds < 1 || s.TimeoutSeconds > okrwire.MeasurementTimeoutMaxSeconds {
		return fmt.Errorf("okr: measurement script timeout_seconds must be between 1 and %d", okrwire.MeasurementTimeoutMaxSeconds)
	}
	if len(s.Args) > okrwire.MeasurementMaxArgs {
		return fmt.Errorf("okr: measurement script allows at most %d args", okrwire.MeasurementMaxArgs)
	}
	total := 0
	for i, arg := range s.Args {
		total += len(arg)
		if !validText(arg) || len(arg) > okrwire.MeasurementArgMaxBytes || total > okrwire.MeasurementArgsTotalMaxBytes {
			return fmt.Errorf("okr: measurement script arg[%d] exceeds bounds", i)
		}
	}
	return nil
}

// RenderMeasurementManifest formats the complete non-script specification of a
// MeasurementDefinition as deterministic, human-readable text for the owner
// approval card. ParseMeasurementManifest parses it back losslessly.
func RenderMeasurementManifest(def okrwire.MeasurementDefinition) (string, error) {
	spec := def.FactSpec
	if spec.Version == "" {
		spec.Version = def.Version
	}
	if err := ValidateMeasurementDefinition(def, nil, nil); err != nil {
		return "", err
	}
	return renderMeasurementManifest(okrwire.MeasurementManifest{
		Version:           def.Version,
		ExpectedCadence:   def.ExpectedCadence,
		DeclaredReadScope: def.DeclaredReadScope,
		FactSpec:          spec,
	})
}

func renderMeasurementManifest(m okrwire.MeasurementManifest) (string, error) {
	minutes := int(m.ExpectedCadence / time.Minute)
	var b strings.Builder
	b.WriteString(manifestHeaderLine)
	b.WriteString("\n")
	b.WriteString(manifestVersionPrefix)
	b.WriteString(m.Version)
	b.WriteString("\n")
	fmt.Fprintf(&b, "%severy %dm (%s)\n", manifestCadencePrefix, minutes, formatCadenceLabel(m.ExpectedCadence))
	b.WriteString(manifestReadScopeHeader)
	b.WriteString("\n")
	for _, entry := range m.DeclaredReadScope {
		b.WriteString(manifestBulletPrefix)
		b.WriteString(entry)
		b.WriteString("\n")
	}
	b.WriteString(manifestPopulationLine)
	b.WriteString(string(m.FactSpec.PopulationID))
	b.WriteString("\n")
	b.WriteString(manifestRowKeyLine)
	b.WriteString(string(m.FactSpec.RowKey))
	b.WriteString("\n")
	b.WriteString(manifestColumnsHeader)
	b.WriteString("\n")
	for _, col := range m.FactSpec.Columns {
		b.WriteString(manifestBulletPrefix)
		b.WriteString(string(col.ID))
		b.WriteString(": ")
		b.WriteString(string(col.Type))
		if col.Unit != "" {
			b.WriteString(" unit=")
			b.WriteString(strconv.Quote(col.Unit))
		}
		if len(col.Enum) > 0 {
			b.WriteString(" enum=[")
			b.WriteString(strings.Join(col.Enum, ", "))
			b.WriteString("]")
		}
		if col.Required {
			b.WriteString(" (required)")
		}
		b.WriteString("\n")
	}
	b.WriteString(manifestReductionsHdr)
	b.WriteString("\n")
	for _, red := range m.FactSpec.Reductions {
		line, err := formatManifestReduction(red)
		if err != nil {
			return "", err
		}
		b.WriteString(manifestBulletPrefix)
		b.WriteString(line)
		b.WriteString("\n")
	}
	return strings.TrimSuffix(b.String(), "\n"), nil
}

func formatCadenceLabel(d time.Duration) string {
	minutes := int(d / time.Minute)
	switch {
	case minutes%(24*60) == 0:
		return fmt.Sprintf("%dd", minutes/(24*60))
	case minutes%60 == 0:
		return fmt.Sprintf("%dh", minutes/60)
	default:
		return fmt.Sprintf("%dm", minutes)
	}
}

func formatManifestReduction(r okrwire.MetricReduction) (string, error) {
	switch r.Op {
	case okrwire.MetricReductionCount:
		return fmt.Sprintf("%s = count()", r.ID), nil
	case okrwire.MetricReductionSum:
		return fmt.Sprintf("%s = sum(%s)", r.ID, r.Column), nil
	case okrwire.MetricReductionCountMatch:
		val, err := formatManifestFactValue(r.Match.Value)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("%s = count_match(%s == %s)", r.ID, r.Match.Column, val), nil
	case okrwire.MetricReductionRatioMatch:
		val, err := formatManifestFactValue(r.Match.Value)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("%s = ratio_match(%s == %s, denominator=%s)", r.ID, r.Match.Column, val, r.DenominatorID), nil
	default:
		return "", fmt.Errorf("okr: unsupported reduction op %q", r.Op)
	}
}

func formatManifestFactValue(v okrwire.FactValue) (string, error) {
	switch v.Kind {
	case okrwire.FactValueBool:
		return "bool:" + strconv.FormatBool(v.Bool), nil
	case okrwire.FactValueNumber:
		if v.Number == nil || !finiteFactNumber(*v.Number) {
			return "", fmt.Errorf("okr: non-finite number match value")
		}
		n := *v.Number
		if n == 0 {
			n = 0
		}
		return "number:" + strconv.FormatFloat(n, 'g', -1, 64), nil
	case okrwire.FactValueEnum:
		return "enum:" + v.Enum, nil
	case okrwire.FactValueID:
		return "id:" + string(v.ID), nil
	default:
		return "", fmt.Errorf("okr: unsupported match value kind %q", v.Kind)
	}
}

// ParseMeasurementManifest strictly parses the owner-approved Manifest text
// back into a validated MeasurementManifest (and its authoritative FactSpec).
// Any malformed, truncated or non-canonical manifest fails closed.
func ParseMeasurementManifest(raw string) (okrwire.MeasurementManifest, error) {
	var out okrwire.MeasurementManifest
	if raw == "" || len(raw) > okrwire.MeasurementManifestMaxBytes || !utf8.ValidString(raw) || strings.ContainsRune(raw, 0) {
		return out, fmt.Errorf("okr: invalid measurement manifest")
	}
	lines := strings.Split(raw, "\n")
	i := 0
	nextLine := func() (string, bool) {
		if i >= len(lines) {
			return "", false
		}
		line := lines[i]
		i++
		return line, true
	}

	line, ok := nextLine()
	if !ok || line != manifestHeaderLine {
		return out, fmt.Errorf("okr: manifest must start with %q", manifestHeaderLine)
	}
	line, ok = nextLine()
	if !ok || !strings.HasPrefix(line, manifestVersionPrefix) {
		return out, fmt.Errorf("okr: manifest missing version")
	}
	out.Version = strings.TrimPrefix(line, manifestVersionPrefix)

	line, ok = nextLine()
	if !ok || !strings.HasPrefix(line, manifestCadencePrefix) {
		return out, fmt.Errorf("okr: manifest missing update cadence")
	}
	cadence, err := parseManifestCadence(strings.TrimPrefix(line, manifestCadencePrefix))
	if err != nil {
		return out, err
	}
	out.ExpectedCadence = cadence

	line, ok = nextLine()
	if !ok || line != manifestReadScopeHeader {
		return out, fmt.Errorf("okr: manifest missing declared read scope header")
	}
	for i < len(lines) && strings.HasPrefix(lines[i], manifestBulletPrefix) {
		out.DeclaredReadScope = append(out.DeclaredReadScope, strings.TrimPrefix(lines[i], manifestBulletPrefix))
		i++
	}

	line, ok = nextLine()
	if !ok || !strings.HasPrefix(line, manifestPopulationLine) {
		return out, fmt.Errorf("okr: manifest missing population")
	}
	out.FactSpec.Version = out.Version
	out.FactSpec.PopulationID = okrwire.PopulationID(strings.TrimPrefix(line, manifestPopulationLine))

	line, ok = nextLine()
	if !ok || !strings.HasPrefix(line, manifestRowKeyLine) {
		return out, fmt.Errorf("okr: manifest missing row key")
	}
	out.FactSpec.RowKey = okrwire.FactColumnID(strings.TrimPrefix(line, manifestRowKeyLine))

	line, ok = nextLine()
	if !ok || line != manifestColumnsHeader {
		return out, fmt.Errorf("okr: manifest missing columns header")
	}
	for i < len(lines) && strings.HasPrefix(lines[i], manifestBulletPrefix) {
		col, parseErr := parseManifestColumn(strings.TrimPrefix(lines[i], manifestBulletPrefix))
		if parseErr != nil {
			return out, parseErr
		}
		out.FactSpec.Columns = append(out.FactSpec.Columns, col)
		i++
	}

	line, ok = nextLine()
	if !ok || line != manifestReductionsHdr {
		return out, fmt.Errorf("okr: manifest missing reductions header")
	}
	for i < len(lines) && strings.HasPrefix(lines[i], manifestBulletPrefix) {
		red, parseErr := parseManifestReduction(strings.TrimPrefix(lines[i], manifestBulletPrefix))
		if parseErr != nil {
			return out, parseErr
		}
		out.FactSpec.Reductions = append(out.FactSpec.Reductions, red)
		i++
	}
	if i != len(lines) {
		return out, fmt.Errorf("okr: unexpected trailing line %q in manifest", lines[i])
	}

	if err := validateMeasurementCadence(out.ExpectedCadence); err != nil {
		return out, err
	}
	if err := validateDeclaredReadScope(out.DeclaredReadScope); err != nil {
		return out, err
	}
	if err := ValidateFactSpec(out.FactSpec); err != nil {
		return out, err
	}
	if len(out.FactSpec.Reductions) == 0 {
		return out, fmt.Errorf("okr: manifest must declare at least one reduction")
	}
	// Require exact canonical round-trip so formatting variants cannot alias one manifest.
	canonical, err := renderMeasurementManifest(out)
	if err != nil {
		return out, err
	}
	if canonical != raw {
		return out, fmt.Errorf("okr: manifest is not in canonical form")
	}
	return out, nil
}

func parseManifestCadence(rest string) (time.Duration, error) {
	if !strings.HasPrefix(rest, "every ") {
		return 0, fmt.Errorf("okr: invalid manifest cadence %q", rest)
	}
	body := strings.TrimPrefix(rest, "every ")
	mIdx := strings.Index(body, "m (")
	if mIdx <= 0 || !strings.HasSuffix(body, ")") {
		return 0, fmt.Errorf("okr: invalid manifest cadence %q", rest)
	}
	mins, err := strconv.Atoi(body[:mIdx])
	if err != nil || mins <= 0 {
		return 0, fmt.Errorf("okr: invalid manifest cadence minutes in %q", rest)
	}
	d := time.Duration(mins) * time.Minute
	label := body[mIdx+len("m (") : len(body)-1]
	if label != formatCadenceLabel(d) {
		return 0, fmt.Errorf("okr: manifest cadence label %q does not match %dm", label, mins)
	}
	return d, nil
}

func parseManifestColumn(line string) (okrwire.FactColumn, error) {
	var col okrwire.FactColumn
	colon := strings.Index(line, ": ")
	if colon <= 0 {
		return col, fmt.Errorf("okr: invalid manifest column %q", line)
	}
	col.ID = okrwire.FactColumnID(line[:colon])
	rest := line[colon+2:]
	if strings.HasSuffix(rest, " (required)") {
		col.Required = true
		rest = strings.TrimSuffix(rest, " (required)")
	}
	// First token is column type.
	sp := strings.IndexByte(rest, ' ')
	if sp < 0 {
		col.Type = okrwire.FactColumnType(rest)
		return col, nil
	}
	col.Type = okrwire.FactColumnType(rest[:sp])
	rest = rest[sp+1:]
	if strings.HasPrefix(rest, "unit=") {
		after := strings.TrimPrefix(rest, "unit=")
		// Find the end of the quoted unit string.
		endQuote, unit, err := consumeQuotedPrefix(after)
		if err != nil {
			return col, fmt.Errorf("okr: invalid column unit in %q: %w", line, err)
		}
		col.Unit = unit
		rest = strings.TrimPrefix(after[endQuote:], " ")
	}
	if rest != "" {
		if !strings.HasPrefix(rest, "enum=[") || !strings.HasSuffix(rest, "]") {
			return col, fmt.Errorf("okr: unexpected column attributes %q in %q", rest, line)
		}
		inner := rest[len("enum=[") : len(rest)-1]
		if inner == "" {
			return col, fmt.Errorf("okr: empty enum list in %q", line)
		}
		col.Enum = strings.Split(inner, ", ")
	}
	return col, nil
}

func consumeQuotedPrefix(s string) (int, string, error) {
	if len(s) < 2 || s[0] != '"' {
		return 0, "", fmt.Errorf("expected quoted string")
	}
	escaped := false
	for i := 1; i < len(s); i++ {
		if escaped {
			escaped = false
			continue
		}
		if s[i] == '\\' {
			escaped = true
			continue
		}
		if s[i] == '"' {
			val, err := strconv.Unquote(s[:i+1])
			if err != nil {
				return 0, "", err
			}
			return i + 1, val, nil
		}
	}
	return 0, "", fmt.Errorf("unterminated quoted string")
}

func parseManifestReduction(line string) (okrwire.MetricReduction, error) {
	var r okrwire.MetricReduction
	eq := strings.Index(line, " = ")
	if eq <= 0 {
		return r, fmt.Errorf("okr: invalid manifest reduction %q", line)
	}
	r.ID = okrwire.MetricID(line[:eq])
	expr := line[eq+3:]
	switch {
	case expr == "count()":
		r.Op = okrwire.MetricReductionCount
		return r, nil
	case strings.HasPrefix(expr, "sum(") && strings.HasSuffix(expr, ")"):
		r.Op = okrwire.MetricReductionSum
		r.Column = okrwire.FactColumnID(expr[len("sum(") : len(expr)-1])
		return r, nil
	case strings.HasPrefix(expr, "count_match(") && strings.HasSuffix(expr, ")"):
		r.Op = okrwire.MetricReductionCountMatch
		match, err := parseManifestMatch(expr[len("count_match(") : len(expr)-1])
		if err != nil {
			return r, err
		}
		r.Match = &match
		return r, nil
	case strings.HasPrefix(expr, "ratio_match(") && strings.HasSuffix(expr, ")"):
		r.Op = okrwire.MetricReductionRatioMatch
		inner := expr[len("ratio_match(") : len(expr)-1]
		sep := strings.LastIndex(inner, ", denominator=")
		if sep <= 0 {
			return r, fmt.Errorf("okr: ratio_match missing denominator in %q", line)
		}
		match, err := parseManifestMatch(inner[:sep])
		if err != nil {
			return r, err
		}
		r.Match = &match
		r.DenominatorID = okrwire.DenominatorID(inner[sep+len(", denominator="):])
		return r, nil
	default:
		return r, fmt.Errorf("okr: invalid reduction expression %q", line)
	}
}

func parseManifestMatch(expr string) (okrwire.FactMatch, error) {
	var m okrwire.FactMatch
	sep := strings.Index(expr, " == ")
	if sep <= 0 {
		return m, fmt.Errorf("okr: invalid match expression %q", expr)
	}
	m.Column = okrwire.FactColumnID(expr[:sep])
	val, err := parseManifestFactValue(expr[sep+4:])
	if err != nil {
		return m, err
	}
	m.Value = val
	return m, nil
}

func parseManifestFactValue(encoded string) (okrwire.FactValue, error) {
	colon := strings.IndexByte(encoded, ':')
	if colon <= 0 {
		return okrwire.FactValue{}, fmt.Errorf("okr: invalid match value %q", encoded)
	}
	kind := encoded[:colon]
	raw := encoded[colon+1:]
	switch kind {
	case "bool":
		b, err := strconv.ParseBool(raw)
		if err != nil {
			return okrwire.FactValue{}, fmt.Errorf("okr: invalid bool match value %q", raw)
		}
		return okrwire.FactValue{Kind: okrwire.FactValueBool, Bool: b}, nil
	case "number":
		n, err := strconv.ParseFloat(raw, 64)
		if err != nil || !finiteFactNumber(n) {
			return okrwire.FactValue{}, fmt.Errorf("okr: invalid number match value %q", raw)
		}
		return okrwire.FactValue{Kind: okrwire.FactValueNumber, Number: &n}, nil
	case "enum":
		return okrwire.FactValue{Kind: okrwire.FactValueEnum, Enum: raw}, nil
	case "id":
		return okrwire.FactValue{Kind: okrwire.FactValueID, ID: okrwire.FactCellID(raw)}, nil
	default:
		return okrwire.FactValue{}, fmt.Errorf("okr: unsupported match value kind %q", kind)
	}
}
