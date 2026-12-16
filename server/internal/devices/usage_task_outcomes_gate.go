package devices

import "context"

// usageTaskOutcomesEnabled is checked after normal usage authorization.
// Read the manager's existing profile, without a second independent setting.
func (d *Devices) usageTaskOutcomesEnabled(ctx context.Context) bool {
	if d.opts.Store == nil || ctx.Err() != nil {
		return false
	}
	var profile struct {
		Enabled bool `json:"usage_task_outcomes"`
	}
	found, err := d.opts.Store.Setting(ctx, "assistant", &profile)
	return err == nil && found && profile.Enabled
}
