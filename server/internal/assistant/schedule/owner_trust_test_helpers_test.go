package schedule

// Test-only fixtures for owner trust; the production type exposes no mutator for the stored record.

// ClearOwnerTrust drops the stored fingerprint so a test stands in for a legacy task.
func (t *Task) ClearOwnerTrust() { t.OwnerConfigTrust = nil }

// WithOwnerConfigTrust returns the task with its current owner config fingerprint attached, standing in for an
// owner App/web save.
func (t Task) WithOwnerConfigTrust() Task {
	t.OwnerConfigTrust = encodeOwnerConfigTrust(ownerConfigFingerprint(t))
	return t
}
