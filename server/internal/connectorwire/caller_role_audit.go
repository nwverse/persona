package connectorwire

// CallerRoleAudit is the safe attribution of one caller_roles let-through. It is a key/value audit detail rather than
// another contract record with identifier fields. WriteSummary hashes the complete arguments but records neither their
// values nor their names, so credentials and other typed fields cannot enter the audit.
type CallerRoleAudit map[string]any

// Text returns one allowlisted string field, or "" when it is absent or has another type.
func (a CallerRoleAudit) Text(key string) string {
	v, _ := a[key].(string)
	return v
}

// Detail is the JSON object stored in plugin_audit.detail. It deliberately copies only the allowlisted audit keys and
// adds the redaction marker; raw arguments are never part of this value.
func (a CallerRoleAudit) Detail() map[string]any {
	d := make(map[string]any, len(a)+1)
	for k, v := range a {
		d[k] = v
	}
	d["redacted"] = true
	return d
}
